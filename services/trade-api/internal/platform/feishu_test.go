package platform

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

type feishuTestState struct {
	mu   sync.Mutex
	subs map[int64]*FeishuSub
}

func newFeishuTestDB(t *testing.T) (*sql.DB, *feishuTestState) {
	t.Helper()
	st := &feishuTestState{subs: map[int64]*FeishuSub{}}
	db := sql.OpenDB(&feishuTestConnector{st: st})
	t.Cleanup(func() { _ = db.Close() })
	return db, st
}

type feishuTestConnector struct{ st *feishuTestState }

func (c *feishuTestConnector) Connect(context.Context) (driver.Conn, error) {
	return &feishuTestConn{st: c.st}, nil
}
func (c *feishuTestConnector) Driver() driver.Driver { return nil }

type feishuTestConn struct{ st *feishuTestState }

func (c *feishuTestConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *feishuTestConn) Close() error                        { return nil }
func (c *feishuTestConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }

func (c *feishuTestConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	if strings.Contains(strings.ToUpper(query), "INSERT INTO PLAT_FEISHU_SUBSCRIPTION") {
		uid := args[0].Value.(int64)
		var pWH, gWH sql.NullString
		if args[3].Value != nil {
			pWH = sql.NullString{String: asStr(args[3].Value), Valid: true}
		}
		if args[4].Value != nil {
			gWH = sql.NullString{String: asStr(args[4].Value), Valid: true}
		}
		c.st.subs[uid] = &FeishuSub{
			SubID:           int(uid) + 200,
			UserID:          int(uid),
			PersonalEnabled: asStr(args[1].Value),
			GroupEnabled:    asStr(args[2].Value),
			PersonalWebhook: pWH,
			GroupWebhook:    gWH,
			PushTime:        asStr(args[5].Value),
			Timezone:        asStr(args[6].Value),
		}
		return driver.RowsAffected(1), nil
	}
	return driver.RowsAffected(0), nil
}

func (c *feishuTestConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	if strings.Contains(strings.ToUpper(query), "FROM PLAT_FEISHU_SUBSCRIPTION") {
		uid := args[0].Value.(int64)
		cols := []string{
			"sub_id", "user_id", "personal_enabled", "group_enabled",
			"personal_webhook", "group_webhook", "push_time", "timezone",
			"last_personal_key", "last_group_key", "last_error",
		}
		sub, ok := c.st.subs[uid]
		if !ok {
			return &hrGuardRows{cols: cols}, nil
		}
		var pWH, gWH, lpKey, lgKey, lErr driver.Value
		if sub.PersonalWebhook.Valid {
			pWH = sub.PersonalWebhook.String
		}
		if sub.GroupWebhook.Valid {
			gWH = sub.GroupWebhook.String
		}
		if sub.LastPersonalKey.Valid {
			lpKey = sub.LastPersonalKey.String
		}
		if sub.LastGroupKey.Valid {
			lgKey = sub.LastGroupKey.String
		}
		if sub.LastError.Valid {
			lErr = sub.LastError.String
		}
		return &hrGuardRows{
			cols: cols,
			vals: [][]driver.Value{{
				int64(sub.SubID), int64(sub.UserID), sub.PersonalEnabled, sub.GroupEnabled,
				pWH, gWH, sub.PushTime, sub.Timezone, lpKey, lgKey, lErr,
			}},
		}, nil
	}
	return nil, errors.New("unexpected query: " + query)
}

