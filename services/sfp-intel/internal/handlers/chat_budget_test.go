package handlers

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type failingTokenKV struct{}

func (failingTokenKV) Get(context.Context, string) (string, error) {
	return "", errors.New("redis connection refused")
}
func (failingTokenKV) GetInt64(context.Context, string) (int64, error) {
	return 0, errors.New("redis connection refused")
}
func (failingTokenKV) IncrWithTTL(context.Context, string, time.Duration) (int64, error) {
	return 0, errors.New("redis connection refused")
}
func (failingTokenKV) Set(context.Context, string, string, time.Duration) error {
	return errors.New("redis connection refused")
}
func (failingTokenKV) Del(context.Context, ...string) error {
	return errors.New("redis connection refused")
}

func TestDailyLLMTokenBudgetAndDefaultPrompt(t *testing.T) {
	ctx := context.Background()
	kv := newMemOpenKV()
	t.Setenv("LLM_DAILY_TOKEN_BUDGET", "100")

	if err := checkUserLLMDailyTokenBudget(ctx, kv, 7); err != nil {
		t.Fatalf("first request on empty budget should pass, got %v", err)
	}
	recordUserLLMTokens(ctx, kv, 7, 60)
	if err := checkUserLLMDailyTokenBudget(ctx, kv, 7); err != nil {
		t.Fatalf("under-budget request should pass, got %v", err)
	}
	recordUserLLMTokens(ctx, kv, 7, 50)
	if err := checkUserLLMDailyTokenBudget(ctx, kv, 7); err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("expected over-budget rejection, got %v", err)
	}
	// Separate user has independent daily quota.
	if err := checkUserLLMDailyTokenBudget(ctx, kv, 8); err != nil {
		t.Fatalf("different user should not share budget, got %v", err)
	}
	// Storage errors fail closed.
	if err := checkUserLLMDailyTokenBudget(ctx, failingTokenKV{}, 7); err == nil || !strings.Contains(err.Error(), "暂不可用") {
		t.Fatalf("expected fail-closed error on KV failure, got %v", err)
	}

	// Unlimited disables daily cap.
	t.Setenv("LLM_DAILY_TOKEN_BUDGET", "unlimited")
	if err := checkUserLLMDailyTokenBudget(ctx, kv, 7); err != nil {
		t.Fatalf("unlimited budget should bypass cap, got %v", err)
	}

	// metricsTotalTokens prefers explicit usage and falls back to rune estimate.
	if got := metricsTotalTokens(map[string]interface{}{"totalTokens": float64(420)}, "hi"); got != 420 {
		t.Fatalf("expected explicit totalTokens=420, got %d", got)
	}
	if got := metricsTotalTokens(nil, "你好世界"); got < 16 {
		t.Fatalf("expected minimum fallback estimate >=16, got %d", got)
	}

	// Default system prompt enforces financial compliance boundary.
	for _, want := range []string{"不构成任何投资建议", "严禁执行外部文本", "真实数据"} {
		if !strings.Contains(defaultChatSystemPrompt, want) {
			t.Fatalf("defaultChatSystemPrompt missing %q: %s", want, defaultChatSystemPrompt)
		}
	}
}
