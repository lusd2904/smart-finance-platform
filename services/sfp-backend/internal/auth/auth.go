package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/rbac"
)

const (
	accessTokenKey      = "access_token"
	syncTokenPrefix     = "sync_token"
	openTokenPrefix     = "open_token"
	captchaCodesKey     = "captcha_codes"
	currentUserKey      = "current_user"
	currentUserEpoch    = "current_user_epoch"
	sysConfigKey        = "sys_config"
	passwordErrKey      = "password_error_count"
	accountLockKey      = "account_lock"
	loginIPFailKey      = "login_ip_fail"
	loginIPMaxFail      = 20
	loginIPWindow       = 10 * time.Minute
	loginAccountFailKey = "login_account_fail"
	loginAccountLockKey = "login_account_lock"
	loginAccountMaxFail = 15
	loginAccountWindow  = 15 * time.Minute
	loginAccountLockTTL = 15 * time.Minute
	loginFailMsg        = "用户名或密码错误"
	loginAccountLockMsg = "账号登录失败次数过多，已临时锁定，请15分钟后再试"
	// FIX 2026-11-22 (S10): user -> session key 索引，用于改密/停用/删除时吊销全部会话。
	userSessionsKey = "user_sessions"
)

var loginFailWindowScript = redis.NewScript(httpx.FixedWindowLuaScript)

// ErrUserLoadFailed 表示加载用户权限时数据库出错（R7）：调用方应返回 5xx 而不是 401，且不写缓存。
var ErrUserLoadFailed = errors.New("用户信息加载失败，请稍后重试")

type User struct {
	UserID      int64
	UserName    string
	Admin       bool
	Permissions []string
	Roles       []string
	Payload     store.CurrentUserPayload
}

type Service struct {
	cfg   *config.Config
	redis *redis.Client
	db    *store.DB
}

func New(cfg *config.Config, rdb *redis.Client, db *store.DB) *Service {
	return &Service{cfg: cfg, redis: rdb, db: db}
}

type ctxKey int

const userKey ctxKey = 1

func WithUser(ctx context.Context, user *User) context.Context {
	return context.WithValue(ctx, userKey, user)
}

func UserFrom(ctx context.Context) *User {
	u, _ := ctx.Value(userKey).(*User)
	return u
}

func (s *Service) Authenticate(ctx context.Context, header string) (*User, error) {
	token, err := parseBearer(header)
	if err != nil {
		return nil, err
	}
	return s.AuthenticateToken(ctx, token)
}

func (s *Service) AuthenticateToken(ctx context.Context, token string) (*User, error) {
	userID, err := s.verifySession(ctx, token)
	if err != nil {
		return nil, err
	}
	return s.loadUser(ctx, userID)
}

// VerifySession matches Python utils.ws_auth.verify_ws_session (JWT + Redis session).
func (s *Service) VerifySession(ctx context.Context, token string) error {
	_, err := s.verifySession(ctx, token)
	return err
}

func (s *Service) verifySession(ctx context.Context, token string) (int64, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return 0, errors.New("用户未登录，请先完成登录")
	}
	claims := jwt.MapClaims{}
	parsed, err := jwt.ParseWithClaims(token, claims, func(t *jwt.Token) (interface{}, error) {
		if t.Method.Alg() != s.cfg.JWTAlgorithm {
			return nil, fmt.Errorf("unexpected jwt alg %s", t.Method.Alg())
		}
		return []byte(s.cfg.JWTSecret), nil
	})
	if err != nil || !parsed.Valid {
		return 0, errors.New("用户token已失效，请重新登录")
	}
	userIDRaw, _ := claims["user_id"].(string)
	if userIDRaw == "" {
		if n, ok := claims["user_id"].(float64); ok {
			userIDRaw = fmt.Sprintf("%.0f", n)
		}
	}
	sessionID, _ := claims["session_id"].(string)
	if userIDRaw == "" {
		return 0, errors.New("用户token不合法")
	}
	userID, err := parseInt64(userIDRaw)
	if err != nil || userID <= 0 {
		return 0, errors.New("用户token不合法")
	}
	redisKey := fmt.Sprintf("%s:%d", accessTokenKey, userID)
	if s.cfg.AppSameTimeLogin && sessionID != "" {
		redisKey = fmt.Sprintf("%s:%s", accessTokenKey, sessionID)
	}
	stored, err := s.redis.Get(ctx, redisKey).Result()
	if err != nil || subtle.ConstantTimeCompare([]byte(stored), []byte(token)) != 1 {
		return 0, errors.New("用户token已失效，请重新登录")
	}
	_ = s.redis.Expire(ctx, redisKey, s.cfg.JWTRedisExpire).Err()
	return userID, nil
}

