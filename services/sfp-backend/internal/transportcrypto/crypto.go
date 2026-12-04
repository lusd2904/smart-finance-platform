package transportcrypto

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

const (
	EnvelopeVersion           = "1"
	ResponseEnvelopeAlgorithm = "AES_256_GCM"
	ReplayWindowSeconds       = 300
	ReplayNonceKeyPrefix      = "trans:nonce:"
)

// NonceStore records seen envelope nonces to prevent replay within the validity window.
type NonceStore interface {
	AcquireNonce(ctx context.Context, key string, ttl time.Duration) (bool, error)
}

type redisNonceStore struct {
	rdb *redis.Client
}

func (r redisNonceStore) AcquireNonce(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	return r.rdb.SetNX(ctx, key, "1", ttl).Result()
}

type KeyPair struct {
	KID        string
	PrivatePEM string
	PublicPEM  string
	PrivateKey *rsa.PrivateKey
}

type Provider struct {
	current    string
	pairs      map[string]KeyPair
	enabled    bool
	mode       string
	algo       string
	nonceStore NonceStore
	nowFn      func() time.Time
}

func NewProvider(enabled bool, mode, algo, kid, privatePEM, publicPEM, legacyJSON string) (*Provider, error) {
	p := &Provider{
		current: kid,
		enabled: enabled,
		mode:    mode,
		algo:    algo,
		pairs:   map[string]KeyPair{},
		nowFn:   time.Now,
	}
	if !enabled || mode == "off" {
		return p, nil
	}
	priv := normalizePEM(privatePEM)
	pub := normalizePEM(publicPEM)
	if priv == "" || pub == "" {
		return nil, fmt.Errorf("transport crypto keys are required when enabled")
	}
	rsaKey, err := parseRSAPrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("invalid transport crypto private key: %w", err)
	}
	p.pairs[kid] = KeyPair{KID: kid, PrivatePEM: priv, PublicPEM: pub, PrivateKey: rsaKey}
	if legacyJSON != "" && legacyJSON != "[]" {
		var items []map[string]string
		if err := json.Unmarshal([]byte(legacyJSON), &items); err != nil {
			return nil, fmt.Errorf("invalid TRANSPORT_CRYPTO_LEGACY_KEY_PAIRS: %w", err)
		}
		for _, item := range items {
			lkid := strings.TrimSpace(item["kid"])
			lpriv := normalizePEM(item["privateKey"])
			if lkid == "" || lpriv == "" {
				return nil, fmt.Errorf("legacy key pair must include kid and privateKey")
			}
			lKey, err := parseRSAPrivateKey(lpriv)
			if err != nil {
				return nil, fmt.Errorf("invalid legacy private key %s: %w", lkid, err)
			}
			lpub := normalizePEM(item["publicKey"])
			if lpub == "" {
				pubBytes, err := x509.MarshalPKIXPublicKey(&lKey.PublicKey)
				if err != nil {
					return nil, err
				}
				lpub = string(pem.EncodeToMemory(&pem.Block{
					Type:  "PUBLIC KEY",
					Bytes: pubBytes,
				}))
			}
			p.pairs[lkid] = KeyPair{KID: lkid, PrivatePEM: lpriv, PublicPEM: lpub, PrivateKey: lKey}
		}
	}
	return p, nil
}

// WithRedis attaches a Redis client for SETNX trans:nonce:{nonce} anti-replay checks.
func (p *Provider) WithRedis(rdb *redis.Client) *Provider {
	if p != nil && rdb != nil {
		p.nonceStore = redisNonceStore{rdb: rdb}
	}
	return p
}

// WithNonceStore attaches a custom NonceStore (for testing or alternative backends).
func (p *Provider) WithNonceStore(ns NonceStore) *Provider {
	if p != nil {
		p.nonceStore = ns
	}
	return p
}

func (p *Provider) now() time.Time {
	if p != nil && p.nowFn != nil {
		return p.nowFn()
	}
	return time.Now()
}

func (p *Provider) Enabled() bool { return p.enabled && p.mode != "off" }

func (p *Provider) Mode() string { return p.mode }

func normalizePEM(v string) string {
	return strings.TrimSpace(strings.ReplaceAll(v, "\\n", "\n"))
}

func urlsafeB64Encode(data []byte) string {
	return strings.TrimRight(base64.URLEncoding.EncodeToString(data), "=")
}

func urlsafeB64Decode(data string) ([]byte, error) {
	pad := (4 - len(data)%4) % 4
	return base64.URLEncoding.DecodeString(data + strings.Repeat("=", pad))
}

