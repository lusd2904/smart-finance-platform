package rbac

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// ErrUserLoadFailed indicates transient DB failure when loading RBAC permissions
// (R6/R7). Middlewares must return 5xx rather than 401 so clients are not logged out.
var ErrUserLoadFailed = errors.New("用户信息加载失败，请稍后重试")

// ErrUserInvalid indicates the user does not exist or is disabled/deleted, or cache is missing without DB fallback.
var ErrUserInvalid = errors.New("用户token已失效，请重新登录")

const (
	currentUserKeyPrefix = "current_user:"
	currentUserEpochKey  = "current_user_epoch"
)

// RedisKV abstracts string get/set operations so services/sfpshared/rbac needs no external Redis dependency.
type RedisKV interface {
	Get(ctx context.Context, key string) (val string, found bool, err error)
	Set(ctx context.Context, key, val string, ttl time.Duration) error
}

type cachedPayload struct {
	Epoch string `json:"epoch"`
	User  struct {
		UserID      int64    `json:"userId,omitempty"`
		UserName    string   `json:"userName,omitempty"`
		Permissions []string `json:"permissions"`
		Roles       []string `json:"roles,omitempty"`
	} `json:"user"`
}

// LoadPermissions resolves permissions and userName for userID via Redis cache first
// and transparently falls back to MySQL RBAC tables on cache miss/epoch mismatch (R6).
// When db is nil, cache miss/mismatch fails closed with ErrUserInvalid (preserving cache-only behavior).
func LoadPermissions(ctx context.Context, kv RedisKV, db *sql.DB, userID int64, cacheTTL time.Duration) ([]string, string, error) {
	if userID <= 0 {
		return nil, "", ErrUserInvalid
	}
	epoch := "0"
	if kv != nil {
		if ep, ok, err := kv.Get(ctx, currentUserEpochKey); err == nil && ok && ep != "" {
			epoch = ep
		} else if err != nil && db == nil {
			return nil, "", ErrUserInvalid
		}
		if raw, ok, err := kv.Get(ctx, fmt.Sprintf("%s%d", currentUserKeyPrefix, userID)); err == nil && ok {
			var p cachedPayload
			if json.Unmarshal([]byte(raw), &p) == nil {
				if p.Epoch == epoch {
					return p.User.Permissions, p.User.UserName, nil
				}
			}
		}
	}

	if db == nil {
		return nil, "", ErrUserInvalid
	}

	userName, perms, roles, err := loadUserFromDB(ctx, db, userID)
	if err != nil {
		return nil, "", err
	}

	if kv != nil && cacheTTL > 0 {
		var p cachedPayload
		p.Epoch = epoch
		p.User.UserID = userID
		p.User.UserName = userName
		p.User.Permissions = perms
		p.User.Roles = roles
		if b, merr := json.Marshal(p); merr == nil {
			_ = kv.Set(ctx, fmt.Sprintf("%s%d", currentUserKeyPrefix, userID), string(b), cacheTTL)
		}
	}
	return perms, userName, nil
}

