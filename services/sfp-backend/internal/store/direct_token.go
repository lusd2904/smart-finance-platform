package store

import (
	"context"
	"database/sql"
	"strings"
)

// DirectAccessToken 表示一条服务端仅存 SHA-256 哈希的长期可吊销直达令牌。
type DirectAccessToken struct {
	ID        int64
	TokenHash string
	UserID    int64
	UserName  string
	Remark    string
	Enabled   bool
	ExpiresAt sql.NullTime
}

// ListActiveDirectTokens 返回当前处于启用且未过期状态的全部直达令牌元数据（供常量时间哈希比对）。
func (db *DB) ListActiveDirectTokens(ctx context.Context) ([]DirectAccessToken, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT id, token_hash, user_id, user_name, IFNULL(remark, ''), enabled, expires_at
		FROM direct_access_tokens
		WHERE enabled = 1 AND (expires_at IS NULL OR expires_at > NOW())
		ORDER BY id ASC
		LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []DirectAccessToken
	for rows.Next() {
		var item DirectAccessToken
		var enabledInt int
		if err := rows.Scan(
			&item.ID,
			&item.TokenHash,
			&item.UserID,
			&item.UserName,
			&item.Remark,
			&enabledInt,
			&item.ExpiresAt,
		); err != nil {
			return nil, err
		}
		item.Enabled = enabledInt == 1
		out = append(out, item)
	}
	return out, rows.Err()
}

// TouchDirectTokenUsage 记录直达令牌最近一次成功换票的时间与客户端 IP。
func (db *DB) TouchDirectTokenUsage(ctx context.Context, id int64, clientIP string) error {
	ip := strings.TrimSpace(clientIP)
	if len(ip) > 64 {
		ip = ip[:64]
	}
	_, err := db.ExecContext(ctx,
		`UPDATE direct_access_tokens SET last_used_at = NOW(), last_used_ip = ? WHERE id = ?`,
		ip, id,
	)
	return err
}
