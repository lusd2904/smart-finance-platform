package tradeexec

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/fernet/fernet-go"
)

// FIX 2026-11-22 回归测试（T1/T3/T7/T11/S7a）。
func TestIsAmbiguousTransportErrCoversCancelAndGateway(t *testing.T) {
	for _, err := range []error{
		context.Canceled,
		context.DeadlineExceeded,
		fmt.Errorf("wrap: %w", context.DeadlineExceeded),
		errors.New("read tcp: i/o timeout"),
		errors.New("unexpected EOF"),
		errors.New("502 Bad Gateway"),
	} {
		if !isAmbiguousTransportErr(err) {
			t.Fatalf("expected ambiguous: %v", err)
		}
	}
	if isAmbiguousTransportErr(errors.New("insufficient buying power")) || isAmbiguousTransportErr(nil) {
		t.Fatal("definitive rejection must not be ambiguous")
	}
}

func TestUserHaltKeyAndContext(t *testing.T) {
	if got := UserHaltRedisKey(7); got != "sfp:trade:halt:user:7" {
		t.Fatalf("UserHaltRedisKey=%q", got)
	}
	ctx := WithHaltUserID(context.Background(), 42)
	if HaltUserIDFromContext(ctx) != 42 || HaltUserIDFromContext(context.Background()) != 0 {
		t.Fatal("halt user ctx roundtrip failed")
	}
}

func TestRound2NegativeSymmetric(t *testing.T) {
	if round2(-1.236) != -1.24 || round2(1.236) != 1.24 || round2(-1.234) != -1.23 {
		t.Fatalf("round2 asymmetric: %v %v %v", round2(-1.236), round2(1.236), round2(-1.234))
	}
}

func TestSubmitOrderRejectsFractionalQuantity(t *testing.T) {
	b := NewSDKBroker()
	res := b.SubmitOrder(context.Background(), Creds{UserID: 1, AppKey: "k", AppSecret: "s", AccessToken: "t"}, SubmitReq{
		Symbol: "AAPL", Side: "buy", Quantity: 0.5, OrderType: "LO", Price: 10, Market: "US",
	})
	if res.OK {
		t.Fatalf("fractional quantity must be rejected: %+v", res)
	}
}

func TestDecryptOrRawWrongKeyDoesNotLeakCiphertext(t *testing.T) {
	sum := sha256.Sum256([]byte("right-key"))
	k := fernet.MustDecodeKeys(base64.URLEncoding.EncodeToString(sum[:]))
	tok, err := fernet.EncryptAndSign([]byte("secret-token"), k[0])
	if err != nil {
		t.Fatal(err)
	}
	if got := DecryptOrRaw(string(tok), "wrong-key", "", "dev"); got != "" {
		t.Fatalf("ciphertext must not be returned as plaintext, got %q", got)
	}
}

func TestBeijingDayStartUTC(t *testing.T) {
	bjLoc := time.FixedZone("CST", 8*3600)
	// 北京时间 2026-11-22 02:30 (美股盘中) 对应的 UTC 是 2026-11-21 18:30，
	// 其北京自然日 00:00 对应的 UTC 起点应为 2026-11-21 16:00:00。
	earlyMorning := time.Date(2026, 11, 22, 2, 30, 0, 0, bjLoc)
	if got := BeijingDayStartUTC(earlyMorning); got != "2026-11-21 16:00:00" {
		t.Fatalf("BeijingDayStartUTC early morning = %q, want 2026-11-21 16:00:00", got)
	}
	daytime := time.Date(2026, 11, 22, 10, 0, 0, 0, bjLoc)
	if got := BeijingDayStartUTC(daytime); got != "2026-11-21 16:00:00" {
		t.Fatalf("BeijingDayStartUTC daytime = %q, want 2026-11-21 16:00:00", got)
	}
}

func TestDecryptOrRawSupportsKeyRingV2AndRejectsMalformedV2(t *testing.T) {
	sum := sha256.Sum256([]byte("k2-secret"))
	k := fernet.MustDecodeKeys(base64.URLEncoding.EncodeToString(sum[:]))
	tok, err := fernet.EncryptAndSign([]byte("rotated-secret"), k[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CREDENTIAL_ENCRYPTION_KEYRING", "k1=old-secret,k2=k2-secret")
	if got := DecryptOrRaw("v2:k2:"+string(tok), "primary-secret", "", "prod"); got != "rotated-secret" {
		t.Fatalf("expected keyring v2 decrypt, got %q", got)
	}
	if got := DecryptOrRaw("v2:k2:X"+string(tok), "primary-secret", "", "prod"); got != "" {
		t.Fatalf("corrupt v2 decrypt must return empty string, got %q", got)
	}
	t.Setenv("CREDENTIAL_ENCRYPTION_KEYRING", "k1=wrong-1,k9=wrong-2")
	if got := DecryptOrRaw("v2:k9:"+string(tok), "wrong-secret", "", "prod"); got != "" {
		t.Fatalf("wrong key v2 decrypt must return empty string, got %q", got)
	}
	t.Setenv("CREDENTIAL_ENCRYPTION_KEYRING", "")
	if got := DecryptOrRaw("v2:k2:"+string(tok), "wrong-secret", "", "prod"); got != "" {
		t.Fatalf("missing keyring entry must return empty string, got %q", got)
	}
}
