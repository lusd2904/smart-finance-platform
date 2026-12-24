package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	sharedcrypto "github.com/lusd2904/smart-finance-platform/services/sfpshared/crypto"
	sharedhalt "github.com/lusd2904/smart-finance-platform/services/sfpshared/halt"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

func jwtForStore(alg string, exp int64) string {
	header, _ := json.Marshal(map[string]any{"alg": alg, "typ": "JWT"})
	payload, _ := json.Marshal(map[string]any{"exp": exp})
	return "m_" + base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

func TestSaveLongbridgeConfigRejectsExpiredJWT(t *testing.T) {
	d := &DB{} // nil sql — must fail before any INSERT
	expired := jwtForStore("RS256", time.Date(2026, 5, 31, 0, 0, 0, 0, time.UTC).Unix())
	err := d.SaveLongbridgeConfig(context.Background(), 42, LongbridgeConfig{
		AppKey:      "hk_m_lustone",
		AccessToken: expired,
	}, "", "", "test")
	if err == nil {
		t.Fatal("expired token must not be persisted")
	}
	if !tradeexec.IsBrokerTokenExpired(err) {
		t.Fatalf("want 401003, got %v", err)
	}
	if !strings.Contains(err.Error(), "token expired, re-save from console") {
		t.Fatalf("msg=%s", err)
	}
}

func TestFormatSecretForLogUsedOnConfigRead(t *testing.T) {
	secret := "super-secret-app-secret"
	tok := jwtForStore("RS256", time.Now().Add(time.Hour).Unix())
	if masked := maskSecret(secret); strings.Contains(masked, secret) || !strings.HasSuffix(masked, secret[len(secret)-4:]) {
		t.Fatalf("mask=%q", masked)
	}
	if masked := maskSecret(tok); strings.Contains(masked, tok) || !strings.HasPrefix(masked, "****") {
		t.Fatalf("token mask leaked: %q", masked)
	}
}

func TestSaveLongbridgeConfigRefusesPlaintextInProd(t *testing.T) {
	d := &DB{}
	err := d.SaveLongbridgeConfig(context.Background(), 42, LongbridgeConfig{
		AppKey:    "ak_12345678",
		AppSecret: "plain-secret-value",
	}, "", "dev-jwt-secret-ignored-in-prod", "prod")
	if err == nil || !strings.Contains(err.Error(), "CREDENTIAL_ENCRYPTION_KEY") {
		t.Fatalf("prod without CREDENTIAL_ENCRYPTION_KEY must fail, got %v", err)
	}
}

func TestEncryptCredentialDevEncryptsAsFernet(t *testing.T) {
	enc, err := sharedcrypto.EncryptCredentialStrictForEnv("secret-123", "", "dev-jwt-key", "dev")
	if err != nil {
		t.Fatalf("unexpected dev encrypt err: %v", err)
	}
	if enc == "secret-123" || !strings.HasPrefix(enc, "v1:gAAAA") {
		t.Fatalf("expected versioned Fernet ciphertext, got %q", enc)
	}
}

func TestReadHaltStateMapsKeysAndFailsClosed(t *testing.T) {
	var seenArgs []driver.NamedValue
	db := sql.OpenDB(streakConnector{query: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		seenArgs = args
		return &streakRows{count: 4, rows: [][]driver.Value{{int64(1), "运维停机", "admin", "2026-12-23 15:00:00"}}}, nil
	}})
	defer db.Close()
	st, found, err := (&DB{sql: db}).ReadHaltState(context.Background(), sharedhalt.UserKey(42))
	if err != nil || !found || !st.Halted || st.Reason != "运维停机" {
		t.Fatalf("unexpected ReadHaltState: st=%+v found=%v err=%v", st, found, err)
	}
	if len(seenArgs) != 2 || seenArgs[0].Value != "user:42" || seenArgs[1].Value != "sfp:trade:halt:user:42" {
		t.Fatalf("unexpected halt_key args: %#v", seenArgs)
	}
}