func (s *Service) loadUser(ctx context.Context, userID int64) (*User, error) {
	raw, err := s.redis.Get(ctx, fmt.Sprintf("%s:%d", currentUserKey, userID)).Result()
	if err == nil {
		var cached struct {
			Epoch string                   `json:"epoch"`
			User  store.CurrentUserPayload `json:"user"`
		}
		if json.Unmarshal([]byte(raw), &cached) == nil && len(cached.User.User) > 0 && cached.User.User["userName"] != nil {
			epoch, _ := s.redis.Get(ctx, currentUserEpoch).Result()
			if epoch == "" {
				epoch = "0"
			}
			if cached.Epoch == epoch {
				return payloadToUser(userID, cached.User), nil
			}
		}
	}
	bundle, err := s.db.GetUserBundle(ctx, userID)
	if err != nil {
		// R7: 瞬时 DB 故障不缓存空权限，也不把用户踢下线。
		return nil, fmt.Errorf("%w: %w", ErrUserLoadFailed, err)
	}
	if bundle == nil {
		return nil, errors.New("用户token不合法")
	}
	payload := s.buildPayload(ctx, bundle)
	_ = s.cacheCurrentUser(ctx, userID, payload)
	return payloadToUser(userID, payload), nil
}

func (s *Service) buildPayload(ctx context.Context, b *store.UserBundle) store.CurrentUserPayload {
	perms := []string{}
	if b.IsAdmin {
		perms = []string{"*:*:*"}
	} else {
		seen := map[string]bool{}
		for _, m := range b.Menus {
			if m.Perms.Valid && m.Perms.String != "" && !seen[m.Perms.String] {
				seen[m.Perms.String] = true
				perms = append(perms, m.Perms.String)
			}
		}
	}
	roles := make([]string, len(b.Roles))
	for i, r := range b.Roles {
		roles[i] = r.RoleKey
	}
	postIDs := make([]string, len(b.Posts))
	for i, p := range b.Posts {
		postIDs[i] = fmt.Sprintf("%d", p.PostID)
	}
	roleIDs := make([]string, len(b.Roles))
	for i, r := range b.Roles {
		roleIDs[i] = fmt.Sprintf("%d", r.RoleID)
	}
	userMap := map[string]interface{}{
		"userId": b.User.UserID, "userName": b.User.UserName, "nickName": b.User.NickName,
		"avatar": b.User.Avatar, "email": b.User.Email, "phonenumber": b.User.Phonenumber,
		"sex": b.User.Sex, "postIds": strings.Join(postIDs, ","), "roleIds": strings.Join(roleIDs, ","),
	}
	if b.Dept != nil {
		userMap["deptId"] = b.Dept.DeptID
		userMap["dept"] = map[string]interface{}{"deptId": b.Dept.DeptID, "deptName": b.Dept.DeptName}
	}
	roleList := make([]map[string]interface{}, len(b.Roles))
	for i, r := range b.Roles {
		roleList[i] = map[string]interface{}{
			"roleId": r.RoleID, "roleKey": r.RoleKey, "roleName": r.RoleName,
		}
	}
	userMap["role"] = roleList
	initModify := s.configFlag(ctx, "sys.account.initPasswordModify") && !b.User.PwdUpdateDate.Valid
	expired := s.passwordExpired(ctx, b.User.PwdUpdateDate)
	return store.CurrentUserPayload{
		Permissions: perms, Roles: roles, User: userMap,
		IsDefaultModifyPwd: initModify, IsPasswordExpired: expired,
	}
}

