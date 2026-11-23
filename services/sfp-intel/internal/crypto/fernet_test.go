package crypto

import (
	"strings"
	"testing"
)

func TestEncryptDecryptRoundTrip(t *testing.T) {
	secret := "test-credential-key"
	plain := "sk-test-api-key"
	enc, err := EncryptCredential(plain, secret, "")
	if err != nil {
		t.Fatalf("EncryptCredential failed: %v", err)
	}
	if !strings.HasPrefix(enc, "v1:") || enc == plain {
		t.Fatalf("expected v1 encrypted credential, got %q", enc)
	}
	dec := DecryptCredential(enc, secret, "")
	if dec != plain {
		t.Fatalf("round trip failed: %q -> %q", plain, dec)
	}
}

func TestEncryptCredentialStrictRejectsEmptyKeys(t *testing.T) {
	if enc, err := EncryptCredential("sk-secret", "", ""); err == nil || enc != "" {
		t.Fatalf("expected strict mode error without plaintext fallback, got enc=%q err=%v", enc, err)
	}
}

func TestDecryptCredentialRotationFallback(t *testing.T) {
	legacy, err := EncryptFernet("sk-legacy", "old-jwt-secret")
	if err != nil {
		t.Fatal(err)
	}
	if got := DecryptCredential(legacy, "new-cred-key", "old-jwt-secret"); got != "sk-legacy" {
		t.Fatalf("expected key rotation fallback to succeed, got %q", got)
	}
	if _, err := EncryptCredentialForEnv("sk-prod", "", "jwt-only", "prod"); err == nil {
		t.Fatal("prod must reject JWT fallback when CREDENTIAL_ENCRYPTION_KEY is empty")
	}
}
