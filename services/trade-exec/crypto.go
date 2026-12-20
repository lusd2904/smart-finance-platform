package tradeexec

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"os"
	"strings"
	"sync/atomic"

	"github.com/fernet/fernet-go"
)

// 解密异常计数（S7a）：可经日志 / 后续指标暴露，用于发现密钥错配与遗留明文。
var (
	credDecryptFailures  atomic.Int64
	credLegacyPlaintexts atomic.Int64
)

// CredentialDecryptStats 返回 (密文解密失败次数, 遗留明文凭据使用次数)。
func CredentialDecryptStats() (decryptFailures, legacyPlaintext int64) {
	return credDecryptFailures.Load(), credLegacyPlaintexts.Load()
}

// looksLikeFernetToken: Fernet 令牌以版本字节 0x80 开头，base64url 编码后固定以 "gAAAAA" 起始，
// 或携带平台版本前缀 "v1:" / "v2:<kid>:"。
func looksLikeFernetToken(v string) bool {
	s := strings.TrimSpace(v)
	return strings.HasPrefix(s, "gAAAAA") || strings.HasPrefix(s, "v1:") || strings.HasPrefix(s, "v2:")
}

// rejectLegacyPlaintext allows operators to fail closed on non-Fernet plaintext
// credentials once legacy database migration is verified complete.
func rejectLegacyPlaintext() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("CREDENTIAL_REJECT_LEGACY_PLAINTEXT")))
	return v == "1" || v == "true"
}

// DecryptOrRaw matches Python decrypt_or_raw: Fernet(SHA256(key)) then plaintext fallback.
// FIX 2026-11-22 (S7a): 形如 Fernet 密文却解密失败（密钥错配 / 轮换）时返回空串并告警，
// 绝不再把密文当作 access_token / app_secret 发给券商；非密文的历史明文仍兼容放行，但会计数告警，
// 需通过 scripts/fix-20261122-encrypt-legacy-credentials.md 中的迁移步骤统一加密。
// 设置 CREDENTIAL_REJECT_LEGACY_PLAINTEXT=1/true 后对遗留明文也一律拒绝并返回空串（fail-closed）。
func DecryptOrRaw(value, credentialKey, jwtSecret, appEnv string) string {
	if value == "" {
		return ""
	}
	plain, err := DecryptCredential(value, credentialKey, jwtSecret, appEnv)
	if err == nil {
		return plain
	}
	if looksLikeFernetToken(value) {
		if n := credDecryptFailures.Add(1); n <= 20 || n%100 == 0 {
			log.Printf("tradeexec: credential decrypt failed (count=%d): %v", n, err)
		}
		return ""
	}
	if rejectLegacyPlaintext() {
		if n := credLegacyPlaintexts.Add(1); n <= 20 || n%100 == 0 {
			log.Printf("tradeexec: legacy plaintext credential rejected by CREDENTIAL_REJECT_LEGACY_PLAINTEXT (count=%d)", n)
		}
		return ""
	}
	if n := credLegacyPlaintexts.Add(1); n <= 5 || n%100 == 0 {
		log.Printf("tradeexec: legacy plaintext credential in use (count=%d), please run the encryption migration", n)
	}
	return value
}

func DecryptCredential(token, credentialKey, jwtSecret, appEnv string) (string, error) {
	if token == "" {
		return "", nil
	}
	// 支持 KeyRing 格式 "v2:<kid>:<fernet_token>" 与 "v1:<fernet_token>" 轮换解密。
	rawTok := strings.TrimSpace(token)
	preferredKID := ""
	if strings.HasPrefix(rawTok, "v2:") {
		parts := strings.SplitN(strings.TrimPrefix(rawTok, "v2:"), ":", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return "", errors.New("malformed v2 credential token")
		}
		preferredKID, rawTok = parts[0], parts[1]
	} else {
		rawTok = strings.TrimPrefix(rawTok, "v1:")
	}

	candidates := collectKeyringCandidates(preferredKID, credentialKey, jwtSecret, appEnv)
	if len(candidates) == 0 {
		if strings.TrimSpace(credentialKey) == "" && !allowJWTDerivedCredentialKey(appEnv) {
			return "", errors.New("CREDENTIAL_ENCRYPTION_KEY required (APP_ENV=" + strings.TrimSpace(appEnv) + ")")
		}
		return "", errors.New("no credential encryption key")
	}
	for _, secret := range candidates {
		sum := sha256.Sum256([]byte(secret))
		key := base64.URLEncoding.EncodeToString(sum[:])
		k := fernet.MustDecodeKeys(key)
		if msg := fernet.VerifyAndDecrypt([]byte(rawTok), 0, k); msg != nil {
			return string(msg), nil
		}
	}
	return "", errors.New("fernet decrypt failed")
}

func collectKeyringCandidates(preferredKID, credentialKey, jwtSecret, appEnv string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	spec := strings.TrimSpace(os.Getenv("CREDENTIAL_ENCRYPTION_KEYRING"))
	if spec != "" {
		ring := map[string]string{}
		if strings.HasPrefix(spec, "{") {
			var parsed map[string]string
			if err := json.Unmarshal([]byte(spec), &parsed); err == nil {
				for k, v := range parsed {
					k = strings.TrimSpace(k)
					v = strings.TrimSpace(v)
					if k != "" && v != "" {
						ring[k] = v
					}
				}
			}
		} else {
			for _, part := range strings.Split(spec, ",") {
				kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
				if len(kv) == 2 && strings.TrimSpace(kv[0]) != "" && strings.TrimSpace(kv[1]) != "" {
					ring[strings.TrimSpace(kv[0])] = strings.TrimSpace(kv[1])
				}
			}
		}
		if preferredKID != "" && ring[preferredKID] != "" {
			add(ring[preferredKID])
		}
		for _, v := range ring {
			add(v)
		}
	}
	add(credentialKey)
	if len(out) == 0 && allowJWTDerivedCredentialKey(appEnv) {
		add(jwtSecret)
	}
	return out
}

func allowJWTDerivedCredentialKey(appEnv string) bool {
	switch strings.ToLower(strings.TrimSpace(appEnv)) {
	case "dev", "development", "local", "test", "ci":
		return true
	default:
		return false
	}
}

func EncryptionKeysFromEnv() (credentialKey, jwtSecret, appEnv string) {
	return strings.TrimSpace(os.Getenv("CREDENTIAL_ENCRYPTION_KEY")),
		strings.TrimSpace(firstEnv("JWT_SECRET_KEY", "JWT_SECRET")),
		strings.TrimSpace(firstEnv("APP_ENV", "APP_ENV"))
}

func firstEnv(keys ...string) string {
	for _, key := range keys {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	return ""
}