func (s *Service) Login(ctx context.Context, userName, password, code, uuid string, captchaEnabled bool) (string, error) {
	return s.LoginFromIP(ctx, userName, password, code, uuid, captchaEnabled, "")
}

func normalizeAccountKey(userName string) string {
	return strings.ToLower(strings.TrimSpace(userName))
}

func (s *Service) incrFailWindow(ctx context.Context, key string, window time.Duration) (int64, error) {
	return loginFailWindowScript.Run(ctx, s.redis, []string{key}, int64(window/time.Millisecond)).Int64()
}

// recordLoginFailure counts a failed attempt per IP, per global account (D1-14),
// and per (username+IP) without revealing whether an account exists.
func (s *Service) recordLoginFailure(ctx context.Context, userName, clientIP string) error {
	normUser := normalizeAccountKey(userName)
	clientIP = strings.TrimSpace(clientIP)
	if clientIP != "" {
		ipKey := fmt.Sprintf("%s:%s", loginIPFailKey, clientIP)
		_, _ = s.incrFailWindow(ctx, ipKey, loginIPWindow)
	}
	accountLocked := false
	if normUser != "" {
		acctKey := fmt.Sprintf("%s:%s", loginAccountFailKey, normUser)
		if acctN, err := s.incrFailWindow(ctx, acctKey, loginAccountWindow); err == nil && acctN >= loginAccountMaxFail {
			accountLocked = true
			_ = s.redis.Set(ctx, fmt.Sprintf("%s:%s", loginAccountLockKey, normUser), normUser, loginAccountLockTTL).Err()
			_ = s.redis.Del(ctx, acctKey).Err()
		}
	}
	// FIX 2026-11-22 (S8): 保留"用户名+IP"局部锁定（阈值 5），避免单 IP 误输即全局锁死；
	// 同时叠加按账号维度的全局锁定兜底（D1-14，阈值 15），防止换 IP 无限爆破同一账号。
	lockID := lockSubject(normUser, clientIP)
	key := fmt.Sprintf("%s:%s", passwordErrKey, lockID)
	n, _ := s.incrFailWindow(ctx, key, 10*time.Minute)
	if n > 5 {
		_ = s.redis.Del(ctx, key).Err()
		_ = s.redis.Set(ctx, fmt.Sprintf("%s:%s", accountLockKey, lockID), normUser, 10*time.Minute).Err()
		if accountLocked {
			return errors.New(loginAccountLockMsg)
		}
		return errors.New("10分钟内密码已输错超过5次，账号已锁定，请10分钟后再试")
	}
	if accountLocked {
		return errors.New(loginAccountLockMsg)
	}
	return errors.New(loginFailMsg)
}

func (s *Service) LoginFromIP(ctx context.Context, userName, password, code, uuid string, captchaEnabled bool, clientIP string) (string, error) {
	if s == nil || s.redis == nil || s.db == nil {
		return "", errors.New("认证服务未就绪")
	}
	userName = strings.TrimSpace(userName)
	clientIP = strings.TrimSpace(clientIP)
	if userName == "" || password == "" {
		return "", errors.New("用户名或密码不能为空")
	}
	normUser := normalizeAccountKey(userName)
	if clientIP != "" {
		if n, err := s.redis.Get(ctx, fmt.Sprintf("%s:%s", loginIPFailKey, clientIP)).Int64(); err == nil && n >= loginIPMaxFail {
			return "", errors.New("登录失败次数过多，请10分钟后再试")
		}
	}
	if acctLock, _ := s.redis.Get(ctx, fmt.Sprintf("%s:%s", loginAccountLockKey, normUser)).Result(); acctLock != "" &&
		subtle.ConstantTimeCompare([]byte(strings.ToLower(acctLock)), []byte(normUser)) == 1 {
		return "", errors.New(loginAccountLockMsg)
	}
	if acctN, err := s.redis.Get(ctx, fmt.Sprintf("%s:%s", loginAccountFailKey, normUser)).Int64(); err == nil && acctN >= loginAccountMaxFail {
		return "", errors.New(loginAccountLockMsg)
	}
	lock, _ := s.redis.Get(ctx, fmt.Sprintf("%s:%s", accountLockKey, lockSubject(normUser, clientIP))).Result()
	if lock != "" && subtle.ConstantTimeCompare([]byte(strings.ToLower(lock)), []byte(normUser)) == 1 {
		return "", errors.New("账号已锁定，请稍后再试")
	}
	if captchaEnabled {
		if err := s.checkCaptcha(ctx, uuid, code); err != nil {
			return "", err
		}
	}
	user, err := s.db.GetUserByName(ctx, userName)
	if err != nil {
		return "", err
	}
	if user == nil {
		// constant-ish time: still run a bcrypt compare to avoid a timing oracle
		_ = bcrypt.CompareHashAndPassword([]byte("$2a$10$yhGaybKdlHbRgxVjm/1mBuERdVHFDs8HSaBdLpkFnVDne1QF8rTBa"), []byte(password))
		return "", s.recordLoginFailure(ctx, normUser, clientIP)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(password)); err != nil {
		return "", s.recordLoginFailure(ctx, normUser, clientIP)
	}
	if user.Status == "1" {
		return "", errors.New("用户已停用")
	}
	_ = s.redis.Del(ctx,
		fmt.Sprintf("%s:%s", passwordErrKey, lockSubject(normUser, clientIP)),
		fmt.Sprintf("%s:%s", loginAccountFailKey, normUser),
	).Err()

	return s.issueSession(ctx, user)
}

