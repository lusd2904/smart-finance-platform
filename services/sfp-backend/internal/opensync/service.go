package opensync

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"github.com/lusd2904/smart-finance-platform/services/klineread"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/store"
)

const (
	syncTokenAud       = "open-sync"
	syncTokenScope     = "sync"
	syncTokenTTL       = 30 * time.Minute
	syncPageDefault    = 1000
	syncPageMax        = 2000
	syncTextTrim       = 16384
	syncRedisKeyPrefix = "sync_token"
	influxDataset      = "influx.daily"

	syncIPFailKey   = "sync_ip_fail"
	syncUserFailKey = "sync_user_fail"
	syncUserLockKey = "sync_user_lock"
	syncMaxFail     = 10
	syncLockTTL     = 15 * time.Minute
	syncLoginFail   = "用户名或密码错误"
	syncLockedMsg   = "登录失败次数过多，请15分钟后再试"

	// Dummy bcrypt hash used to equalize response time when the user does not exist.
	dummyBcryptHash = "$2a$10$yhGaybKdlHbRgxVjm/1mBuERdVHFDs8HSaBdLpkFnVDne1QF8rTBa"
)

var (
	identRE        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	dateRE         = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	allowedMarkets = map[string]bool{"US": true, "CN": true, "HK": true}
)

var sensitiveColumns = map[string]bool{
	"password": true, "api_key": true, "apikey": true, "app_secret": true,
	"appsecret": true, "access_token": true, "accesstoken": true, "refresh_token": true,
	"private_key": true, "secret": true, "jwt": true, "feishu_token": true,
	"webhook": true, "webhook_url": true,
}

var forbiddenTables = map[string]bool{
	"quant_longbridge_config": true, "sys_user": true, "sys_user_role": true,
	"sys_logininfor": true, "ai_models": true, "plat_feishu_subscription": true,
	"plat_feishu_push": true,
}

type TableSpec struct {
	Name         string
	PK           string
	DateColumn   string
	MarketColumn string
	TrimColumns  map[string]bool
}

var datasetTables = map[string][]TableSpec{
	"mysql.market": {
		{Name: "market_instrument", PK: "instrument_id", DateColumn: "create_time", MarketColumn: "market"},
		{Name: "market_price_history_daily", PK: "id", DateColumn: "trade_date", MarketColumn: "market"},
		{Name: "market_watchlist", PK: "id", DateColumn: "create_time", MarketColumn: "market"},
		{Name: "market_heat_daily", PK: "id", DateColumn: "trade_date", MarketColumn: "market"},
		{Name: "market_top50_snapshot", PK: "id", DateColumn: "trade_date", MarketColumn: "market"},
		{Name: "market_daily_review", PK: "review_id", DateColumn: "trade_date", MarketColumn: "market"},
	},
	"mysql.quant": {
		{Name: "quant_daily_list", PK: "list_id", DateColumn: "scan_date"},
		{Name: "quant_daily_list_item", PK: "item_id", DateColumn: "trade_date", MarketColumn: "market"},
		{Name: "quant_factor_snapshot", PK: "snapshot_id", DateColumn: "create_time", MarketColumn: "market"},
		{Name: "quant_readmodel_snapshot", PK: "snapshot_id", DateColumn: "create_time"},
	},
	"mysql.trade": {
		{Name: "plat_auto_trade_decision", PK: "decision_id", DateColumn: "create_time", MarketColumn: "market",
			TrimColumns: map[string]bool{"reason": true, "error": true}},
		{Name: "plat_ai_trade_run_log", PK: "run_id", DateColumn: "create_time",
			TrimColumns: map[string]bool{
				"guardrail_snapshot": true, "candidates_snapshot": true, "opportunities_snapshot": true,
				"skipped_reasons": true, "message": true,
			}},
	},
}

var datasetAliases = map[string]string{
	"market": "mysql.market", "mysql.market": "mysql.market",
	"quant": "mysql.quant", "mysql.quant": "mysql.quant",
	"trade": "mysql.trade", "mysql.trade": "mysql.trade",
	"influx": influxDataset, "influx.daily": influxDataset, "daily": influxDataset,
}

