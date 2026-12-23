package crypto

import (
	"strings"
	"testing"
)

func TestKeyRingJSONAndUnprefixedFernetProtection(t *testing.T) {
	kr := ParseKeyRing("k2", `{"k1":"old-secret","k2":"new-secret","bad:kid":"ignored"}`)
	if kr.ActiveKID != "k2" || len(kr.Keys) != 2 {
		t.Fatalf("unexpected keyring parsed: %+v", kr)
	}
	if _, exists := kr.Keys["bad:kid"]; exists {
		t.Fatal("kid containing colon must be rejected")
	}

	enc, err := kr.Encrypt("secret-token")
	if err != nil || !strings.HasPrefix(enc, "v2:k2:") {
		t.Fatalf("Encrypt got %q err=%v", enc, err)
	}
	if plain, err := kr.DecryptStrict(enc); err != nil || plain != "secret-token" {
		t.Fatalf("DecryptStrict got %q err=%v", plain, err)
	}

	// Legacy unprefixed Fernet token ("gAAAAA...") must NOT leak raw ciphertext on key mismatch.
	legacy, err := EncryptFernet("api-secret", "original-key")
	if err != nil || !strings.HasPrefix(legacy, "gAAAAA") {
		t.Fatalf("expected gAAAAA prefix, got %q err=%v", legacy, err)
	}
	wrong := ParseKeyRing("k1", "k1=wrong-key")
	if got := wrong.DecryptOrRaw(legacy); got != "" {
		t.Fatalf("failed decrypt of unprefixed Fernet token leaked ciphertext: %q", got)
	}
	if got := wrong.DecryptOrRaw("legacy-plaintext"); got != "legacy-plaintext" {
		t.Fatalf("legacy plaintext should pass through, got %q", got)
	}
}

func TestRejectLegacyPlaintextEnvConsistency(t *testing.T) {
	credKey := "test-cred-key-32bytes-secret-01"
	kr := ParseKeyRing("k1", "k1="+credKey)

	encV1, err := EncryptCredentialStrict("my-secret-v1", credKey, "")
	if err != nil {
		t.Fatalf("EncryptCredentialStrict failed: %v", err)
	}
	encV2, err := kr.Encrypt("my-secret-v2")
	if err != nil {
		t.Fatalf("KeyRing.Encrypt failed: %v", err)
	}
	rawFernet, err := EncryptFernet("my-secret-raw", credKey)
	if err != nil {
		t.Fatalf("EncryptFernet failed: %v", err)
	}

	// Default / "0" / "false": legacy plaintext passes through for migration compatibility,
	// while corrupt/mismatched ciphertexts (including whitespace-prefixed v1:/v2:) still fail closed.
	for _, flag := range []string{"", "0", "false", "FALSE"} {
		t.Setenv("CREDENTIAL_REJECT_LEGACY_PLAINTEXT", flag)
		if RejectLegacyPlaintext() {
			t.Fatalf("flag=%q should have RejectLegacyPlaintext()=false", flag)
		}
		if got := kr.DecryptOrRaw("legacy-plain"); got != "legacy-plain" {
			t.Fatalf("flag=%q KeyRing.DecryptOrRaw plaintext got %q", flag, got)
		}
		if got := DecryptCredential("legacy-plain", credKey, ""); got != "legacy-plain" {
			t.Fatalf("flag=%q DecryptCredential plaintext got %q", flag, got)
		}
		if got := kr.DecryptOrRaw(" v1:corrupt-ciphertext"); got != "" {
			t.Fatalf("corrupt whitespace-prefixed v1 token must fail closed, got %q", got)
		}
		if got := kr.DecryptOrRaw(" v2:k1:corrupt-ciphertext"); got != "" {
			t.Fatalf("corrupt whitespace-prefixed v2 token must fail closed, got %q", got)
		}
	}

	// Strict mode ("1" / "true" / "TRUE" / " true "): reject legacy plaintext in BOTH
	// KeyRing.DecryptOrRaw and DecryptCredential, while valid ciphertexts still decrypt.
	for _, flag := range []string{"1", "true", "TRUE", " true ", "yes", "on"} {
		t.Setenv("CREDENTIAL_REJECT_LEGACY_PLAINTEXT", flag)
		if !RejectLegacyPlaintext() {
			t.Fatalf("flag=%q should have RejectLegacyPlaintext()=true", flag)
		}
		if got := kr.DecryptOrRaw("legacy-plain"); got != "" {
			t.Fatalf("flag=%q KeyRing.DecryptOrRaw must reject plaintext, got %q", flag, got)
		}
		if got := DecryptCredential("legacy-plain", credKey, ""); got != "" {
			t.Fatalf("flag=%q DecryptCredential must reject plaintext, got %q", flag, got)
		}
		if got := DecryptCredential("", credKey, ""); got != "" {
			t.Fatalf("flag=%q empty token must return empty, got %q", flag, got)
		}
		if got := DecryptCredential(encV1, credKey, ""); got != "my-secret-v1" {
			t.Fatalf("flag=%q valid v1 must still decrypt, got %q", flag, got)
		}
		if got := kr.DecryptOrRaw(encV2); got != "my-secret-v2" {
			t.Fatalf("flag=%q valid v2 must still decrypt, got %q", flag, got)
		}
		if got := DecryptCredential(rawFernet, credKey, ""); got != "my-secret-raw" {
			t.Fatalf("flag=%q valid raw fernet must still decrypt, got %q", flag, got)
		}
	}

	// DecryptStrict always rejects plaintext even when env is unset.
	t.Setenv("CREDENTIAL_REJECT_LEGACY_PLAINTEXT", "")
	if _, err := kr.DecryptStrict("legacy-plain"); err == nil {
		t.Fatal("DecryptStrict must always reject plaintext")
	}
}
