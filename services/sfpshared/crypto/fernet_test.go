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