var tableByName = map[string]TableSpec{}

func init() {
	for _, specs := range datasetTables {
		for _, spec := range specs {
			tableByName[spec.Name] = spec
		}
	}
}

type dailyPageReader interface {
	QueryDailyPageKeyset(ctx context.Context, market, since, afterDate, afterSymbol string, pageSize int) ([]klineread.DailyPageRow, error)
	QueryDailyPage(ctx context.Context, market, since string, pageSize, offset int) ([]klineread.DailyPageRow, error)
}

type userReader interface {
	GetUserByName(ctx context.Context, userName string) (*store.SysUser, error)
	GetUserBundle(ctx context.Context, userID int64) (*store.UserBundle, error)
}

type kvStore interface {
	Get(ctx context.Context, key string) (string, error)
	GetInt64(ctx context.Context, key string) (int64, error)
	IncrWithTTL(ctx context.Context, key string, ttl time.Duration) (int64, error)
	Set(ctx context.Context, key, val string, ttl time.Duration) error
	Del(ctx context.Context, keys ...string) error
}

type redisKV struct{ rdb *redis.Client }

func (r redisKV) Get(ctx context.Context, key string) (string, error) {
	return r.rdb.Get(ctx, key).Result()
}

func (r redisKV) GetInt64(ctx context.Context, key string) (int64, error) {
	return r.rdb.Get(ctx, key).Int64()
}

func (r redisKV) IncrWithTTL(ctx context.Context, key string, ttl time.Duration) (int64, error) {
	n, err := r.rdb.Incr(ctx, key).Result()
	if err != nil {
		return 0, err
	}
	_ = r.rdb.Expire(ctx, key, ttl).Err()
	return n, nil
}

func (r redisKV) Set(ctx context.Context, key, val string, ttl time.Duration) error {
	return r.rdb.Set(ctx, key, val, ttl).Err()
}

func (r redisKV) Del(ctx context.Context, keys ...string) error {
	return r.rdb.Del(ctx, keys...).Err()
}

type Service struct {
	cfg   *config.Config
	db    *store.DB
	users userReader
	kline dailyPageReader
	kv    kvStore
}

func New(cfg *config.Config, db *store.DB, rdb *redis.Client) *Service {
	s := &Service{cfg: cfg, db: db}
	if db != nil {
		s.users = db
		if db.DB != nil {
			kr := klineread.NewSQL(db.DB)
			if st, ok := kr.Store.(dailyPageReader); ok {
				s.kline = st
			}
		}
	}
	if rdb != nil {
		s.kv = redisKV{rdb: rdb}
	}
	return s
}

func AvailableDatasets() []string {
	return []string{"mysql.market", "mysql.quant", "mysql.trade", influxDataset}
}

func (s *Service) IssueToken(ctx context.Context, username, password string) (map[string]interface{}, error) {
	return s.IssueTokenFromIP(ctx, username, password, "")
}

func (s *Service) IssueTokenFromIP(ctx context.Context, username, password, clientIP string) (map[string]interface{}, error) {
	userName := strings.TrimSpace(username)
	if userName == "" || password == "" {
		return nil, errService("用户名或密码不能为空")
	}
	if err := s.checkRateLimit(ctx, userName, clientIP); err != nil {
		return nil, err
	}
	if s.users == nil {
		return nil, errService("服务未就绪")
	}
	user, err := s.users.GetUserByName(ctx, userName)
	if err != nil {
		return nil, err
	}
	if user == nil {
		_ = bcrypt.CompareHashAndPassword([]byte(dummyBcryptHash), []byte(password))
		return nil, s.recordAuthFailure(ctx, userName, clientIP)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(password)); err != nil {
		return nil, s.recordAuthFailure(ctx, userName, clientIP)
	}
	if user.Status == "1" {
		return nil, s.recordAuthFailure(ctx, userName, clientIP)
	}
	if s.kv != nil {
		_ = s.kv.Del(ctx, fmt.Sprintf("%s:%s", syncUserFailKey, userName))
	}

	bundle, err := s.users.GetUserBundle(ctx, user.UserID)
	if err != nil {
		return nil, err
	}
	if !isSyncAdmin(user.UserID, bundle) {
		return nil, errForbidden("仅管理员可同步数据")
	}
	sessionID, err := generateSessionID()
	if err != nil {
		return nil, err
	}
	token, err := s.createSyncToken(user, sessionID)
	if err != nil {
		return nil, err
	}
	if s.kv != nil {
		_ = s.kv.Set(ctx, fmt.Sprintf("%s:%s", syncRedisKeyPrefix, sessionID), token, syncTokenTTL)
	}
	return map[string]interface{}{
		"token":     token,
		"expiresIn": int(syncTokenTTL.Seconds()),
		"datasets":  AvailableDatasets(),
	}, nil
}