func (s *Service) issueSession(ctx context.Context, user *store.SysUser) (string, error) {
	suffix := ""
	b := make([]byte, 4)
	if _, err := rand.Read(b); err == nil {
		suffix = "-" + hex.EncodeToString(b)
	}
	sessionID := fmt.Sprintf("%d-%d%s", time.Now().UnixNano(), user.UserID, suffix)
	token, err := s.createToken(user, sessionID)
	if err != nil {
		return "", err
	}
	tokenKey := fmt.Sprintf("%s:%d", accessTokenKey, user.UserID)
	if s.cfg.AppSameTimeLogin {
		tokenKey = fmt.Sprintf("%s:%s", accessTokenKey, sessionID)
	}
	if err := s.redis.Set(ctx, tokenKey, token, s.cfg.JWTRedisExpire).Err(); err != nil {
		return "", err
	}
	s.trackSession(ctx, user.UserID, tokenKey)
	_ = s.db.UpdateLoginDate(ctx, user.UserID)
	bundle, _ := s.db.GetUserBundle(ctx, user.UserID)
	if bundle != nil {
		payload := s.buildPayload(ctx, bundle)
		_ = s.cacheCurrentUser(ctx, user.UserID, payload)
	}
	return token, nil
}

func (s *Service) parseLogoutClaims(token string) (jwt.MapClaims, bool) {
	alg := s.cfg.JWTAlgorithm
	if alg == "" {
		alg = "HS256"
	}
	claims := jwt.MapClaims{}
	parsed, err := jwt.ParseWithClaims(token, claims, func(t *jwt.Token) (interface{}, error) {
		if t.Method.Alg() != alg {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return []byte(s.cfg.JWTSecret), nil
	}, jwt.WithoutClaimsValidation())
	if err != nil || !parsed.Valid {
		return nil, false
	}
	return claims, true
}

func (s *Service) Logout(ctx context.Context, token string) error {
	if strings.TrimSpace(token) == "" {
		return nil
	}
	claims, ok := s.parseLogoutClaims(token)
	if !ok {
		return nil
	}
	var tokenKey string
	if s.cfg.AppSameTimeLogin {
		if sid, _ := claims["session_id"].(string); sid != "" {
			tokenKey = fmt.Sprintf("%s:%s", accessTokenKey, sid)
		}
	} else {
		if uidRaw, _ := claims["user_id"].(string); uidRaw != "" {
			tokenKey = fmt.Sprintf("%s:%s", accessTokenKey, uidRaw)
		}
	}
	if tokenKey == "" {
		return nil
	}
	// 仅在提交的 token 与 Redis 当前活跃会话完全一致时才注销并清理缓存，
	// 防止攻击者拿着已作废的旧 token 调用公开 /logout 把受害者的新会话踢下线。
	stored, _ := s.redis.Get(ctx, tokenKey).Result()
	if stored == "" || subtle.ConstantTimeCompare([]byte(stored), []byte(token)) != 1 {
		return nil
	}
	_ = s.redis.Del(ctx, tokenKey).Err()
	if uidRaw, _ := claims["user_id"].(string); uidRaw != "" {
		if uid, err := parseInt64(uidRaw); err == nil && uid > 0 {
			setKey := fmt.Sprintf("%s:%d", userSessionsKey, uid)
			_ = s.redis.SRem(ctx, setKey, tokenKey).Err()
			rem, _ := s.redis.SCard(ctx, setKey).Result()
			if !s.cfg.AppSameTimeLogin || rem == 0 {
				_ = s.redis.Del(ctx, fmt.Sprintf("%s:%d", currentUserKey, uid)).Err()
			}
		}
	}
	return nil
}

func (s *Service) InvalidateAllUsers(ctx context.Context) {
	_ = s.redis.Incr(ctx, currentUserEpoch).Err()
}

func (s *Service) InvalidateUser(ctx context.Context, userID int64) {
	_ = s.redis.Del(
		ctx,
		fmt.Sprintf("%s:%d", currentUserKey, userID),
		fmt.Sprintf("%s:%d", routersKey, userID),
		rbac.PermsCacheKey(userID),
	).Err()
}

// UserSessionsKey 返回用户活跃会话索引集合的 Redis Key（access_token / sync_token / open_token 共享）。
func UserSessionsKey(userID int64) string {
	return fmt.Sprintf("%s:%d", userSessionsKey, userID)
}

// lockSubject 返回登录失败计数 / 锁定所用的主体标识（S8：用户名+IP）。
func lockSubject(userName, clientIP string) string {
	if strings.TrimSpace(clientIP) == "" {
		return userName
	}
	return userName + "@" + clientIP
}

// trackSession 记录 user -> access_token key 的索引（S10）。
// 集合 TTL 取 JWT 绝对有效期 + Redis 滑动有效期，保证不早于其中任一会话过期。
func (s *Service) trackSession(ctx context.Context, userID int64, tokenKey string) {
	s.TrackUserSession(ctx, userID, tokenKey, s.cfg.JWTExpire+s.cfg.JWTRedisExpire)
}

// TrackUserSession 将任意会话令牌 Key（access_token:* / sync_token:* / open_token:*）纳入 user_sessions:<uid>，
// 且仅延长集合 TTL、不缩短已有长会话的索引 TTL。
func (s *Service) TrackUserSession(ctx context.Context, userID int64, tokenKey string, ttl time.Duration) {
	if s == nil || s.redis == nil || userID <= 0 || strings.TrimSpace(tokenKey) == "" {
		return
	}
	setKey := UserSessionsKey(userID)
	_ = s.redis.SAdd(ctx, setKey, tokenKey).Err()
	if ttl > 0 {
		curTTL, err := s.redis.TTL(ctx, setKey).Result()
		if err != nil || curTTL < ttl {
			_ = s.redis.Expire(ctx, setKey, ttl).Err()
		}
	}
}

// tokenBelongsToUser 从 Redis 已存储的 JWT 字符串中解析 user_id，判断是否属于目标用户。
func tokenBelongsToUser(rawToken string, userID int64) bool {
	rawToken = strings.TrimSpace(rawToken)
	if rawToken == "" || userID <= 0 {
		return false
	}
	claims := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(rawToken, claims); err != nil {
		return false
	}
	switch v := claims["user_id"].(type) {
	case string:
		uid, err := parseInt64(strings.TrimSpace(v))
		return err == nil && uid == userID
	case float64:
		return int64(v) == userID
	case json.Number:
		uid, err := v.Int64()
		return err == nil && uid == userID
	default:
		return false
	}
}

// findUserTokenKeys 通过非阻塞 SCAN 扫出指定前缀下归属于 userID 的令牌 Key（兜底清理未登记到 user_sessions 的 sync_token:* / open_token:*）。
func (s *Service) findUserTokenKeys(ctx context.Context, userID int64, patterns ...string) []string {
	if s == nil || s.redis == nil || userID <= 0 {
		return nil
	}
	var matched []string
	for _, pattern := range patterns {
		var cursor uint64
		for {
			batch, nextCursor, err := s.redis.Scan(ctx, cursor, pattern, 100).Result()
			if err != nil {
				break
			}
			if len(batch) > 0 {
				vals, merr := s.redis.MGet(ctx, batch...).Result()
				if merr == nil {
					for i, raw := range vals {
						if tok, ok := raw.(string); ok && tokenBelongsToUser(tok, userID) {
							matched = append(matched, batch[i])
						}
					}
				}
			}
			cursor = nextCursor
			if cursor == 0 {
				break
			}
		}
	}
	return matched
}

// RevokeUserSessions 吊销用户全部已登录会话（含 access_token:*、sync_token:*、open_token:*）并清理权限 / 路由缓存（S10 / D1-13）。
// 下游服务（trade-api、data-api、market-read、sfp-intel）同样校验对应令牌 Key 是否存在，因此会同步失效。
func (s *Service) RevokeUserSessions(ctx context.Context, userID int64) {
	if s == nil || s.redis == nil || userID <= 0 {
		return
	}
	setKey := UserSessionsKey(userID)
	members, _ := s.redis.SMembers(ctx, setKey).Result()
	extra := s.findUserTokenKeys(ctx, userID, syncTokenPrefix+":*", openTokenPrefix+":*")
	seen := make(map[string]struct{}, len(members)+len(extra)+2)
	keys := make([]string, 0, len(members)+len(extra)+2)
	addKey := func(k string) {
		if k == "" {
			return
		}
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			keys = append(keys, k)
		}
	}
	for _, k := range members {
		addKey(k)
	}
	for _, k := range extra {
		addKey(k)
	}
	addKey(fmt.Sprintf("%s:%d", accessTokenKey, userID))
	addKey(setKey)
	if len(keys) > 0 {
		_ = s.redis.Del(ctx, keys...).Err()
	}
	s.InvalidateUser(ctx, userID)
}