func buildAADBytes(aad map[string]string) []byte {
	raw, _ := json.Marshal(aad)
	return raw
}

type DecryptedEnvelope struct {
	KID       string
	AESKey    []byte
	AAD       map[string]string
	Plaintext []byte
}

func (p *Provider) DecryptEnvelope(envelope map[string]interface{}, method, path string) (*DecryptedEnvelope, error) {
	return p.DecryptEnvelopeContext(context.Background(), envelope, method, path)
}

// DecryptEnvelopeContext validates version, timestamp window (<=300s), nonce anti-replay,
// and AAD, then unwraps the RSA-OAEP AES key and AES-GCM payload.
func (p *Provider) DecryptEnvelopeContext(ctx context.Context, envelope map[string]interface{}, method, path string) (*DecryptedEnvelope, error) {
	if p.algo != "" && envelope["alg"] != nil && fmt.Sprint(envelope["alg"]) != p.algo {
		return nil, fmt.Errorf("unsupported algorithm")
	}
	if fmt.Sprint(envelope["v"]) != EnvelopeVersion {
		return nil, fmt.Errorf("unsupported envelope version")
	}
	for _, field := range []string{"kid", "ts", "nonce", "ek", "iv", "ct", "aad"} {
		if envelope[field] == nil || fmt.Sprint(envelope[field]) == "" {
			return nil, fmt.Errorf("missing field %s", field)
		}
	}
	tsSec, err := parseTimestampSeconds(envelope["ts"])
	if err != nil {
		return nil, err
	}
	nowSec := float64(p.now().UnixMilli()) / 1000.0
	if math.Abs(nowSec-tsSec) > ReplayWindowSeconds {
		return nil, fmt.Errorf("envelope timestamp expired")
	}
	nonce := strings.TrimSpace(fmt.Sprint(envelope["nonce"]))
	if nonce == "" || len(nonce) > 128 || strings.ContainsAny(nonce, " \t\r\n") {
		return nil, fmt.Errorf("invalid nonce")
	}
	canonicalTS, err := canonicalTSString(envelope["ts"])
	if err != nil {
		return nil, err
	}
	kid := fmt.Sprint(envelope["kid"])
	pair, ok := p.pairs[kid]
	if !ok {
		return nil, fmt.Errorf("unknown kid")
	}
	aadRaw, ok := envelope["aad"].(map[string]interface{})
	if !ok {
		return nil, fmt.Errorf("invalid aad")
	}
	aadTSRaw, hasAADTS := aadRaw["ts"]
	aadNonceRaw, hasAADNonce := aadRaw["nonce"]
	if !hasAADTS || !hasAADNonce {
		return nil, fmt.Errorf("aad missing ts or nonce")
	}
	aadTS, err := canonicalTSString(aadTSRaw)
	if err != nil || aadTS != canonicalTS || strings.TrimSpace(fmt.Sprint(aadNonceRaw)) != nonce {
		return nil, fmt.Errorf("aad mismatch")
	}
	aad := map[string]string{
		"method": strings.ToUpper(fmt.Sprint(aadRaw["method"])),
		"nonce":  nonce,
		"path":   fmt.Sprint(aadRaw["path"]),
		"ts":     canonicalTS,
	}
	if aad["method"] != strings.ToUpper(method) || aad["path"] != path {
		return nil, fmt.Errorf("aad mismatch")
	}
	aesKey, err := decryptRequestKeyWithKey(pair.PrivateKey, pair.PrivatePEM, fmt.Sprint(envelope["ek"]))
	if err != nil {
		return nil, err
	}
	iv, err := urlsafeB64Decode(fmt.Sprint(envelope["iv"]))
	if err != nil {
		return nil, err
	}
	ct, err := urlsafeB64Decode(fmt.Sprint(envelope["ct"]))
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(iv) != gcm.NonceSize() {
		return nil, fmt.Errorf("invalid iv length")
	}
	plaintext, err := gcm.Open(nil, iv, ct, buildAADBytes(aad))
	if err != nil {
		return nil, err
	}
	if p.nonceStore != nil {
		acquired, err := p.nonceStore.AcquireNonce(ctx, ReplayNonceKeyPrefix+nonce, ReplayWindowSeconds*time.Second)
		if err != nil {
			return nil, fmt.Errorf("nonce check failed: %w", err)
		}
		if !acquired {
			return nil, fmt.Errorf("replay nonce rejected")
		}
		ctDigest := sha256.Sum256(append(append([]byte{}, iv...), ct...))
		ctKey := ReplayNonceKeyPrefix + "ct:" + hex.EncodeToString(ctDigest[:16])
		ctAcquired, err := p.nonceStore.AcquireNonce(ctx, ctKey, ReplayWindowSeconds*time.Second)
		if err != nil {
			return nil, fmt.Errorf("ciphertext replay check failed: %w", err)
		}
		if !ctAcquired {
			return nil, fmt.Errorf("replayed ciphertext rejected")
		}
	}
	return &DecryptedEnvelope{KID: kid, AESKey: aesKey, AAD: aad, Plaintext: plaintext}, nil
}

