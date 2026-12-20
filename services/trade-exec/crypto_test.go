package tradeexec

import (
	"crypto/sha256"
	"encoding/base64"
	"testing"

	"github.com/fernet/fernet-go"
)

func TestDecryptOrRawRoundTrip(t *testing.T) {
	source := "ci_test_secret_key_0123456789abcdef"
	sum := sha256.Sum256([]byte(source))
	key := base64.URLEncoding.EncodeToString(sum[:])
	k := fernet.MustDecodeKeys(key)
	tok, err := fernet.EncryptAndSign([]byte("paper-token-xyz"), k[0])
	if err != nil {
		t.Fatal(err)
	}
	got := DecryptOrRaw(string(tok), source, "unused", "dev")
	if got != "paper-token-xyz" {
		t.Fatalf("got %q", got)
	}
	if DecryptOrRaw("plain-legacy", "wrong-key", "", "dev") != "plain-legacy" {
		t.Fatal("legacy plaintext should pass through")
	}
}

func TestProdRequiresDedicatedKey(t *testing.T) {
	for _, env := range []string{"prod", "production", "staging", ""} {
		_, err := DecryptCredential("gAAAAA", "", "jwt-only", env)
		if err == nil {
			t.Fatalf("env=%q must require CREDENTIAL_ENCRYPTION_KEY and reject JWT fallback", env)
		}
	}
}

func TestDecryptOrRawRejectLegacyPlaintextFlag(t *testing.T) {
	t.Setenv("CREDENTIAL_REJECT_LEGACY_PLAINTEXT", "0")
	if got := DecryptOrRaw("plain-legacy", "wrong-key", "", "prod"); got != "plain-legacy" {
		t.Fatalf("expected compatibility pass-through when flag is off, got %q", got)
	}
	for _, flag := range []string{"1", "true", "TRUE"} {
		t.Setenv("CREDENTIAL_REJECT_LEGACY_PLAINTEXT", flag)
		if got := DecryptOrRaw("plain-legacy", "wrong-key", "", "prod"); got != "" {
			t.Fatalf("flag=%q must reject legacy plaintext, got %q", flag, got)
		}
	}
}
