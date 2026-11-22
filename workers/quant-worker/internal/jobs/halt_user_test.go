package jobs

import (
	"context"
	"testing"

	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

// FIX 2026-11-22 (T1) 回归测试：用户级停机必须阻断自动交易。
func TestReadHaltFailClosedChecksUserKey(t *testing.T) {
	ctx := context.Background()
	kv := newMemKV()
	if st, err := readHaltFailClosed(ctx, kv, 7); err != nil || st.Halted {
		t.Fatalf("no halt keys must not halt: %+v %v", st, err)
	}
	kv.vals[tradeexec.UserHaltRedisKey(7)] = `{"halted":true,"reason":"账户停机"}`
	if st, _ := readHaltFailClosed(ctx, kv, 7); !st.Halted {
		t.Fatal("user-level halt must be honored")
	}
	if st, _ := readHaltFailClosed(ctx, kv, 8); st.Halted {
		t.Fatal("other users must not be affected")
	}
	if st, _ := readHaltFailClosed(ctx, kv); st.Halted {
		t.Fatal("global-only check must ignore user keys")
	}
}
