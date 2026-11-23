package heatsnap

// Decrypt credentials via shared KeyRing (supports v2:<kid>:, v1:, raw Fernet,
// CREDENTIAL_ENCRYPTION_KEYRING, CREDENTIAL_ENCRYPTION_KEY, and JWT_SECRET_KEY fallback).

import (
	"os"
	"strings"

	sharedcrypto "github.com/lusd2904/smart-finance-platform/services/sfpshared/crypto"
)

func decryptCredential(token string) string {
	if token == "" {
		return token
	}
	credKey := strings.TrimSpace(os.Getenv("CREDENTIAL_ENCRYPTION_KEY"))
	jwtSecret := strings.TrimSpace(os.Getenv("JWT_SECRET_KEY"))
	return sharedcrypto.NewKeyRingFromEnv(credKey, jwtSecret).DecryptOrRaw(token)
}