func (s *Service) checkRateLimit(ctx context.Context, userName, clientIP string) error {
	if s.kv == nil {
		return nil
	}
	if clientIP != "" {
		if n, err := s.kv.GetInt64(ctx, fmt.Sprintf("%s:%s", syncIPFailKey, clientIP)); err == nil && n >= syncMaxFail {
			return errService(syncLockedMsg)
		}
	}
	if lock, err := s.kv.Get(ctx, fmt.Sprintf("%s:%s", syncUserLockKey, userName)); err == nil && lock != "" {
		return errService(syncLockedMsg)
	}
	if n, err := s.kv.GetInt64(ctx, fmt.Sprintf("%s:%s", syncUserFailKey, userName)); err == nil && n >= syncMaxFail {
		return errService(syncLockedMsg)
	}
	return nil
}

func (s *Service) recordAuthFailure(ctx context.Context, userName, clientIP string) error {
	if s.kv != nil {
		if clientIP != "" {
			_, _ = s.kv.IncrWithTTL(ctx, fmt.Sprintf("%s:%s", syncIPFailKey, clientIP), syncLockTTL)
		}
		failKey := fmt.Sprintf("%s:%s", syncUserFailKey, userName)
		if n, err := s.kv.IncrWithTTL(ctx, failKey, syncLockTTL); err == nil && n >= syncMaxFail {
			_ = s.kv.Set(ctx, fmt.Sprintf("%s:%s", syncUserLockKey, userName), userName, syncLockTTL)
			_ = s.kv.Del(ctx, failKey)
			return errService(syncLockedMsg)
		}
	}
	return errService(syncLoginFail)
}

func generateSessionID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func isSyncAdmin(userID int64, bundle *store.UserBundle) bool {
	if userID == 1 {
		return true
	}
	if bundle != nil {
		for _, role := range bundle.Roles {
			if role.RoleID == 1 || strings.EqualFold(strings.TrimSpace(role.RoleKey), "admin") {
				return true
			}
		}
	}
	return false
}

func (s *Service) createSyncToken(user *store.SysUser, sessionID string) (string, error) {
	alg := s.cfg.JWTAlgorithm
	if alg == "" {
		alg = "HS256"
	}
	claims := jwt.MapClaims{
		"user_id":    fmt.Sprintf("%d", user.UserID),
		"user_name":  user.UserName,
		"session_id": sessionID,
		"scope":      syncTokenScope,
		"aud":        syncTokenAud,
		"exp":        time.Now().UTC().Add(syncTokenTTL).Unix(),
	}
	return jwt.NewWithClaims(jwt.GetSigningMethod(alg), claims).SignedString([]byte(s.cfg.JWTSecret))
}