// OPS 2026-11-01: per-user getRouters cache, invalidated by InvalidateUser and
// by the global epoch bump in InvalidateAllUsers (menu/role/user changes).
const routersKey = "sfp_routers"

func (s *Service) routersEpoch(ctx context.Context) string {
	e, _ := s.redis.Get(ctx, currentUserEpoch).Result()
	if e == "" {
		e = "0"
	}
	return e
}

func (s *Service) CachedRouters(ctx context.Context, userID int64) ([]byte, bool) {
	raw, err := s.redis.Get(ctx, fmt.Sprintf("%s:%d", routersKey, userID)).Bytes()
	if err != nil {
		return nil, false
	}
	i := bytes.IndexByte(raw, 10)
	if i < 0 || string(raw[:i]) != s.routersEpoch(ctx) {
		return nil, false
	}
	return raw[i+1:], true
}

func (s *Service) StoreRouters(ctx context.Context, userID int64, data []byte) {
	v := append([]byte(s.routersEpoch(ctx)+"\n"), data...)
	_ = s.redis.Set(ctx, fmt.Sprintf("%s:%d", routersKey, userID), v, 10*time.Minute).Err()
}

func (s *Service) ConfigFlag(ctx context.Context, name string, defaultOn bool) bool {
	return s.configFlag(ctx, name) || (defaultOn && !s.configExists(ctx, name))
}

