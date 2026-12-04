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
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type memNonceStore struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

func newMemNonceStore() *memNonceStore {
	return &memNonceStore{seen: map[string]time.Time{}}
}

func (m *memNonceStore) AcquireNonce(_ context.Context, key string, ttl time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	if exp, ok := m.seen[key]; ok && now.Before(exp) {
		return false, nil
	}
	m.seen[key] = now.Add(ttl)
	return true, nil
}

func generateTestRSAKeyPairPEM(t *testing.T, pkcs1 bool) (privPEM, pubPEM string, pub *rsa.PublicKey) {
	t.Helper()
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate rsa key: %v", err)
	}
	var privBytes []byte
	var privType string
	if pkcs1 {
		privBytes = x509.MarshalPKCS1PrivateKey(priv)
		privType = "RSA PRIVATE KEY"
	} else {
		privBytes, err = x509.MarshalPKCS8PrivateKey(priv)
		if err != nil {
			t.Fatalf("marshal pkcs8: %v", err)
		}
		privType = "PRIVATE KEY"
	}
	pubBytes, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}
	privPEM = string(pem.EncodeToMemory(&pem.Block{Type: privType, Bytes: privBytes}))
	pubPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubBytes}))
	return privPEM, pubPEM, &priv.PublicKey
}

