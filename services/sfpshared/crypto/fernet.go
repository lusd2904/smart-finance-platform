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
	"errors"
	"fmt"
	"strings"
	"time"
)

const versionPrefixV1 = "v1:"

// ErrMissingEncryptionKey is returned when strict credential encryption is
// invoked without any configured encryption key.
var ErrMissingEncryptionKey = errors.New("credential encryption key is empty")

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

// EncryptCredentialStrict encrypts a credential and refuses to silently fall
// back to plaintext on error or missing keys. Prefer dedicated credentialKey;
// jwtSecret is only used as legacy fallback when non-empty.
func EncryptCredentialStrict(plain, credentialKey, jwtSecret string) (string, error) {
	if plain == "" {
		return "", nil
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

// DecryptCredential decrypts a stored credential. It tries credentialKey first,
// then jwtSecret (for seamless key rotation away from JWT secret), and finally
// returns the original value only for legacy unencrypted rows.
func DecryptCredential(token, credentialKey, jwtSecret string) string {
	if token == "" {
		return token
	}
	if ck := strings.TrimSpace(credentialKey); ck != "" {
		if plain, err := DecryptFernet(token, ck); err == nil {
			return plain
		}
	}
	if js := strings.TrimSpace(jwtSecret); js != "" && js != strings.TrimSpace(credentialKey) {
		if plain, err := DecryptFernet(token, js); err == nil {
			return plain
		}
	}
	return token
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