func (s *Service) VerifyPullToken(ctx context.Context, authorization string) (map[string]interface{}, error) {
	token, err := extractBearer(authorization)
	if err != nil {
		return nil, err
	}
	expectedAlg := s.cfg.JWTAlgorithm
	if expectedAlg == "" {
		expectedAlg = "HS256"
	}
	claims := jwt.MapClaims{}
	parsed, err := jwt.ParseWithClaims(token, claims, func(t *jwt.Token) (interface{}, error) {
		if t.Method.Alg() != expectedAlg {
			return nil, fmt.Errorf("unexpected jwt alg %s", t.Method.Alg())
		}
		return []byte(s.cfg.JWTSecret), nil
	}, jwt.WithAudience(syncTokenAud))
	if err != nil || !parsed.Valid {
		return nil, errAuth("同步令牌已失效，请重新登录")
	}
	if claims["scope"] != syncTokenScope {
		return nil, errAuth("同步令牌范围无效")
	}
	if claims["user_id"] == nil || fmt.Sprint(claims["user_id"]) == "" {
		return nil, errAuth("同步令牌不合法")
	}
	sessionID, _ := claims["session_id"].(string)
	if strings.TrimSpace(sessionID) == "" {
		return nil, errAuth("同步令牌不合法")
	}
	if s.kv != nil {
		stored, err := s.kv.Get(ctx, fmt.Sprintf("%s:%s", syncRedisKeyPrefix, sessionID))
		if err != nil || stored != token {
			return nil, errAuth("同步令牌已失效，请重新登录")
		}
	}
	out := map[string]interface{}{}
	for k, v := range claims {
		out[k] = v
	}
	return out, nil
}

type PullRequest struct {
	Datasets []string
	Markets  []string
	Since    string
	Cursor   interface{}
	Limit    *int
}

func (s *Service) Pull(ctx context.Context, req PullRequest) (map[string]interface{}, error) {
	datasets, err := normalizeDatasets(req.Datasets)
	if err != nil {
		return nil, err
	}
	markets := normalizeMarkets(req.Markets)
	since, err := normalizeSince(req.Since)
	if err != nil {
		return nil, err
	}
	pageSize := clampPageSize(req.Limit)
	current, err := parseCursor(req.Cursor)
	if err != nil {
		return nil, err
	}
	if current == nil {
		current = initialCursor(datasets, markets)
	}
	dataset := fmt.Sprint(current["dataset"])
	if !contains(datasets, dataset) {
		return nil, errService("cursor 与 datasets 不匹配")
	}
	if dataset == influxDataset {
		return s.pullDailyKlines(ctx, datasets, markets, since, current, pageSize)
	}
	return s.pullMySQL(ctx, datasets, markets, since, current, pageSize)
}

func (s *Service) pullMySQL(ctx context.Context, datasets, markets []string, since string, cursor map[string]interface{}, pageSize int) (map[string]interface{}, error) {
	dataset := fmt.Sprint(cursor["dataset"])
	table := fmt.Sprint(cursor["table"])
	if forbiddenTables[table] || tableByName[table].Name == "" {
		return nil, errService(fmt.Sprintf("拒绝同步表: %s", table))
	}
	spec := tableByName[table]
	lastPK := intFrom(cursor["pk"])
	rows, err := s.fetchTablePage(ctx, spec, lastPK, pageSize, markets, since)
	if err != nil {
		return map[string]interface{}{
			"dataset": dataset, "table": table, "rows": []interface{}{}, "rowCount": 0,
			"nextCursor": cursorValue(advanceMySQLCursor(datasets, cursor, lastPK, 0, pageSize, markets)),
			"skipped":    true, "reason": "表不存在或查询失败",
		}, nil
	}
	nextPK := lastPK
	if len(rows) > 0 {
		nextPK = intFrom(rows[len(rows)-1][spec.PK])
	}
	return map[string]interface{}{
		"dataset": dataset, "table": table, "rows": rows, "rowCount": len(rows),
		"nextCursor": cursorValue(advanceMySQLCursor(datasets, cursor, nextPK, len(rows), pageSize, markets)),
	}, nil
}