func canonicalTSString(raw interface{}) (string, error) {
	switch v := raw.(type) {
	case int:
		return strconv.Itoa(v), nil
	case int64:
		return strconv.FormatInt(v, 10), nil
	case uint64:
		return strconv.FormatUint(v, 10), nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return "", fmt.Errorf("invalid timestamp")
		}
		if math.Trunc(v) == v {
			return strconv.FormatInt(int64(v), 10), nil
		}
		return strconv.FormatFloat(v, 'f', -1, 64), nil
	case float32:
		f := float64(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return "", fmt.Errorf("invalid timestamp")
		}
		if math.Trunc(f) == f {
			return strconv.FormatInt(int64(f), 10), nil
		}
		return strconv.FormatFloat(f, 'f', -1, 64), nil
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return strconv.FormatInt(i, 10), nil
		}
		f, err := v.Float64()
		if err != nil {
			return "", fmt.Errorf("invalid timestamp")
		}
		return strconv.FormatFloat(f, 'f', -1, 64), nil
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return "", fmt.Errorf("invalid timestamp")
		}
		return s, nil
	default:
		return "", fmt.Errorf("invalid timestamp")
	}
}

func parseTimestampSeconds(raw interface{}) (float64, error) {
	var val float64
	switch v := raw.(type) {
	case float64:
		val = v
	case float32:
		val = float64(v)
	case int:
		val = float64(v)
	case int64:
		val = float64(v)
	case uint64:
		val = float64(v)
	case json.Number:
		f, err := v.Float64()
		if err != nil {
			return 0, fmt.Errorf("invalid timestamp")
		}
		val = f
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return 0, fmt.Errorf("invalid timestamp")
		}
		val = f
	default:
		return 0, fmt.Errorf("invalid timestamp")
	}
	if math.IsNaN(val) || math.IsInf(val, 0) || val <= 0 {
		return 0, fmt.Errorf("invalid timestamp")
	}
	// Support both Unix seconds (~1.7e9) and milliseconds (~1.7e12).
	if val >= 1e11 {
		val /= 1000.0
	}
	return val, nil
}

func parseRSAPrivateKey(privatePEM string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(privatePEM))
	if block == nil {
		return nil, fmt.Errorf("invalid private key")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		key, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	}
	if err != nil {
		return nil, err
	}
	rsaKey, ok := key.(*rsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("not RSA key")
	}
	return rsaKey, nil
}

func decryptRequestKeyWithKey(rsaKey *rsa.PrivateKey, privatePEM, ek string) ([]byte, error) {
	if rsaKey == nil {
		var err error
		rsaKey, err = parseRSAPrivateKey(privatePEM)
		if err != nil {
			return nil, err
		}
	}
	enc, err := urlsafeB64Decode(ek)
	if err != nil {
		return nil, err
	}
	return rsa.DecryptOAEP(sha256.New(), rand.Reader, rsaKey, enc, nil)
}

func EncryptResponse(aesKey []byte, payload []byte, kid, method, path string) ([]byte, error) {
	iv := make([]byte, 12)
	if _, err := rand.Read(iv); err != nil {
		return nil, err
	}
	aad := map[string]string{"method": strings.ToUpper(method), "path": path, "direction": "response"}
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	ct := gcm.Seal(nil, iv, payload, buildAADBytes(aad))
	out := map[string]interface{}{
		"v":   EnvelopeVersion,
		"kid": kid,
		"alg": ResponseEnvelopeAlgorithm,
		"aad": aad,
		"iv":  urlsafeB64Encode(iv),
		"ct":  urlsafeB64Encode(ct),
	}
	return json.Marshal(out)
}

func ParseEnvelopeBody(body []byte) (map[string]interface{}, error) {
	var envelope map[string]interface{}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, err
	}
	return envelope, nil
}

func CaptureResponse(buf *bytes.Buffer) func([]byte) (int, error) {
	return buf.Write
}
