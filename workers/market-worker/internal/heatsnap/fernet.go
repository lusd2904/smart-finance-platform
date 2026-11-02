package heatsnap

// Decrypt-only copy of notify-worker/internal/crypto (ai_models.api_key is
// Fernet-encrypted with CREDENTIAL_ENCRYPTION_KEY, falling back to JWT_SECRET_KEY).

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
)

func decryptCredential(token string) string {
	if token == "" {
		return token
	}
	source := strings.TrimSpace(os.Getenv("CREDENTIAL_ENCRYPTION_KEY"))
	if source == "" {
		source = os.Getenv("JWT_SECRET_KEY")
	}
	if source == "" {
		return token
	}
	plain, err := decryptFernet(token, source)
	if err != nil {
		return token
	}
	return plain
}

func decryptFernet(token, source string) (string, error) {
	sum := sha256.Sum256([]byte(source))
	key := sum[:]
	raw, err := base64.URLEncoding.DecodeString(padB64(token))
	if err != nil {
		raw, err = base64.RawURLEncoding.DecodeString(token)
		if err != nil {
			return "", err
		}
	}
	if len(raw) < 1+8+16+32 || raw[0] != 0x80 {
		return "", fmt.Errorf("bad token")
	}
	mac := raw[len(raw)-32:]
	body := raw[:len(raw)-32]
	h := hmac.New(sha256.New, key[:16])
	h.Write(body)
	if !hmac.Equal(h.Sum(nil), mac) {
		return "", fmt.Errorf("hmac mismatch")
	}
	iv, ct := body[9:25], body[25:]
	block, err := aes.NewCipher(key[16:])
	if err != nil {
		return "", err
	}
	if len(ct)%aes.BlockSize != 0 {
		return "", fmt.Errorf("not aligned")
	}
	pt := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(pt, ct)
	n := int(pt[len(pt)-1])
	if n == 0 || n > len(pt) {
		return "", fmt.Errorf("bad padding")
	}
	return string(pt[:len(pt)-n]), nil
}

func padB64(s string) string {
	if m := len(s) % 4; m != 0 {
		return s + strings.Repeat("=", 4-m)
	}
	return s
}