func loadUserFromDB(ctx context.Context, db *sql.DB, userID int64) (string, []string, []string, error) {
	var userName string
	err := db.QueryRowContext(ctx, `
		SELECT user_name FROM sys_user
		WHERE status='0' AND del_flag='0' AND user_id=?`, userID).Scan(&userName)
	if err == sql.ErrNoRows {
		return "", nil, nil, ErrUserInvalid
	}
	if err != nil {
		return "", nil, nil, fmt.Errorf("%w: query sys_user: %w", ErrUserLoadFailed, err)
	}

	roleRows, err := db.QueryContext(ctx, `
		SELECT DISTINCT r.role_id, r.role_key
		FROM sys_user u
		LEFT JOIN sys_user_role ur ON u.user_id=ur.user_id
		LEFT JOIN sys_role r ON ur.role_id=r.role_id AND r.status='0' AND r.del_flag='0'
		WHERE u.status='0' AND u.del_flag='0' AND u.user_id=? AND r.role_id IS NOT NULL`, userID)
	if err != nil {
		return "", nil, nil, fmt.Errorf("%w: query sys_role: %w", ErrUserLoadFailed, err)
	}
	defer roleRows.Close()

	isAdmin := false
	var roles []string
	for roleRows.Next() {
		var rid int64
		var rkey string
		if err := roleRows.Scan(&rid, &rkey); err != nil {
			return "", nil, nil, fmt.Errorf("%w: scan sys_role: %w", ErrUserLoadFailed, err)
		}
		roles = append(roles, rkey)
		if rid == 1 || strings.EqualFold(strings.TrimSpace(rkey), "admin") {
			isAdmin = true
		}
	}
	if err := roleRows.Err(); err != nil {
		return "", nil, nil, fmt.Errorf("%w: roles rows: %w", ErrUserLoadFailed, err)
	}

	if isAdmin {
		return userName, []string{"*:*:*"}, roles, nil
	}

	menuRows, err := db.QueryContext(ctx, `
		SELECT DISTINCT IFNULL(m.perms, '')
		FROM sys_user u
		LEFT JOIN sys_user_role ur ON u.user_id=ur.user_id
		LEFT JOIN sys_role r ON ur.role_id=r.role_id AND r.status='0' AND r.del_flag='0'
		LEFT JOIN sys_role_menu rm ON r.role_id=rm.role_id
		LEFT JOIN sys_menu m ON rm.menu_id=m.menu_id AND m.status='0'
		WHERE u.status='0' AND u.del_flag='0' AND u.user_id=? AND m.menu_id IS NOT NULL`, userID)
	if err != nil {
		return "", nil, nil, fmt.Errorf("%w: query sys_menu: %w", ErrUserLoadFailed, err)
	}
	defer menuRows.Close()

	seen := map[string]struct{}{}
	perms := make([]string, 0)
	for menuRows.Next() {
		var perm string
		if err := menuRows.Scan(&perm); err != nil {
			return "", nil, nil, fmt.Errorf("%w: scan sys_menu: %w", ErrUserLoadFailed, err)
		}
		perm = strings.TrimSpace(perm)
		if perm != "" {
			if _, ok := seen[perm]; !ok {
				seen[perm] = struct{}{}
				perms = append(perms, perm)
			}
		}
	}
	if err := menuRows.Err(); err != nil {
		return "", nil, nil, fmt.Errorf("%w: menu rows: %w", ErrUserLoadFailed, err)
	}
	sort.Strings(perms)
	return userName, perms, roles, nil
}

// ConstantTimeTokenEqual compares stored and presented tokens without length-leak shortcuts.
func ConstantTimeTokenEqual(stored, presented string) bool {
	if stored == "" || presented == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(stored), []byte(presented)) == 1
}

// ParseBearer extracts a Bearer token from an Authorization header.
func ParseBearer(header string) (string, error) {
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

// HasPerm checks whether perms satisfies at least one required permission (or wildcard "*:*:*").
func HasPerm(perms []string, required ...string) bool {
	if len(perms) == 0 {
		return false
	}
	set := make(map[string]struct{}, len(perms))
	for _, p := range perms {
		if p == "*:*:*" {
			return true
		}
		set[p] = struct{}{}
	}
	for _, need := range required {
		if _, ok := set[need]; ok {
			return true
		}
	}
	return false
}

// ParsePositiveInt64 strictly parses an ASCII base-10 non-negative integer > 0.
func ParsePositiveInt64(s string) (int64, error) {
	if s == "" {
		return 0, fmt.Errorf("empty int")
	}
	var n int64
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return 0, fmt.Errorf("invalid int")
		}
		n = n*10 + int64(ch-'0')
	}
	if n <= 0 {
		return 0, fmt.Errorf("non-positive int")
	}
	return n, nil
}
