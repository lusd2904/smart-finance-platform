package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/timeutil"
)

const (
	// Dummy bcrypt hash used to equalize response time when the user does not exist or is disabled.
	dummyBcryptHash = "$2a$10$yhGaybKdlHbRgxVjm/1mBuERdVHFDs8HSaBdLpkFnVDne1QF8rTBa"
)

// ErrInvalidCredentials is returned for missing, disabled, or wrong-password accounts
// with a uniform user-facing message to prevent user enumeration.
var ErrInvalidCredentials = errors.New("用户名或密码错误")

type SysUserAuth struct {
	UserID   int64
	UserName string
	Password string
	Status   string
	DelFlag  string
}

func (s *Store) AuthenticateUser(ctx context.Context, userName, password string) (*SysUserAuth, error) {
	userName = strings.TrimSpace(userName)
	if userName == "" || password == "" {
		return nil, fmt.Errorf("用户名或密码不能为空")
	}
	row := s.db.QueryRowContext(ctx, `
SELECT user_id, user_name, password, status, del_flag
FROM sys_user WHERE user_name = ? LIMIT 1`, userName)
	var u SysUserAuth
	if err := row.Scan(&u.UserID, &u.UserName, &u.Password, &u.Status, &u.DelFlag); err != nil {
		if err == sql.ErrNoRows {
			_ = bcrypt.CompareHashAndPassword([]byte(dummyBcryptHash), []byte(password))
			return nil, ErrInvalidCredentials
		}
		return nil, err
	}
	if u.DelFlag != "0" || u.Status != "0" {
		_ = bcrypt.CompareHashAndPassword([]byte(dummyBcryptHash), []byte(password))
		return nil, ErrInvalidCredentials
	}
	if err := bcrypt.CompareHashAndPassword([]byte(u.Password), []byte(password)); err != nil {
		return nil, ErrInvalidCredentials
	}
	return &u, nil
}

// OpenReqExportPerm 是开放接口导出需求看板所需的权限（与站内 /ai/req/items/export 一致，S6）。
const OpenReqExportPerm = "ai:req:list"

// UserHasPerm 判断用户是否持有指定菜单权限（管理员角色 role_id=1 视为拥有全部权限）。
// FIX 2026-11-22 (S6): Open Token 签发与 /open/requirements 访问都需要校验权限，而不仅是"能登录"。
func (s *Store) UserHasPerm(ctx context.Context, userID int64, perm string) (bool, error) {
	if s == nil || s.db == nil || userID <= 0 || strings.TrimSpace(perm) == "" {
		return false, nil
	}
	var n int
	err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM sys_user u
JOIN sys_user_role ur ON ur.user_id = u.user_id
JOIN sys_role r ON r.role_id = ur.role_id AND r.status = '0' AND r.del_flag = '0'
LEFT JOIN sys_role_menu rm ON rm.role_id = r.role_id
LEFT JOIN sys_menu m ON m.menu_id = rm.menu_id AND m.status = '0'
WHERE u.user_id = ? AND u.status = '0' AND u.del_flag = '0'
  AND (r.role_id = 1 OR LOWER(TRIM(r.role_key)) = 'admin' OR m.perms = '*:*:*' OR m.perms = ?)`, userID, perm).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func ExportReqItems(ctx context.Context, st *Store, status string) (map[string]interface{}, error) {
	items, err := st.ListReqItems(ctx, status)
	if err != nil {
		return nil, err
	}
	rows := make([]map[string]interface{}, 0, len(items))
	for _, item := range items {
		rows = append(rows, FormatReqItem(item))
	}
	return map[string]interface{}{
		"exportedAt":   timeutil.NowBeijingRFC(),
		"statusFilter": status,
		"items":        rows,
	}, nil
}

func FormatOpenToken(token string, expiresMinutes int) map[string]interface{} {
	return map[string]interface{}{
		"token": token, "expiresIn": expiresMinutes * 60, "tokenType": "Bearer",
	}
}

func OpenTokenRedisKey(sessionID string) string {
	return "open_token:" + sessionID
}

func OpenTokenTTL() time.Duration {
	return 60 * time.Minute
}