func (s *Service) fetchTablePage(ctx context.Context, spec TableSpec, lastPK, pageSize int, markets []string, since string) ([]map[string]interface{}, error) {
	quotedTable := quoteIdent(spec.Name)
	quotedPK := quoteIdent(spec.PK)
	clauses := []string{fmt.Sprintf("%s > ?", quotedPK)}
	args := []interface{}{lastPK}
	if spec.MarketColumn != "" && len(markets) > 0 {
		ph := make([]string, len(markets))
		for i, m := range markets {
			ph[i] = "?"
			args = append(args, m)
		}
		clauses = append(clauses, fmt.Sprintf("%s IN (%s)", quoteIdent(spec.MarketColumn), strings.Join(ph, ",")))
	}
	if spec.DateColumn != "" && since != "" {
		clauses = append(clauses, fmt.Sprintf("%s >= ?", quoteIdent(spec.DateColumn)))
		args = append(args, since)
	}
	args = append(args, pageSize)
	sqlText := fmt.Sprintf("SELECT * FROM %s WHERE %s ORDER BY %s ASC LIMIT ?",
		quotedTable, strings.Join(clauses, " AND "), quotedPK)
	rows, err := s.db.QueryContext(ctx, sqlText, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []map[string]interface{}{}
	for rows.Next() {
		raw := make([]interface{}, len(cols))
		ptrs := make([]interface{}, len(cols))
		for i := range raw {
			ptrs[i] = &raw[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := map[string]interface{}{}
		for i, col := range cols {
			row[col] = sanitizeValue(col, raw[i], spec.TrimColumns)
		}
		out = append(out, row)
	}
	return out, nil
}

// pullDailyKlines serves the legacy "influx.daily" dataset directly from MySQL
// market_price_history_daily via klineread keyset pagination (no InfluxDB dependency).
func (s *Service) pullDailyKlines(ctx context.Context, datasets, markets []string, since string, cursor map[string]interface{}, pageSize int) (map[string]interface{}, error) {
	market := strings.ToUpper(strFrom(cursor["market"]))
	if market == "" {
		market = markets[0]
	}
	if !allowedMarkets[market] {
		return nil, errService(fmt.Sprintf("不支持的市场: %s", market))
	}
	offset := intFrom(cursor["offset"])
	afterDate := strFrom(cursor["afterDate"])
	afterSymbol := strFrom(cursor["afterSymbol"])

	rows, reason := s.queryDailyKlinesMySQL(ctx, market, since, afterDate, afterSymbol, pageSize, offset)
	if reason != "" {
		return map[string]interface{}{
			"dataset": influxDataset, "klines": []interface{}{}, "rowCount": 0,
			"nextCursor": cursorValue(advanceDailyCursor(datasets, markets, map[string]interface{}{
				"dataset": influxDataset, "market": market, "offset": offset,
			}, nil, pageSize)),
			"skipped": true, "reason": reason,
		}, nil
	}

	klines := make([]map[string]interface{}, 0, len(rows))
	for _, r := range rows {
		mkt := r.Market
		if mkt == "" {
			mkt = market
		}
		klines = append(klines, map[string]interface{}{
			"market": mkt, "symbol": r.Symbol, "date": r.Date,
			"open": r.Open, "high": r.High, "low": r.Low,
			"close": r.Close, "volume": r.Volume,
		})
	}
	return map[string]interface{}{
		"dataset": influxDataset, "market": market, "klines": klines, "rowCount": len(klines),
		"nextCursor": cursorValue(advanceDailyCursor(datasets, markets, map[string]interface{}{
			"dataset": influxDataset, "market": market, "offset": offset,
		}, rows, pageSize)),
	}, nil
}

func (s *Service) queryDailyKlinesMySQL(ctx context.Context, market, since, afterDate, afterSymbol string, pageSize, offset int) ([]klineread.DailyPageRow, string) {
	if s.kline == nil {
		return nil, "日K数据源未配置"
	}
	var (
		rows []klineread.DailyPageRow
		err  error
	)
	if afterDate != "" || offset <= 0 {
		rows, err = s.kline.QueryDailyPageKeyset(ctx, market, since, afterDate, afterSymbol, pageSize)
	} else {
		rows, err = s.kline.QueryDailyPage(ctx, market, since, pageSize, offset)
	}
	if err != nil {
		return nil, "日K数据查询失败"
	}
	return rows, ""
}

func normalizeDatasets(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, errService("datasets 不能为空")
	}
	out := []string{}
	seen := map[string]bool{}
	for _, item := range raw {
		key := strings.TrimSpace(strings.ToLower(item))
		ds := datasetAliases[key]
		if ds == "" {
			ds = datasetAliases[strings.TrimSpace(item)]
		}
		if ds == "" {
			return nil, errService(fmt.Sprintf("不支持的数据集: %s", item))
		}
		if !seen[ds] {
			seen[ds] = true
			out = append(out, ds)
		}
	}
	if len(out) == 0 {
		return nil, errService("datasets 不能为空")
	}
	return out, nil
}

func normalizeMarkets(raw []string) []string {
	if len(raw) == 0 {
		return []string{"US", "CN", "HK"}
	}
	out := []string{}
	for _, item := range raw {
		m := strings.ToUpper(strings.TrimSpace(item))
		if !allowedMarkets[m] {
			continue
		}
		if !contains(out, m) {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return []string{"US", "CN", "HK"}
	}
	return out
}

func normalizeSince(raw string) (string, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", nil
	}
	if !dateRE.MatchString(text) {
		return "", errService("since 必须为 YYYY-MM-DD")
	}
	return text, nil
}

func clampPageSize(limit *int) int {
	if limit == nil {
		return syncPageDefault
	}
	if *limit < 1 {
		return syncPageDefault
	}
	if *limit > syncPageMax {
		return syncPageMax
	}
	return *limit
}

func parseCursor(cursor interface{}) (map[string]interface{}, error) {
	if cursor == nil {
		return nil, nil
	}
	switch v := cursor.(type) {
	case map[string]interface{}:
		return v, nil
	case string:
		text := strings.TrimSpace(v)
		if text == "" {
			return nil, nil
		}
		if strings.Contains(text, "|") {
			parts := strings.Split(text, "|")
			if len(parts) >= 3 {
				return map[string]interface{}{"dataset": parts[0], "table": parts[1], "pk": parts[2]}, nil
			}
		}
		if strings.Contains(text, ":") {
			parts := strings.SplitN(text, ":", 2)
			return map[string]interface{}{"table": parts[0], "pk": parts[1]}, nil
		}
		return nil, errService("cursor 格式不合法")
	default:
		return nil, errService("cursor 格式不合法")
	}
}

func initialCursor(datasets, markets []string) map[string]interface{} {
	ds := datasets[0]
	if ds == influxDataset {
		return map[string]interface{}{"dataset": ds, "market": markets[0], "offset": 0}
	}
	return map[string]interface{}{"dataset": ds, "table": datasetTables[ds][0].Name, "pk": 0}
}

func advanceMySQLCursor(datasets []string, cursor map[string]interface{}, lastPK, rowCount, pageSize int, markets []string) map[string]interface{} {
	dataset := fmt.Sprint(cursor["dataset"])
	table := fmt.Sprint(cursor["table"])
	if rowCount >= pageSize {
		return map[string]interface{}{"dataset": dataset, "table": table, "pk": lastPK}
	}
	specs := datasetTables[dataset]
	names := make([]string, len(specs))
	for i, s := range specs {
		names[i] = s.Name
	}
	index := indexOf(names, table)
	if index >= 0 && index+1 < len(names) {
		return map[string]interface{}{"dataset": dataset, "table": names[index+1], "pk": 0}
	}
	nxt := nextDataset(datasets, dataset)
	if nxt == "" {
		return nil
	}
	if nxt == influxDataset {
		return map[string]interface{}{"dataset": nxt, "market": markets[0], "offset": 0}
	}
	return map[string]interface{}{"dataset": nxt, "table": datasetTables[nxt][0].Name, "pk": 0}
}

func advanceDailyCursor(datasets, markets []string, cursor map[string]interface{}, rows []klineread.DailyPageRow, pageSize int) map[string]interface{} {
	market := strings.ToUpper(strFrom(cursor["market"]))
	offset := intFrom(cursor["offset"]) + len(rows)
	if len(rows) >= pageSize {
		last := rows[len(rows)-1]
		return map[string]interface{}{
			"dataset":     influxDataset,
			"market":      market,
			"offset":      offset,
			"afterDate":   last.Date,
			"afterSymbol": last.Symbol,
		}
	}
	index := indexOf(markets, market)
	if index >= 0 && index+1 < len(markets) {
		return map[string]interface{}{"dataset": influxDataset, "market": markets[index+1], "offset": 0}
	}
	nxt := nextDataset(datasets, influxDataset)
	if nxt == "" || nxt == influxDataset {
		return nil
	}
	return map[string]interface{}{"dataset": nxt, "table": datasetTables[nxt][0].Name, "pk": 0}
}

func cursorValue(m map[string]interface{}) interface{} {
	if m == nil {
		return nil
	}
	return m
}

func nextDataset(datasets []string, current string) string {
	for i, ds := range datasets {
		if ds == current && i+1 < len(datasets) {
			return datasets[i+1]
		}
	}
	return ""
}

func quoteIdent(name string) string {
	if !identRE.MatchString(name) {
		panic(errService("非法数据表或字段名"))
	}
	return "`" + name + "`"
}

func sanitizeValue(column string, raw interface{}, trimCols map[string]bool) interface{} {
	lower := strings.ToLower(column)
	if sensitiveColumns[lower] {
		return nil
	}
	switch v := raw.(type) {
	case nil:
		return nil
	case []byte:
		s := string(v)
		if trimCols[lower] || len(s) > syncTextTrim {
			return trimText(s)
		}
		return s
	case time.Time:
		return v.Format("2006-01-02 15:04:05")
	case sql.NullString:
		if !v.Valid {
			return nil
		}
		if trimCols[lower] || len(v.String) > syncTextTrim {
			return trimText(v.String)
		}
		return v.String
	case sql.NullInt64:
		if !v.Valid {
			return nil
		}
		return v.Int64
	case sql.NullFloat64:
		if !v.Valid {
			return nil
		}
		return v.Float64
	case sql.NullTime:
		if !v.Valid {
			return nil
		}
		return v.Time.Format("2006-01-02 15:04:05")
	default:
		s := fmt.Sprint(v)
		if trimCols[lower] || len(s) > syncTextTrim {
			return trimText(s)
		}
		return v
	}
}

func trimText(s string) string {
	if len(s) <= syncTextTrim {
		return s
	}
	return s[:syncTextTrim] + "…"
}

func extractBearer(authorization string) (string, error) {
	raw := strings.TrimSpace(authorization)
	if raw == "" {
		return "", errAuth("同步令牌不合法")
	}
	if strings.HasPrefix(strings.ToLower(raw), "bearer") {
		parts := strings.SplitN(raw, " ", 2)
		if len(parts) != 2 || strings.TrimSpace(parts[1]) == "" {
			return "", errAuth("同步令牌不合法")
		}
		return strings.TrimSpace(parts[1]), nil
	}
	return raw, nil
}

func strFrom(v interface{}) string {
	if v == nil {
		return ""
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	if s == "<nil>" {
		return ""
	}
	return s
}

func contains(list []string, item string) bool {
	for _, v := range list {
		if v == item {
			return true
		}
	}
	return false
}

func indexOf(list []string, item string) int {
	for i, v := range list {
		if v == item {
			return i
		}
	}
	return -1
}

func intFrom(v interface{}) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	case string:
		var n int
		fmt.Sscanf(x, "%d", &n)
		return n
	default:
		return 0
	}
}

type serviceError struct{ msg string }

func errService(msg string) error     { return &serviceError{msg: msg} }
func (e *serviceError) Error() string { return e.msg }

type authError struct{ msg string }

func errAuth(msg string) error     { return &authError{msg: msg} }
func (e *authError) Error() string { return e.msg }

type forbiddenError struct{ msg string }

func errForbidden(msg string) error     { return &forbiddenError{msg: msg} }
func (e *forbiddenError) Error() string { return e.msg }

func IsAuthError(err error) bool {
	var e *authError
	return errors.As(err, &e)
}

func IsForbiddenError(err error) bool {
	var e *forbiddenError
	return errors.As(err, &e)
}

func IsServiceError(err error) bool {
	var e *serviceError
	return errors.As(err, &e)
}