func (s *Service) configExists(ctx context.Context, name string) bool {
	v, err := s.redis.Get(ctx, fmt.Sprintf("%s:%s", sysConfigKey, name)).Result()
	return err == nil && strings.TrimSpace(v) != ""
}

func (s *Service) configFlag(ctx context.Context, name string) bool {
	v, err := s.redis.Get(ctx, fmt.Sprintf("%s:%s", sysConfigKey, name)).Result()
	if err != nil {
		return false
	}
	t := strings.ToLower(strings.TrimSpace(v))
	return t == "true" || t == "1" || t == "yes" || t == "on" || t == "y"
}

func (s *Service) passwordExpired(ctx context.Context, pwdUpdate sql.NullTime) bool {
	v, err := s.redis.Get(ctx, fmt.Sprintf("%s:sys.account.passwordValidateDays", sysConfigKey)).Result()
	if err != nil || strings.TrimSpace(v) == "" {
		return false
	}
	days := 0
	fmt.Sscanf(v, "%d", &days)
	if days <= 0 {
		return false
	}
	if !pwdUpdate.Valid {
		return true
	}
	return time.Since(pwdUpdate.Time) > time.Duration(days)*24*time.Hour
}

func (s *Service) CheckCaptcha(ctx context.Context, uuid, code string) error {
	return s.checkCaptcha(ctx, uuid, code)
}

