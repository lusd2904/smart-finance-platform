package crypto

import (
	sharedcrypto "github.com/lusd2904/smart-finance-platform/services/sfpshared/crypto"
)

func FernetKeyFromSecret(source string) []byte {
	return sharedcrypto.FernetKeyFromSecret(source)
}

func DecryptFernet(token, source string) (string, error) {
	return sharedcrypto.DecryptFernet(token, source)
}

func EncryptFernet(plain, source string) (string, error) {
	return sharedcrypto.EncryptFernet(plain, source)
}

func DecryptCredential(token, credentialKey, jwtSecret string) string {
	return sharedcrypto.DecryptCredential(token, credentialKey, jwtSecret)
}

// EncryptCredential encrypts a credential strictly via sfpshared/crypto and
// refuses to fall back to plaintext when encryption keys are missing or invalid.
func EncryptCredential(plain, credentialKey, jwtSecret string) (string, error) {
	return sharedcrypto.EncryptCredentialStrict(plain, credentialKey, jwtSecret)
}

// EncryptCredentialForEnv enforces CREDENTIAL_ENCRYPTION_KEY in non-dev environments (S7b).
func EncryptCredentialForEnv(plain, credentialKey, jwtSecret, appEnv string) (string, error) {
	return sharedcrypto.EncryptCredentialStrictForEnv(plain, credentialKey, jwtSecret, appEnv)
}

func ConstantTimeEqual(a, b string) bool {
	return sharedcrypto.ConstantTimeEqual(a, b)
}
