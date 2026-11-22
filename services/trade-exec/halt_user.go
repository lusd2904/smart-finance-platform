package tradeexec

import (
	"context"
	"fmt"
)

// FIX 2026-11-22 (T1): 用户级停机键与 context 绑定工具，供 quant-worker 等调用方统一使用。
// 键名必须与 trade-api service.UserHaltRedisKey、data-api readHalt 保持一致。

// UserHaltRedisKey 返回用户级紧急停机的 Redis 键（sfp:trade:halt:user:<id>）。
func UserHaltRedisKey(userID int64) string {
	return fmt.Sprintf("%s:user:%d", HaltRedisKey, userID)
}

type haltUserCtxKey struct{}

// WithHaltUserID 把下单用户绑定到 ctx，供 SDKBroker.HaltCheck 同时校验全局与用户级停机。
func WithHaltUserID(ctx context.Context, userID int64) context.Context {
	if userID <= 0 {
		return ctx
	}
	return context.WithValue(ctx, haltUserCtxKey{}, userID)
}

// HaltUserIDFromContext 取出 WithHaltUserID 绑定的用户 ID，未绑定时返回 0。
func HaltUserIDFromContext(ctx context.Context) int64 {
	if ctx == nil {
		return 0
	}
	v, _ := ctx.Value(haltUserCtxKey{}).(int64)
	return v
}