func TestFeishuConfigEncryptMaskPreserveClearAndRejectInvalidURL(t *testing.T) {
	db, st := newFeishuTestDB(t)
	svc := &Service{
		Repo:          &Repo{DB: db},
		CredentialKey: "test-feishu-cred-key-32bytes-sec",
		AppEnv:        "prod",
	}
	ctx := context.Background()

	// 1. Default unconfigured view
	def, err := svc.GetFeishuConfig(ctx, 18)
	if err != nil {
		t.Fatal(err)
	}
	if def.PersonalWebhook != "" || def.GroupWebhook != "" || def.PersonalWebhookConfigured || def.GroupWebhookConfigured {
		t.Fatalf("unexpected default feishu view: %+v", def)
	}

	// 2. Save valid URLs -> encrypted v1: ciphertext in DB, masked view returned
	const personalPlain = "https://open.feishu.cn/open-apis/bot/v2/hook/test-0000-0000-7890"     // gitleaks:allow
	const groupPlain = "https://open.larksuite.com/open-apis/bot/v2/hook/test-1111-2222-abcd"     // gitleaks:allow
	saved, err := svc.SaveFeishuConfig(ctx, 18, map[string]interface{}{
		"personalEnabled": true,
		"groupEnabled":    true,
		"personalWebhook": personalPlain,
		"groupWebhook":    groupPlain,
		"pushTime":        "18:30",
		"timezone":        "Asia/Shanghai",
	})
	if err != nil {
		t.Fatalf("SaveFeishuConfig failed: %v", err)
	}
	if !saved.PersonalWebhookConfigured || saved.PersonalWebhook != "https://open.feishu.cn/.../****7890" {
		t.Fatalf("unexpected masked personal webhook: %+v", saved)
	}
	if !saved.GroupWebhookConfigured || saved.GroupWebhook != "https://open.larksuite.com/.../****abcd" {
		t.Fatalf("unexpected masked group webhook: %+v", saved)
	}

	st.mu.Lock()
	encPersonal := st.subs[18].PersonalWebhook.String
	encGroup := st.subs[18].GroupWebhook.String
	st.mu.Unlock()
	if !strings.HasPrefix(encPersonal, "v1:") || strings.Contains(encPersonal, "7890") || strings.Contains(encPersonal, "feishu.cn") {
		t.Fatalf("expected personal webhook stored encrypted, got %q", encPersonal)
	}
	if !strings.HasPrefix(encGroup, "v1:") || strings.Contains(encGroup, "abcd") || strings.Contains(encGroup, "larksuite.com") {
		t.Fatalf("expected group webhook stored encrypted, got %q", encGroup)
	}

	// GET returns masked view
	got, err := svc.GetFeishuConfig(ctx, 18)
	if err != nil {
		t.Fatal(err)
	}
	if !got.PersonalWebhookConfigured || got.PersonalWebhook != "https://open.feishu.cn/.../****7890" ||
		!got.GroupWebhookConfigured || got.GroupWebhook != "https://open.larksuite.com/.../****abcd" {
		t.Fatalf("unexpected GET feishu view: %+v", got)
	}

	// 3. PUT with masked value ("****") preserves original ciphertext
	preserved, err := svc.SaveFeishuConfig(ctx, 18, map[string]interface{}{
		"personalEnabled": true,
		"groupEnabled":    true,
		"personalWebhook": "https://open.feishu.cn/.../****7890",
		"groupWebhook":    "****",
		"pushTime":        "19:00",
		"timezone":        "Asia/Shanghai",
	})
	if err != nil {
		t.Fatalf("preserve masked webhooks failed: %v", err)
	}
	if !preserved.PersonalWebhookConfigured || !preserved.GroupWebhookConfigured || preserved.PushTime != "19:00:00" {
		t.Fatalf("unexpected preserved view: %+v", preserved)
	}
	st.mu.Lock()
	if st.subs[18].PersonalWebhook.String != encPersonal || st.subs[18].GroupWebhook.String != encGroup {
		st.mu.Unlock()
		t.Fatal("masked PUT unexpectedly overwrote existing ciphertexts")
	}
	st.mu.Unlock()

	// 4. PUT with "" clears personalWebhook while preserving masked groupWebhook
	cleared, err := svc.SaveFeishuConfig(ctx, 18, map[string]interface{}{
		"personalEnabled": false,
		"groupEnabled":    true,
		"personalWebhook": "",
		"groupWebhook":    "https://open.larksuite.com/.../****abcd",
	})
	if err != nil {
		t.Fatalf("clear personal webhook failed: %v", err)
	}
	if cleared.PersonalWebhookConfigured || cleared.PersonalWebhook != "" {
		t.Fatalf("expected personalWebhook cleared, got %+v", cleared)
	}
	if !cleared.GroupWebhookConfigured || cleared.GroupWebhook != "https://open.larksuite.com/.../****abcd" {
		t.Fatalf("expected groupWebhook preserved while clearing personal, got %+v", cleared)
	}
	st.mu.Lock()
	if st.subs[18].PersonalWebhook.Valid {
		st.mu.Unlock()
		t.Fatalf("expected cleared personal_webhook to be NULL in DB, got %+v", st.subs[18].PersonalWebhook)
	}
	st.mu.Unlock()

	// 5. Invalid URLs must be rejected before writing DB
	for _, badURL := range []string{
		"http://open.feishu.cn/open-apis/bot/v2/hook/test-0000-1234",
		"https://evil.example.com/open-apis/bot/v2/hook/test-0000-1234",
		"https://127.0.0.1/open-apis/bot/v2/hook/test-0000-1234",
		"https://open.feishu.cn/not-a-hook",
		"not-a-url",
	} {
		if _, err := svc.SaveFeishuConfig(ctx, 18, map[string]interface{}{
			"personalWebhook": badURL,
		}); err == nil {
			t.Fatalf("expected invalid webhook %q rejected", badURL)
		}
	}

	// 6. Strict prod encryption without key fails closed
	noKeySvc := &Service{Repo: &Repo{DB: db}, AppEnv: "prod"}
	if _, err := noKeySvc.SaveFeishuConfig(ctx, 18, map[string]interface{}{
		"personalWebhook": personalPlain,
	}); err == nil {
		t.Fatal("expected prod save without encryption key to fail closed")
	}
}