func TestCheckSentimentGuardBlocksHighRiskScoreAndDBError(t *testing.T) {
	// 1. High-risk 24h event blocks
	dbHR := sql.OpenDB(streakConnector{query: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, "FROM plat_risk_rule") {
			return &streakRows{count: 3, rows: [][]driver.Value{{"全局舆情熔断", "", 30.0}}}, nil
		}
		if strings.Contains(q, "FROM sentiment_entity_impact") {
			return &streakRows{count: 4, rows: [][]driver.Value{{"regulatory", "SEC调查", -0.8, -0.7}}}, nil
		}
		return &streakRows{count: 3}, nil
	}})
	defer dbHR.Close()
	if blocked, reason := (&DB{sql: dbHR}).CheckSentimentGuard(context.Background(), 7, "AAPL", "US"); !blocked || !strings.Contains(reason, "高危事件") {
		t.Fatalf("expected high-risk block, got blocked=%v reason=%q", blocked, reason)
	}

	// 2. 72h negative score <= -threshold blocks
	dbScore := sql.OpenDB(streakConnector{query: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(q, "FROM plat_risk_rule") {
			return &streakRows{count: 3, rows: [][]driver.Value{{"全局舆情熔断", "", 30.0}}}, nil
		}
		if strings.Contains(q, "FROM sentiment_entity_impact") {
			return &streakRows{count: 4}, nil
		}
		if strings.Contains(q, "FROM algo_symbol_sentiment") {
			return &streakRows{count: 3, rows: [][]driver.Value{{-45.0, int64(5), "财报不及预期"}}}, nil
		}
		return &streakRows{count: 3}, nil
	}})
	defer dbScore.Close()
	if blocked, reason := (&DB{sql: dbScore}).CheckSentimentGuard(context.Background(), 7, "AAPL", "US"); !blocked || !strings.Contains(reason, "负面舆情熔断") {
		t.Fatalf("expected negative score block, got blocked=%v reason=%q", blocked, reason)
	}

	// 3. DB error fails closed
	dbErr := sql.OpenDB(streakConnector{query: func(string, []driver.NamedValue) (driver.Rows, error) {
		return nil, errors.New("mysql gone away")
	}})
	defer dbErr.Close()
	if blocked, reason := (&DB{sql: dbErr}).CheckSentimentGuard(context.Background(), 7, "AAPL", "US"); !blocked || !strings.Contains(reason, "Fail-Closed") {
		t.Fatalf("expected Fail-Closed on DB error, got blocked=%v reason=%q", blocked, reason)
	}
}

func TestGetLongbridgeConfigExposesPaperAndTokenExpiryWithoutLeakingToken(t *testing.T) {
	header, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT"})
	expiredUnix := time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC).Unix()
	payload, _ := json.Marshal(map[string]any{"exp": expiredUnix, "ac": "lb_papertrading"})
	rawJWT := "m_" + base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload) + ".sig1234"
	encTok, err := sharedcrypto.EncryptCredentialStrict(rawJWT, "test-cred-key", "")
	if err != nil {
		t.Fatalf("encrypt jwt failed: %v", err)
	}
	db := sql.OpenDB(streakConnector{query: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		return &streakRows{
			count: 9,
			rows: [][]driver.Value{{
				int64(1), "m_appkey_9999", "plain-secret", encTok, "cn", "1", 0.25, 0.12,
				time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC),
			}},
		}, nil
	}})
	defer db.Close()

	d := &DB{sql: db}
	cfg, err := d.GetLongbridgeConfig(context.Background(), 7, "test-cred-key", "", "dev")
	if err != nil {
		t.Fatalf("GetLongbridgeConfig err: %v", err)
	}
	model := d.ToConfigModel(cfg)
	if model["paper"] != true {
		t.Fatalf("expected paper=true from JWT ac=lb_papertrading, got %#v", model["paper"])
	}
	if model["tokenExpired"] != true {
		t.Fatalf("expected tokenExpired=true for 2026-11-18 exp, got %#v", model["tokenExpired"])
	}
	if model["tokenExpiresAt"] != "2026-11-18 08:00:00" {
		t.Fatalf("expected Beijing time 2026-11-18 08:00:00, got %#v", model["tokenExpiresAt"])
	}
	maskedTok, _ := model["accessToken"].(string)
	if !strings.HasPrefix(maskedTok, "****") || strings.Contains(maskedTok, rawJWT) {
		t.Fatalf("accessToken must remain masked, got %q", maskedTok)
	}
}