func encryptTestEnvelope(t *testing.T, pub *rsa.PublicKey, kid, method, path string, ts interface{}, nonce string, plaintext []byte) map[string]interface{} {
	t.Helper()
	aesKey := make([]byte, 32)
	if _, err := rand.Read(aesKey); err != nil {
		t.Fatal(err)
	}
	iv := make([]byte, 12)
	if _, err := rand.Read(iv); err != nil {
		t.Fatal(err)
	}
	ek, err := rsa.EncryptOAEP(sha256.New(), rand.Reader, pub, aesKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(aesKey)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	aad := map[string]string{
		"method": strings.ToUpper(method),
		"nonce":  nonce,
		"path":   path,
		"ts":     canonicalTSForTest(ts),
	}
	ct := gcm.Seal(nil, iv, plaintext, buildAADBytes(aad))
	return map[string]interface{}{
		"v":     EnvelopeVersion,
		"alg":   "RSA_OAEP_AES_256_GCM",
		"kid":   kid,
		"ts":    ts,
		"nonce": nonce,
		"ek":    urlsafeB64Encode(ek),
		"iv":    urlsafeB64Encode(iv),
		"ct":    urlsafeB64Encode(ct),
		"aad": map[string]interface{}{
			"method": method,
			"nonce":  nonce,
			"path":   path,
			"ts":     ts,
		},
	}
}

func canonicalTSForTest(ts interface{}) string {
	s, _ := canonicalTSString(ts)
	return s
}

func TestNewProviderPreParsesPrivateKeyAndRejectsInvalidPEM(t *testing.T) {
	privPEM, pubPEM, _ := generateTestRSAKeyPairPEM(t, false)
	p, err := NewProvider(true, "required", "RSA_OAEP_AES_256_GCM", "k1", privPEM, pubPEM, "[]")
	if err != nil {
		t.Fatalf("NewProvider failed: %v", err)
	}
	if p.pairs["k1"].PrivateKey == nil {
		t.Fatal("expected PrivateKey to be pre-parsed during NewProvider")
	}

	if _, err := NewProvider(true, "required", "RSA_OAEP_AES_256_GCM", "k1", "not-a-pem", pubPEM, "[]"); err == nil {
		t.Fatal("expected NewProvider to reject invalid private key PEM")
	}
}

func TestDecryptEnvelopeTimestampAndReplayProtection(t *testing.T) {
	privPEM, pubPEM, pub := generateTestRSAKeyPairPEM(t, true)
	p, err := NewProvider(true, "required", "RSA_OAEP_AES_256_GCM", "k1", privPEM, pubPEM, "[]")
	if err != nil {
		t.Fatalf("NewProvider failed: %v", err)
	}
	fixedNow := time.Unix(1770000000, 0)
	p.nowFn = func() time.Time { return fixedNow }
	ns := newMemNonceStore()
	p.WithNonceStore(ns)

	payload := []byte(`{"username":"admin","password":"secret"}`)

	// 1. Valid envelope with Unix seconds timestamp succeeds.
	envSec := encryptTestEnvelope(t, pub, "k1", "POST", "/open/sync/token", fixedNow.Unix(), "nonce-sec-1", payload)
	dec, err := p.DecryptEnvelope(envSec, "POST", "/open/sync/token")
	if err != nil {
		t.Fatalf("expected valid seconds envelope to decrypt, got: %v", err)
	}
	if !bytes.Equal(dec.Plaintext, payload) {
		t.Fatalf("plaintext mismatch: got %q", string(dec.Plaintext))
	}

	// 2. Replay with the exact same nonce must be rejected (SETNX trans:nonce:{nonce}).
	if _, err := p.DecryptEnvelope(envSec, "POST", "/open/sync/token"); err == nil {
		t.Fatal("expected replayed nonce to be rejected")
	}
	if _, ok := ns.seen[ReplayNonceKeyPrefix+"nonce-sec-1"]; !ok {
		t.Fatalf("expected nonce key %q in nonce store", ReplayNonceKeyPrefix+"nonce-sec-1")
	}

	// 3. Valid envelope with millisecond timestamp succeeds.
	envMS := encryptTestEnvelope(t, pub, "k1", "POST", "/open/sync/token", fixedNow.Add(-120*time.Second).UnixMilli(), "nonce-ms-1", payload)
	if _, err := p.DecryptEnvelope(envMS, "POST", "/open/sync/token"); err != nil {
		t.Fatalf("expected valid ms envelope to decrypt, got: %v", err)
	}

	// 4. Expired timestamps (>300s in past or >300s in future, in seconds and ms) must be rejected.
	expiredCases := []struct {
		name string
		ts   interface{}
	}{
		{"past seconds", fixedNow.Add(-301 * time.Second).Unix()},
		{"future seconds", fixedNow.Add(301 * time.Second).Unix()},
		{"past ms", fixedNow.Add(-301 * time.Second).UnixMilli()},
		{"future ms", fixedNow.Add(301 * time.Second).UnixMilli()},
		{"zero", 0},
		{"non-numeric", "not-a-timestamp"},
	}
	for _, tc := range expiredCases {
		t.Run(tc.name, func(t *testing.T) {
			env := encryptTestEnvelope(t, pub, "k1", "POST", "/open/sync/token", tc.ts, "nonce-"+tc.name, payload)
			if _, err := p.DecryptEnvelope(env, "POST", "/open/sync/token"); err == nil {
				t.Fatalf("expected %s timestamp to be rejected", tc.name)
			}
		})
	}
}

func TestMiddlewareMaxBytesAndRoundTrip(t *testing.T) {
	privPEM, pubPEM, pub := generateTestRSAKeyPairPEM(t, false)
	p, err := NewProvider(true, "required", "RSA_OAEP_AES_256_GCM", "k1", privPEM, pubPEM, "[]")
	if err != nil {
		t.Fatal(err)
	}
	p.WithNonceStore(newMemNonceStore())
	mw := NewMiddleware(p, []string{"/open/sync/token"}, []string{"/open/sync/token"})

	downstreamCalls := 0
	handler := mw.Wrap("/open/sync/token", func(w http.ResponseWriter, r *http.Request) {
		downstreamCalls++
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":200,"ok":true}`))
	})

	// 1. Oversized body (> 4 MiB) is rejected by MaxBytesReader with 413.
	oversized := bytes.Repeat([]byte("a"), maxEncryptedBodyBytes+1024)
	reqBig := httptest.NewRequest(http.MethodPost, "/open/sync/token", bytes.NewReader(oversized))
	reqBig.Header.Set(headerEncryptRequest, "1")
	recBig := httptest.NewRecorder()
	handler(recBig, reqBig)
	if recBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body expected 413, got %d body=%s", recBig.Code, recBig.Body.String())
	}
	if downstreamCalls != 0 {
		t.Fatalf("downstream should not be called on oversized body")
	}

	// 2. Normal encrypted request succeeds and encrypts response; replay fails.
	env := encryptTestEnvelope(t, pub, "k1", "POST", "/open/sync/token", time.Now().Unix(), "nonce-http-1", []byte(`{"username":"admin"}`))
	rawEnv, _ := json.Marshal(env)

	reqOK := httptest.NewRequest(http.MethodPost, "/open/sync/token", bytes.NewReader(rawEnv))
	reqOK.Header.Set(headerEncryptRequest, "1")
	recOK := httptest.NewRecorder()
	handler(recOK, reqOK)
	if recOK.Code != http.StatusOK || recOK.Header().Get(headerEncryptResponse) != "1" {
		t.Fatalf("expected encrypted 200 response, got code=%d hdr=%q body=%s", recOK.Code, recOK.Header().Get(headerEncryptResponse), recOK.Body.String())
	}
	if downstreamCalls != 1 {
		t.Fatalf("expected downstream called once, got %d", downstreamCalls)
	}

	// Replay the same HTTP request body.
	reqReplay := httptest.NewRequest(http.MethodPost, "/open/sync/token", bytes.NewReader(rawEnv))
	reqReplay.Header.Set(headerEncryptRequest, "1")
	recReplay := httptest.NewRecorder()
	handler(recReplay, reqReplay)
	var errBody map[string]interface{}
	if err := json.Unmarshal(recReplay.Body.Bytes(), &errBody); err != nil {
		t.Fatalf("expected JSON error envelope on replay: %v", err)
	}
	if errBody["success"] != false {
		t.Fatalf("expected replay to fail, got %v", errBody)
	}
	if downstreamCalls != 1 {
		t.Fatalf("downstream must not be called on replayed request, calls=%d", downstreamCalls)
	}
}

