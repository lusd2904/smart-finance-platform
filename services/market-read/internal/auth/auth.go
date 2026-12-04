package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/market-read/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/rbac"
)

var ErrUserLoadFailed = rbac.ErrUserLoadFailed

type User struct {
	UserID      int64
	Permissions []string
}

type Authenticator struct {
	cfg   *config.Config
	redis *redis.Client
	db    *sql.DB
}

func New(cfg *config.Config, redis *redis.Client) *Authenticator {
	return &Authenticator{cfg: cfg, redis: redis}
}

// NewWithDB constructs an Authenticator with MySQL RBAC fallback (R6).
func NewWithDB(cfg *config.Config, redis *redis.Client, db *sql.DB) *Authenticator {
	return &Authenticator{cfg: cfg, redis: redis, db: db}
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

type redisKV struct{ r *redis.Client }

func (k redisKV) Get(ctx context.Context, key string) (string, bool, error) {
	v, err := k.r.Get(ctx, key).Result()
	if err == redis.Nil {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return v, true, nil
}

func (k redisKV) Set(ctx context.Context, key, val string, ttl time.Duration) error {
	return k.r.Set(ctx, key, val, ttl).Err()
}

func (a *Authenticator) Authenticate(ctx context.Context, header string) (*User, error) {
	token, err := rbac.ParseBearer(header)
	if err != nil {
		return nil, err
	}
	return a.AuthenticateToken(ctx, token)
}

func (a *Authenticator) AuthenticateToken(ctx context.Context, token string) (*User, error) {
	userID, err := a.VerifySession(ctx, token)
	if err != nil {
		return nil, err
	}
	var kv rbac.RedisKV
	if a.redis != nil {
		kv = redisKV{r: a.redis}
	}
	perms, _, err := rbac.LoadPermissions(ctx, kv, a.db, userID, a.cfg.JWTRedisExpire)
	if err != nil {
		return nil, err
	}
	return &User{UserID: userID, Permissions: perms}, nil
}

func (a *Authenticator) VerifySession(ctx context.Context, token string) (int64, error) {
	return a.verifySession(ctx, token, true, false)
}

// VerifySessionNoRefresh re-verifies session validity and active user status without extending Redis TTL.
func (a *Authenticator) VerifySessionNoRefresh(ctx context.Context, token string) (int64, error) {
	return a.verifySession(ctx, token, false, true)
}

func (a *Authenticator) verifySession(ctx context.Context, token string, refresh bool, checkUserActive bool) (int64, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return 0, errors.New("用户未登录，请先完成登录")
	}
	claims := jwt.MapClaims{}
	parsed, err := jwt.ParseWithClaims(token, claims, func(t *jwt.Token) (interface{}, error) {
		if t.Method.Alg() != a.cfg.JWTAlgorithm {
			return nil, fmt.Errorf("unexpected jwt alg %s", t.Method.Alg())
		}
		return []byte(a.cfg.JWTSecret), nil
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
	userID, err := rbac.ParsePositiveInt64(userIDRaw)
	if err != nil {
		return 0, errors.New("用户token不合法")
	}

	if a.redis == nil {
		return 0, fmt.Errorf("%w: session redis not initialized", ErrUserLoadFailed)
	}
	redisKey := fmt.Sprintf("access_token:%d", userID)
	if a.cfg.AppSameTimeLogin && sessionID != "" {
		redisKey = fmt.Sprintf("access_token:%s", sessionID)
	}
	stored, err := a.redis.Get(ctx, redisKey).Result()
	if err != nil {
		if errors.Is(err, redis.Nil) {
			return 0, errors.New("用户token已失效，请重新登录")
		}
		return 0, fmt.Errorf("%w: %w", ErrUserLoadFailed, err)
	}
	if !rbac.ConstantTimeTokenEqual(stored, token) {
		return 0, errors.New("用户token已失效，请重新登录")
	}
	if checkUserActive && a.db != nil {
		var status, delFlag string
		if derr := a.db.QueryRowContext(ctx, "SELECT status, del_flag FROM sys_user WHERE user_id = ? LIMIT 1", userID).Scan(&status, &delFlag); derr != nil {
			if errors.Is(derr, sql.ErrNoRows) {
				return 0, errors.New("用户不存在或已删除")
			}
			return 0, fmt.Errorf("%w: %w", ErrUserLoadFailed, derr)
		}
		if status != "0" || delFlag != "0" {
			return 0, errors.New("用户已被停用或删除")
		}
	}
	if refresh {
		_ = a.redis.Expire(ctx, redisKey, a.cfg.JWTRedisExpire).Err()
	}
	return userID, nil
}

func (u *User) HasPerm(required ...string) bool {
	if u == nil {
		return false
	}
	return rbac.HasPerm(u.Permissions, required...)
}
