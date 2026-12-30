package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/store"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
)

const (
	cdTokenIPFailKey       = "cd_token_ip_fail"
	cdTokenIPReqKey        = "cd_token_ip_req"
	cdTokenIPMaxFailPerMin = 15
	cdTokenIPMaxReqPerMin  = 60
	cdTokenMinLen          = 32
	cdTokenRateWindow      = time.Minute
)

var (
	// ErrDirectTokenInvalid 表示免密直达令牌无效、已吊销、已过期或绑定用户不可用。
	ErrDirectTokenInvalid = errors.New("直达令牌无效或已失效")
	// ErrDirectTokenRateLimited 表示该客户端 IP 触发免密直达换票限流。
	ErrDirectTokenRateLimited = errors.New("请求过于频繁，请稍后再试")
)

// HashDirectToken 返回直达令牌的 SHA-256 小写十六进制摘要（用于落库与常量时间比对）。
func HashDirectToken(rawToken string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(rawToken)))
	return hex.EncodeToString(sum[:])
}

// LoginByDirectToken 通过长期可吊销高熵直达令牌换取标准会话（跳过图形验证码）。
// 仅比对 SHA-256 哈希，且不向日志输出明文令牌。
func (s *Service) LoginByDirectToken(ctx context.Context, rawToken, clientIP string) (string, error) {
	if s == nil || s.redis == nil || s.db == nil {
		return "", errors.New("认证服务未就绪")
	}

	now := time.Now()
	ip := strings.TrimSpace(clientIP)
	var failKey string
	if ip != "" {
		reqKey := httpx.FixedWindowKey(cdTokenIPReqKey, ip, cdTokenRateWindow, now)
		if n, err := s.incrFailWindow(ctx, reqKey, cdTokenRateWindow); err == nil && n > cdTokenIPMaxReqPerMin {
			return "", ErrDirectTokenRateLimited
		}
		failKey = httpx.FixedWindowKey(cdTokenIPFailKey, ip, cdTokenRateWindow, now)
		if n, err := s.redis.Get(ctx, failKey).Int64(); err == nil && n >= cdTokenIPMaxFailPerMin {
			return "", ErrDirectTokenRateLimited
		}
	}

	recordFail := func() {
		if failKey != "" {
			_, _ = s.incrFailWindow(ctx, failKey, cdTokenRateWindow)
		}
	}

	trimmed := strings.TrimSpace(rawToken)
	digestHex := HashDirectToken(trimmed)
	if len(trimmed) < cdTokenMinLen {
		recordFail()
		return "", ErrDirectTokenInvalid
	}

	candidates, err := s.db.ListActiveDirectTokens(ctx)
	if err != nil {
		return "", fmt.Errorf("load direct access tokens: %w", err)
	}

	var matched *store.DirectAccessToken
	digestBytes := []byte(digestHex)
	for i := range candidates {
		cand := candidates[i]
		candHash := strings.ToLower(strings.TrimSpace(cand.TokenHash))
		eq := subtle.ConstantTimeCompare([]byte(candHash), digestBytes)
		if eq == 1 && cand.Enabled && (!cand.ExpiresAt.Valid || now.Before(cand.ExpiresAt.Time)) {
			c := cand
			matched = &c
		}
	}
	if matched == nil {
		recordFail()
		return "", ErrDirectTokenInvalid
	}

	user, err := s.db.GetActiveUserByID(ctx, matched.UserID)
	if err != nil {
		return "", fmt.Errorf("load direct token user: %w", err)
	}
	if user == nil || user.Status == "1" || user.DelFlag != "0" {
		recordFail()
		return "", ErrDirectTokenInvalid
	}

	token, err := s.issueSession(ctx, user)
	if err != nil {
		return "", err
	}
	_ = s.db.TouchDirectTokenUsage(ctx, matched.ID, ip)
	return token, nil
}