func TestDecryptEnvelopeRejectsMalformedIVAndSwappedTSOrNonce(t *testing.T) {
	privPEM, pubPEM, pub := generateTestRSAKeyPairPEM(t, false)
	p, err := NewProvider(true, "required", "RSA_OAEP_AES_256_GCM", "k1", privPEM, pubPEM, "[]")
	if err != nil {
		t.Fatal(err)
	}
	fixedNow := time.Unix(1770000000, 0)
	p.nowFn = func() time.Time { return fixedNow }
	p.WithNonceStore(newMemNonceStore())

	env := encryptTestEnvelope(t, pub, "k1", "POST", "/open/sync/token", fixedNow.Unix(), "nonce-bind-1", []byte(`{"ok":1}`))

	// Mutating outer nonce or ts without matching AAD must fail.
	tamperNonce := map[string]interface{}{}
	for k, v := range env {
		tamperNonce[k] = v
	}
	tamperNonce["nonce"] = "nonce-bind-swapped"
	if _, err := p.DecryptEnvelope(tamperNonce, "POST", "/open/sync/token"); err == nil {
		t.Fatal("expected swapped outer nonce to be rejected")
	}

	tamperTS := map[string]interface{}{}
	for k, v := range env {
		tamperTS[k] = v
	}
	tamperTS["ts"] = fixedNow.Unix() + 10
	if _, err := p.DecryptEnvelope(tamperTS, "POST", "/open/sync/token"); err == nil {
		t.Fatal("expected swapped outer ts to be rejected")
	}

	// Short IV must return error cleanly instead of panicking in cipher.GCM.Open.
	badIV := map[string]interface{}{}
	for k, v := range env {
		badIV[k] = v
	}
	badIV["iv"] = urlsafeB64Encode([]byte("short"))
	badIV["nonce"] = "nonce-bad-iv"
	badIV["aad"] = map[string]interface{}{
		"method": "POST", "nonce": "nonce-bad-iv", "path": "/open/sync/token", "ts": fixedNow.Unix(),
	}
	if _, err := p.DecryptEnvelope(badIV, "POST", "/open/sync/token"); err == nil {
		t.Fatal("expected malformed iv length to fail cleanly")
	}
}
