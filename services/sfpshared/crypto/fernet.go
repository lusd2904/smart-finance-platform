// Package crypto provides shared Fernet credential encryption/decryption and
// constant-time secret comparison across Go services.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

const (
	versionPrefixV1 = "v1:"
	versionPrefixV2 = "v2:"
)

// ErrMissingEncryptionKey is returned when strict credential encryption is
// invoked without any configured encryption key.
var ErrMissingEncryptionKey = errors.New("credential encryption key is empty")

// ErrDecryptFailed is returned when strict decryption cannot verify ciphertext against any key.
var ErrDecryptFailed = errors.New("credential decryption failed")

// KeyRing manages versioned Fernet encryption keys ("v2:<kid>:<token>")
// while transparently decrypting legacy "v1:" and raw tokens during key rotation.
type KeyRing struct {
	ActiveKID string
	Keys      map[string]string
	Fallbacks []string
}

// ParseKeyRing builds a KeyRing from activeKID, a JSON object or comma-separated "kid=secret" list,
// and optional fallback secrets (e.g., CREDENTIAL_ENCRYPTION_KEY, JWT_SECRET_KEY).
func ParseKeyRing(activeKID, spec string, fallbacks ...string) *KeyRing {
	kr := &KeyRing{
		ActiveKID: strings.TrimSpace(activeKID),
		Keys:      map[string]string{},
	}
	trimmed := strings.TrimSpace(spec)
	if trimmed != "" {
		if strings.HasPrefix(trimmed, "{") {
			var parsed map[string]string
			if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
				for k, v := range parsed {
					k = strings.TrimSpace(k)
					v = strings.TrimSpace(v)
					if k != "" && !strings.Contains(k, ":") && v != "" {
						kr.Keys[k] = v
					}
				}
			}
		} else {
			for _, part := range strings.Split(trimmed, ",") {
				kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
				if len(kv) != 2 {
					continue
				}
				k := strings.TrimSpace(kv[0])
				v := strings.TrimSpace(kv[1])
				if k != "" && !strings.Contains(k, ":") && v != "" {
					kr.Keys[k] = v
				}
			}
		}
	}
	for _, fb := range fallbacks {
		fb = strings.TrimSpace(fb)
		if fb != "" {
			kr.Fallbacks = append(kr.Fallbacks, fb)
		}
	}
	if kr.ActiveKID != "" && kr.Keys[kr.ActiveKID] == "" {
		kr.ActiveKID = ""
	}
	return kr
}

// NewKeyRingFromEnv reads CREDENTIAL_ENCRYPTION_ACTIVE_KID, CREDENTIAL_ENCRYPTION_KEYRING,
// and optional fallback keys.
func NewKeyRingFromEnv(fallbacks ...string) *KeyRing {
	return ParseKeyRing(
		os.Getenv("CREDENTIAL_ENCRYPTION_ACTIVE_KID"),
		os.Getenv("CREDENTIAL_ENCRYPTION_KEYRING"),
		fallbacks...,
	)
}

func (kr *KeyRing) Encrypt(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	if kr != nil && kr.ActiveKID != "" {
		if secret := kr.Keys[kr.ActiveKID]; secret != "" {
			tok, err := EncryptFernet(plain, secret)
			if err != nil {
				return "", err
			}
			return versionPrefixV2 + kr.ActiveKID + ":" + tok, nil
		}
	}
	var credKey, jwtKey string
	if kr != nil {
		if len(kr.Fallbacks) > 0 {
			credKey = kr.Fallbacks[0]
		}
		if len(kr.Fallbacks) > 1 {
			jwtKey = kr.Fallbacks[1]
		}
	}
	return EncryptCredentialStrict(plain, credKey, jwtKey)
}