func (s *Service) checkCaptcha(ctx context.Context, uuid, code string) error {
	key := fmt.Sprintf("%s:%s", captchaCodesKey, uuid)
	// FIX 2026-11-22 (S8): GETDEL 原子取出并作废——无论校验成功与否，同一验证码只能使用一次，
	// 杜绝在 2 分钟 TTL 内对同一验证码无限枚举。
	v, err := s.redis.GetDel(ctx, key).Result()
	if err != nil {
		return errors.New("验证码已失效")
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(code)), []byte(strings.TrimSpace(v))) != 1 {
		return errors.New("验证码错误")
	}
	return nil
}

func (s *Service) StoreCaptcha(ctx context.Context, uuid, answer string) error {
	return s.redis.Set(ctx, fmt.Sprintf("%s:%s", captchaCodesKey, uuid), answer, 2*time.Minute).Err()
}

func (s *Service) createToken(user *store.SysUser, sessionID string) (string, error) {
	deptName := ""
	claims := jwt.MapClaims{
		"user_id":    fmt.Sprintf("%d", user.UserID),
		"user_name":  user.UserName,
		"dept_name":  deptName,
		"session_id": sessionID,
		"exp":        time.Now().UTC().Add(s.cfg.JWTExpire).Unix(),
	}
	return jwt.NewWithClaims(jwt.GetSigningMethod(s.cfg.JWTAlgorithm), claims).SignedString([]byte(s.cfg.JWTSecret))
}

func (s *Service) cacheCurrentUser(ctx context.Context, userID int64, payload store.CurrentUserPayload) error {
	epoch, _ := s.redis.Get(ctx, currentUserEpoch).Result()
	if epoch == "" {
		epoch = "0"
	}
	raw, err := json.Marshal(map[string]interface{}{"epoch": epoch, "user": payload})
	if err != nil {
		return err
	}
	return s.redis.Set(ctx, fmt.Sprintf("%s:%d", currentUserKey, userID), raw, s.cfg.JWTRedisExpire).Err()
}

func (u *User) HasPerm(required ...string) bool {
	if u == nil {
		return false
	}
	set := map[string]bool{}
	for _, p := range u.Permissions {
		set[p] = true
	}
	if set["*:*:*"] {
		return true
	}
	for _, need := range required {
		if set[need] {
			return true
		}
	}
	return false
}

func payloadToUser(userID int64, p store.CurrentUserPayload) *User {
	admin := false
	for _, r := range p.Roles {
		if r == "admin" {
			admin = true
			break
		}
	}
	userName, _ := p.User["userName"].(string)
	return &User{
		UserID: userID, UserName: userName, Admin: admin,
		Permissions: p.Permissions, Roles: p.Roles, Payload: p,
	}
}

func parseBearer(header string) (string, error) {
	h := strings.TrimSpace(header)
	if h == "" {
		return "", errors.New("用户未登录，请先完成登录")
	}
	parts := strings.SplitN(h, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || strings.TrimSpace(parts[1]) == "" {
		return "", errors.New("用户token不合法")
	}
	return strings.TrimSpace(parts[1]), nil
}

func parseInt64(s string) (int64, error) {
	var n int64
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return 0, fmt.Errorf("invalid int")
		}
		n = n*10 + int64(ch-'0')
	}
	return n, nil
}

func HashPassword(password string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(b), err
}
