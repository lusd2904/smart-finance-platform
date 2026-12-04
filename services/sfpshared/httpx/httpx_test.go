package httpx

import (
	"context"
	"errors"
	"testing"
	"time"
)

type errCounter struct{}

func (errCounter) IncrWithTTL(context.Context, string, time.Duration) (int64, error) {
	return 0, errors.New("redis down")
}

func TestPublicErrorMsg(t *testing.T) {
	if got := PublicErrorMsg("svc", nil); got != "操作失败" {
		t.Fatalf("nil err -> %q", got)
	}
	if got := PublicErrorMsg("svc", errors.New("Error 1045: dial tcp 10.0.0.2:3306 connection refused")); got != "服务内部错误，请稍后重试" {
		t.Fatalf("non-cjk raw sql error must be redacted, got %q", got)
	}
	if got := PublicErrorMsg("svc", errors.New("锁定清单条目失败: Error 1213 deadlock")); got != "锁定清单条目失败" {
		t.Fatalf("cjk error with internal detail must keep only prefix, got %q", got)
	}
	if got := PublicErrorMsg("svc", errors.New("用户名或密码错误")); got != "用户名或密码错误" {
		t.Fatalf("cjk business message must be preserved, got %q", got)
	}
	if got := PublicErrorMsg("svc", errors.New("Error 1062 (23000): Duplicate entry '张三' for key 'uk'")); got != "服务内部错误，请稍后重试" {
		t.Fatalf("driver error containing CJK user payload must be redacted, got %q", got)
	}
	if got := PublicErrorMsg("svc", NewPublicError("自定义安全提示")); got != "自定义安全提示" {
		t.Fatalf("PublicError must pass through, got %q", got)
	}
}

func TestAllowFixedWindow(t *testing.T) {
	ctx := context.Background()
	counter := NewMemoryWindowCounter()
	key := FixedWindowKey("test:rl", 42, time.Minute, time.Unix(120, 0))
	if key != "test:rl:42:2" {
		t.Fatalf("unexpected bucket key: %q", key)
	}

	for i := 1; i <= 3; i++ {
		ok, count, err := AllowFixedWindow(ctx, counter, key, 3, time.Minute)
		if err != nil || !ok || count != int64(i) {
			t.Fatalf("call %d expected ok=true count=%d, got ok=%v count=%d err=%v", i, i, ok, count, err)
		}
	}
	ok, count, err := AllowFixedWindow(ctx, counter, key, 3, time.Minute)
	if err != nil || ok || count != 4 {
		t.Fatalf("4th call must be rejected, got ok=%v count=%d err=%v", ok, count, err)
	}

	// Nil counter & failing backend fail open cleanly.
	if ok, _, _ := AllowFixedWindow(ctx, nil, key, 3, time.Minute); !ok {
		t.Fatal("nil counter must allow")
	}
	if ok, _, err := AllowFixedWindow(ctx, errCounter{}, key, 3, time.Minute); !ok || err == nil {
		t.Fatalf("failing counter should fail open with err, got ok=%v err=%v", ok, err)
	}

	// MemoryWindowCounter stays bounded and purges expired keys.
	bounded := &MemoryWindowCounter{buckets: map[string]memBucket{}, maxBuckets: 50}
	for i := 0; i < 120; i++ {
		k := FixedWindowKey("bounded", i, time.Millisecond, time.Now())
		if _, err := bounded.IncrWithTTL(ctx, k, time.Nanosecond); err != nil {
			t.Fatal(err)
		}
	}
	if len(bounded.buckets) > 50 {
		t.Fatalf("MemoryWindowCounter exceeded maxBuckets=50: len=%d", len(bounded.buckets))
	}
}