func (kr *KeyRing) DecryptStrict(token string) (string, error) {
	if token == "" {
		return "", nil
	}
	trySecret := func(tok, secret string) (string, bool) {
		if strings.TrimSpace(secret) == "" {
			return "", false
		}
		if p, err := DecryptFernet(tok, secret); err == nil {
			return p, true
		}
		return "", false
	}

	if strings.HasPrefix(token, versionPrefixV2) {
		rest := strings.TrimPrefix(token, versionPrefixV2)
		parts := strings.SplitN(rest, ":", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return "", ErrDecryptFailed
		}
		kid, fernetTok := parts[0], parts[1]
		if kr != nil {
			if secret := kr.Keys[kid]; secret != "" {
				if p, ok := trySecret(fernetTok, secret); ok {
					return p, nil
				}
			}
			for _, secret := range kr.Keys {
				if p, ok := trySecret(fernetTok, secret); ok {
					return p, nil
				}
			}
			for _, fb := range kr.Fallbacks {
				if p, ok := trySecret(fernetTok, fb); ok {
					return p, nil
				}
			}
		}
		return "", ErrDecryptFailed
	}

	if kr != nil {
		if kr.ActiveKID != "" {
			if p, ok := trySecret(token, kr.Keys[kr.ActiveKID]); ok {
				return p, nil
			}
		}
		for _, secret := range kr.Keys {
			if p, ok := trySecret(token, secret); ok {
				return p, nil
			}
		}
		for _, fb := range kr.Fallbacks {
			if p, ok := trySecret(token, fb); ok {
				return p, nil
			}
		}
	}
	if strings.HasPrefix(token, versionPrefixV1) {
		return "", ErrDecryptFailed
	}
	return "", ErrDecryptFailed
}

// RejectLegacyPlaintext reports whether CREDENTIAL_REJECT_LEGACY_PLAINTEXT is
// enabled ("1", "true", "yes", "on", case-insensitive), instructing credential
// decoders (DecryptOrRaw / DecryptCredential) to fail closed on legacy plaintext.
func RejectLegacyPlaintext() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CREDENTIAL_REJECT_LEGACY_PLAINTEXT"))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func looksLikeEncryptedToken(token string) bool {
	trimmed := strings.TrimSpace(token)
	return strings.HasPrefix(trimmed, versionPrefixV1) ||
		strings.HasPrefix(trimmed, versionPrefixV2) ||
		strings.HasPrefix(trimmed, "gAAAAA")
}

// DecryptOrRaw decrypts v2:/v1:/raw Fernet tokens with the keyring and returns ""
// if any encrypted payload (including unprefixed Fernet tokens starting with "gAAAAA")
// fails decryption. When CREDENTIAL_REJECT_LEGACY_PLAINTEXT is enabled ("1"/"true"),
// unencrypted legacy plaintext values are also rejected (fail-closed, returns "");
// otherwise legacy plaintext passes through for staged migration compatibility.
func (kr *KeyRing) DecryptOrRaw(token string) string {
	if token == "" {
		return ""
	}
	if plain, err := kr.DecryptStrict(token); err == nil {
		return plain
	}
	if looksLikeEncryptedToken(token) {
		return ""
	}
	if RejectLegacyPlaintext() {
		return ""
	}
	return token
}

func FernetKeyFromSecret(source string) []byte {
	sum := sha256.Sum256([]byte(source))
	return sum[:]
}

// ConstantTimeEqual compares two secret strings without timing leaks.
func ConstantTimeEqual(a, b string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func EncryptFernet(plain, source string) (string, error) {
	if strings.TrimSpace(source) == "" {
		return "", ErrMissingEncryptionKey
	}
	key := FernetKeyFromSecret(source)
	signing := key[:16]
	encKey := key[16:]
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		return "", err
	}
	block, err := aes.NewCipher(encKey)
	if err != nil {
		return "", err
	}
	pt := pkcs7Pad([]byte(plain), aes.BlockSize)
	ct := make([]byte, len(pt))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, pt)
	buf := make([]byte, 1+8+aes.BlockSize+len(ct))
	buf[0] = 0x80
	binary.BigEndian.PutUint64(buf[1:9], uint64(time.Now().Unix()))
	copy(buf[9:9+aes.BlockSize], iv)
	copy(buf[9+aes.BlockSize:], ct)
	h := hmac.New(sha256.New, signing)
	h.Write(buf)
	out := append(buf, h.Sum(nil)...)
	return base64.URLEncoding.EncodeToString(out), nil
}