func TestFeishuTestPushDecryptsAndRedactsErrors(t *testing.T) {
	db, _ := newFeishuTestDB(t)
	const secretToken = "tok-secret-99887766" // gitleaks:allow
	const personalPlain = "https://open.feishu.cn/open-apis/bot/v2/hook/" + secretToken
	var capturedURL string
	var capturedCard map[string]interface{}
	failUpstream := false

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			capturedURL = r.URL.String()
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &capturedCard)
			if failUpstream {
				// Simulate upstream echoing full webhook & secret token in error msg.
				body := `{"code":19024,"msg":"bad webhook ` + personalPlain + ` token=` + secretToken + `"}`
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(bytes.NewBufferString(body)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewBufferString(`{"code":0,"msg":"success"}`)),
			}, nil
		}),
	}

	svc := &Service{
		Repo:             &Repo{DB: db},
		FeishuHTTPClient: client,
		CredentialKey:    "test-feishu-cred-key-32bytes-sec",
		AppEnv:           "prod",
	}
	ctx := context.Background()

	if _, err := svc.SaveFeishuConfig(ctx, 25, map[string]interface{}{
		"personalEnabled": true,
		"personalWebhook": personalPlain,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. TestFeishu decrypts stored ciphertext and sends interactive card to plaintext URL
	res, err := svc.TestFeishu(ctx, 25, "personal")
	if err != nil || !res.OK {
		t.Fatalf("TestFeishu failed: res=%+v err=%v", res, err)
	}
	if capturedURL != personalPlain {
		t.Fatalf("TestFeishu did not send to decrypted webhook URL: got %q", capturedURL)
	}
	if capturedCard["msg_type"] != "interactive" {
		t.Fatalf("unexpected Feishu card payload: %+v", capturedCard)
	}

	// 2. Upstream error echoing webhook/token must be strictly redacted
	failUpstream = true
	_, ferr := svc.TestFeishu(ctx, 25, "personal")
	if ferr == nil {
		t.Fatal("expected TestFeishu to fail when upstream code != 0")
	}
	if strings.Contains(ferr.Error(), personalPlain) || strings.Contains(ferr.Error(), secretToken) {
		t.Fatalf("TestFeishu error leaked webhook or secret token: %s", ferr.Error())
	}
}