func DecryptFernet(token, source string) (string, error) {
	if token == "" {
		return "", nil
	}
	if strings.TrimSpace(source) == "" {
		return "", ErrMissingEncryptionKey
	}
	token = strings.TrimPrefix(token, versionPrefixV1)
	key := FernetKeyFromSecret(source)
	raw, err := base64.URLEncoding.DecodeString(padB64(token))
	if err != nil {
		raw, err = base64.RawURLEncoding.DecodeString(token)
		if err != nil {
			return "", err
		}
	}
	if len(raw) < 1+8+16+32 {
		return "", fmt.Errorf("token too short")
	}
	if raw[0] != 0x80 {
		return "", fmt.Errorf("unsupported fernet version")
	}
	signing := key[:16]
	encKey := key[16:]
	mac := raw[len(raw)-32:]
	body := raw[:len(raw)-32]
	h := hmac.New(sha256.New, signing)
	h.Write(body)
	if !hmac.Equal(h.Sum(nil), mac) {
		return "", fmt.Errorf("fernet hmac mismatch")
	}
	iv := body[9:25]
	ct := body[25:]
	block, err := aes.NewCipher(encKey)
	if err != nil {
		return "", err
	}
	if len(ct) == 0 || len(ct)%aes.BlockSize != 0 {
		return "", fmt.Errorf("ciphertext not block-aligned")
	}
	pt := make([]byte, len(ct))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(pt, ct)
	pt, err = pkcs7Unpad(pt)
	if err != nil {
		return "", err
	}
	return string(pt), nil
}

// AllowJWTDerivedFallback reports whether JWT_SECRET_KEY may be used as a fallback
// when CREDENTIAL_ENCRYPTION_KEY and CREDENTIAL_ENCRYPTION_KEYRING are both unset.
func AllowJWTDerivedFallback(appEnv string) bool {
	switch strings.ToLower(strings.TrimSpace(appEnv)) {
	case "dev", "development", "local", "test", "ci":
		return true
	default:
		return false
	}
}

// EncryptCredentialStrict encrypts a credential and refuses to silently fall
// back to plaintext on error or missing keys. Prefer dedicated credentialKey;
// jwtSecret is only used as legacy fallback when non-empty.
func EncryptCredentialStrict(plain, credentialKey, jwtSecret string) (string, error) {
	if plain == "" {
		return "", nil
	}
	if kr := NewKeyRingFromEnv(); kr.ActiveKID != "" && kr.Keys[kr.ActiveKID] != "" {
		return kr.Encrypt(plain)
	}
	source := strings.TrimSpace(credentialKey)
	if source == "" {
		source = strings.TrimSpace(jwtSecret)
	}
	if source == "" {
		return "", ErrMissingEncryptionKey
	}
	tok, err := EncryptFernet(plain, source)
	if err != nil {
		return "", err
	}
	return versionPrefixV1 + tok, nil
}

// EncryptCredentialStrictForEnv enforces CREDENTIAL_ENCRYPTION_KEY (or active KeyRing)
// when running in production (non-dev/local/test/ci environments) before delegating
// to EncryptCredentialStrict.
func EncryptCredentialStrictForEnv(plain, credentialKey, jwtSecret, appEnv string) (string, error) {
	if plain == "" {
		return "", nil
	}
	kr := NewKeyRingFromEnv()
	hasRing := kr.ActiveKID != "" && kr.Keys[kr.ActiveKID] != ""
	if !hasRing && strings.TrimSpace(credentialKey) == "" && !AllowJWTDerivedFallback(appEnv) {
		return "", errors.New("CREDENTIAL_ENCRYPTION_KEY required in prod")
	}
	return EncryptCredentialStrict(plain, credentialKey, jwtSecret)
}

// DecryptCredential decrypts a stored credential via KeyRing (v2:<kid>: and
// CREDENTIAL_ENCRYPTION_KEYRING), credentialKey, and jwtSecret fallbacks.
func DecryptCredential(token, credentialKey, jwtSecret string) string {
	if token == "" {
		return token
	}
	return NewKeyRingFromEnv(credentialKey, jwtSecret).DecryptOrRaw(token)
}

func padB64(s string) string {
	if m := len(s) % 4; m != 0 {
		s += strings.Repeat("=", 4-m)
	}
	return s
}

func pkcs7Pad(src []byte, blockSize int) []byte {
	n := blockSize - len(src)%blockSize
	out := make([]byte, len(src)+n)
	copy(out, src)
	for i := len(src); i < len(out); i++ {
		out[i] = byte(n)
	}
	return out
}

func pkcs7Unpad(src []byte) ([]byte, error) {
	if len(src) == 0 {
		return nil, fmt.Errorf("empty plaintext")
	}
	n := int(src[len(src)-1])
	if n <= 0 || n > aes.BlockSize || n > len(src) {
		return nil, fmt.Errorf("invalid pkcs7 padding")
	}
	for i := len(src) - n; i < len(src); i++ {
		if int(src[i]) != n {
			return nil, fmt.Errorf("corrupt pkcs7 padding")
		}
	}
	return src[:len(src)-n], nil
}
