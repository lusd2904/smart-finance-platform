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
	"time"
)

type barkTestState struct {
	mu          sync.Mutex
	subs        map[int64]*BarkSub
	logs        []BarkPushLog
	nextLogID   int64
	lastLogUID  int64
	lastLogLim  int64
	lastLogOff  int64
	lastSQLList []string
}

func newBarkTestDB(t *testing.T) (*sql.DB, *barkTestState) {
	t.Helper()
	st := &barkTestState{
		subs: map[int64]*BarkSub{},
	}
	db := sql.OpenDB(&barkTestConnector{st: st})
	t.Cleanup(func() { _ = db.Close() })
	return db, st
}

type barkTestConnector struct{ st *barkTestState }

func (c *barkTestConnector) Connect(context.Context) (driver.Conn, error) {
	return &barkTestConn{st: c.st}, nil
}
func (c *barkTestConnector) Driver() driver.Driver { return nil }

type barkTestConn struct{ st *barkTestState }

func (c *barkTestConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *barkTestConn) Close() error                        { return nil }
func (c *barkTestConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }

func asStr(v driver.Value) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	if b, ok := v.([]byte); ok {
		return string(b)
	}
	return ""
}

func (c *barkTestConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	c.st.lastSQLList = append(c.st.lastSQLList, query)
	q := strings.ToUpper(query)
	switch {
	case strings.Contains(q, "INSERT INTO PLAT_BARK_SUBSCRIPTION"):
		uid := args[0].Value.(int64)
		var dk sql.NullString
		if args[3].Value != nil {
			dk = sql.NullString{String: asStr(args[3].Value), Valid: true}
		}
		existing := c.st.subs[uid]
		subID := int(uid) + 100
		var lastErr sql.NullString
		if existing != nil {
			subID = existing.SubID
			lastErr = existing.LastError
		}
		c.st.subs[uid] = &BarkSub{
			SubID:             subID,
			UserID:            int(uid),
			Enabled:           asStr(args[1].Value),
			ServerURL:         asStr(args[2].Value),
			DeviceKey:         dk,
			Markets:           asStr(args[4].Value),
			EnablePremarket:   asStr(args[5].Value),
			EnableCloseReview: asStr(args[6].Value),
			EnableRiskAlert:   asStr(args[7].Value),
			EnableOpsAlert:    asStr(args[8].Value),
			QuietUSClose:      asStr(args[9].Value),
			Sound:             asStr(args[10].Value),
			LastError:         lastErr,
			UpdateTime:        sql.NullTime{Time: time.Now().UTC(), Valid: true},
		}
		return driver.RowsAffected(1), nil
	case strings.Contains(q, "UPDATE PLAT_BARK_SUBSCRIPTION"):
		uid := args[1].Value.(int64)
		if sub, ok := c.st.subs[uid]; ok {
			if args[0].Value == nil {
				sub.LastError = sql.NullString{}
			} else {
				sub.LastError = sql.NullString{String: asStr(args[0].Value), Valid: true}
			}
		}
		return driver.RowsAffected(1), nil
	case strings.Contains(q, "INSERT INTO PLAT_BARK_PUSH_LOG"):
		c.st.nextLogID++
		entry := BarkPushLog{
			ID:         c.st.nextLogID,
			UserID:     int(args[0].Value.(int64)),
			Market:     asStr(args[1].Value),
			Slot:       asStr(args[2].Value),
			TradeDate:  asStr(args[3].Value),
			DedupKey:   asStr(args[4].Value),
			Title:      asStr(args[5].Value),
			Subtitle:   asStr(args[6].Value),
			Body:       asStr(args[7].Value),
			Level:      asStr(args[8].Value),
			Status:     asStr(args[9].Value),
			ErrorMsg:   asStr(args[10].Value),
			CreateTime: time.Now().UTC().Format("2006-01-02 15:04:05"),
		}
		c.st.logs = append(c.st.logs, entry)
		return barkInsertResult{id: entry.ID}, nil
	}
	return driver.RowsAffected(0), nil
}

type barkInsertResult struct{ id int64 }

func (r barkInsertResult) LastInsertId() (int64, error) { return r.id, nil }
func (r barkInsertResult) RowsAffected() (int64, error) { return 1, nil }

func (c *barkTestConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	q := strings.ToUpper(query)
	switch {
	case strings.Contains(q, "FROM PLAT_BARK_SUBSCRIPTION"):
		uid := args[0].Value.(int64)
		cols := []string{"sub_id", "user_id", "enabled", "server_url", "device_key", "markets", "enable_premarket", "enable_close_review", "enable_risk_alert", "enable_ops_alert", "quiet_us_close", "sound", "last_error", "update_time"}
		sub, ok := c.st.subs[uid]
		if !ok {
			return &hrGuardRows{cols: cols}, nil
		}
		var dkVal, errVal, updVal driver.Value
		if sub.DeviceKey.Valid {
			dkVal = sub.DeviceKey.String
		}
		if sub.LastError.Valid {
			errVal = sub.LastError.String
		}
		if sub.UpdateTime.Valid {
			updVal = sub.UpdateTime.Time
		}
		return &hrGuardRows{
			cols: cols,
			vals: [][]driver.Value{{
				int64(sub.SubID), int64(sub.UserID), sub.Enabled, sub.ServerURL, dkVal, sub.Markets,
				sub.EnablePremarket, sub.EnableCloseReview, sub.EnableRiskAlert, sub.EnableOpsAlert,
				sub.QuietUSClose, sub.Sound, errVal, updVal,
			}},
		}, nil
	case strings.Contains(q, "SELECT COUNT(*) FROM PLAT_BARK_PUSH_LOG"):
		uid := args[0].Value.(int64)
		c.st.lastLogUID = uid
		cnt := 0
		for _, item := range c.st.logs {
			if int64(item.UserID) == uid {
				cnt++
			}
		}
		return &hrGuardRows{cols: []string{"cnt"}, vals: [][]driver.Value{{int64(cnt)}}}, nil
	case strings.Contains(q, "FROM PLAT_BARK_PUSH_LOG"):
		uid := args[0].Value.(int64)
		lim := args[len(args)-2].Value.(int64)
		off := args[len(args)-1].Value.(int64)
		c.st.lastLogUID = uid
		c.st.lastLogLim = lim
		c.st.lastLogOff = off
		cols := []string{"id", "user_id", "market", "slot", "trade_date", "title", "subtitle", "body", "level", "status", "error_msg", "create_time"}
		matched := make([]BarkPushLog, 0)
		for i := len(c.st.logs) - 1; i >= 0; i-- {
			if int64(c.st.logs[i].UserID) == uid {
				matched = append(matched, c.st.logs[i])
			}
		}
		start := int(off)
		if start > len(matched) {
			start = len(matched)
		}
		end := start + int(lim)
		if end > len(matched) {
			end = len(matched)
		}
		vals := make([][]driver.Value, 0, end-start)
		for _, it := range matched[start:end] {
			vals = append(vals, []driver.Value{
				it.ID, int64(it.UserID), it.Market, it.Slot, it.TradeDate,
				it.Title, it.Subtitle, it.Body, it.Level, it.Status, it.ErrorMsg, time.Now().UTC(),
			})
		}
		return &hrGuardRows{cols: cols, vals: vals}, nil
	default:
		return nil, errors.New("unexpected query: " + query)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestValidateBarkServerURL(t *testing.T) {
	valid := map[string]string{
		"":                                 "https://api.day.app",
		"  ":                               "https://api.day.app",
		"https://api.day.app/":             "https://api.day.app",
		"HTTPS://Bark.Example.COM:8443/v2/": "https://bark.example.com:8443/v2",
	}
	for in, want := range valid {
		got, err := ValidateBarkServerURL(in)
		if err != nil || got != want {
			t.Fatalf("ValidateBarkServerURL(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}

	invalid := []string{
		"http://api.day.app",
		"https://user:pass@api.day.app",
		"https://user@api.day.app",
		"https://api.day.app?key=1",
		"https://api.day.app#section",
		"https://localhost/push",
		"https://bark.local",
		"https://metadata.google.internal",
		"https://metadata.goog",
		"https://127.0.0.1",
		"https://127.0.0.1:8443",
		"https://[::1]/",
		"https://10.0.0.1",
		"https://172.16.0.5",
		"https://192.168.1.1",
		"https://169.254.169.254",
		"https://100.64.0.1",
		"https://100.100.100.200",
		"https://[fd00:ec2::254]",
		"https://api.day.app/../secret",
		"ftp://api.day.app",
	}
	for _, in := range invalid {
		if got, err := ValidateBarkServerURL(in); err == nil {
			t.Fatalf("expected %q rejected, got %q", in, got)
		}
	}
}

func TestNormalizeBarkMarketsAndSound(t *testing.T) {
	got, err := NormalizeBarkMarkets("us, cn, US")
	if err != nil || got != "CN,US" {
		t.Fatalf("NormalizeBarkMarkets string = (%q, %v), want (CN,US, nil)", got, err)
	}
	got, err = NormalizeBarkMarkets([]interface{}{"hk", "us"})
	if err != nil || got != "HK,US" {
		t.Fatalf("NormalizeBarkMarkets slice = (%q, %v), want (HK,US, nil)", got, err)
	}
	got, err = NormalizeBarkMarkets(nil)
	if err != nil || got != "CN,HK,US" {
		t.Fatalf("NormalizeBarkMarkets nil = (%q, %v), want (CN,HK,US, nil)", got, err)
	}
	if _, err := NormalizeBarkMarkets("US,JP"); err == nil {
		t.Fatal("expected unsupported market JP rejected")
	}

	if s, err := ValidateBarkSound("minuet"); err != nil || s != "minuet" {
		t.Fatalf("ValidateBarkSound valid failed: %q %v", s, err)
	}
	if _, err := ValidateBarkSound("bad sound/path"); err == nil {
		t.Fatal("expected invalid sound rejected")
	}
}

func TestBarkConfigEncryptPreserveAndMask(t *testing.T) {
	db, st := newBarkTestDB(t)
	svc := &Service{
		Repo:          &Repo{DB: db},
		CredentialKey: "test-bark-cred-key-32bytes-secret",
		AppEnv:        "prod",
	}
	ctx := context.Background()

	// 1. Default view before any record exists
	def, err := svc.GetBarkConfig(ctx, 42)
	if err != nil {
		t.Fatal(err)
	}
	if def.Enabled || def.ServerURL != DefaultBarkServerURL || def.HasDeviceKey || def.DeviceKey != "" || def.Markets != "CN,HK,US" || !def.EnablePremarket || !def.QuietUSClose {
		t.Fatalf("unexpected default bark config: %+v", def)
	}

	// 2. PUT saves v1: ciphertext and returns masked ****<last4>
	const plainKey = "test-0000-0000-9876" // gitleaks:allow
	saved, err := svc.SaveBarkConfig(ctx, 42, map[string]interface{}{
		"enabled":           true,
		"serverUrl":         "https://bark.example.com/",
		"deviceKey":         plainKey,
		"markets":           []interface{}{"us", "hk"},
		"enablePremarket":   true,
		"enableCloseReview": false,
		"enableRiskAlert":   true,
		"enableOpsAlert":    true,
		"quietUsClose":      false,
		"sound":             "bell",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !saved.Enabled || saved.ServerURL != "https://bark.example.com" || !saved.HasDeviceKey || saved.DeviceKey != "****9876" || saved.Markets != "HK,US" || saved.EnableCloseReview || !saved.EnableOpsAlert || saved.QuietUSClose || saved.Sound != "bell" {
		t.Fatalf("unexpected saved view: %+v", saved)
	}
	st.mu.Lock()
	enc1 := st.subs[42].DeviceKey.String
	st.mu.Unlock()
	if !strings.HasPrefix(enc1, "v1:") || strings.Contains(enc1, plainKey) {
		t.Fatalf("expected v1: ciphertext without plaintext, got %q", enc1)
	}

	// 3. PUT with empty deviceKey or masked "****9876" preserves existing ciphertext
	for _, keptInput := range []string{"", "****9876", "****other"} {
		upd, err := svc.SaveBarkConfig(ctx, 42, map[string]interface{}{
			"enabled":   true,
			"deviceKey": keptInput,
		})
		if err != nil {
			t.Fatalf("preserve key (%q) failed: %v", keptInput, err)
		}
		if !upd.HasDeviceKey || upd.DeviceKey != "****9876" {
			t.Fatalf("expected masked key preserved for input %q, got %+v", keptInput, upd)
		}
		st.mu.Lock()
		encNow := st.subs[42].DeviceKey.String
		st.mu.Unlock()
		if encNow != enc1 {
			t.Fatalf("ciphertext unexpectedly overwritten for input %q", keptInput)
		}
	}

	// 4. Legacy plaintext rejected when CREDENTIAL_REJECT_LEGACY_PLAINTEXT=1
	st.mu.Lock()
	st.subs[42].DeviceKey = sql.NullString{String: "legacy-raw-key-1234", Valid: true}
	st.mu.Unlock()
	t.Setenv("CREDENTIAL_REJECT_LEGACY_PLAINTEXT", "1")
	rejectedView, err := svc.GetBarkConfig(ctx, 42)
	if err != nil {
		t.Fatal(err)
	}
	if rejectedView.HasDeviceKey || rejectedView.DeviceKey != "" {
		t.Fatalf("expected legacy plaintext rejected under CREDENTIAL_REJECT_LEGACY_PLAINTEXT=1, got %+v", rejectedView)
	}
}

func TestBarkTestPushPayloadLoggingAndRedaction(t *testing.T) {
	db, st := newBarkTestDB(t)
	const secretKey = "test-0000-0000-xyz7" // gitleaks:allow
	var capturedReq *http.Request
	var capturedBody map[string]interface{}
	respondFail := false

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			capturedReq = r
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &capturedBody)
			if respondFail {
				// Simulate upstream echoing device_key inside error message to ensure strict redaction.
				body := `{"code":400,"message":"invalid device_key ` + secretKey + ` rejected"}`
				return &http.Response{
					StatusCode: http.StatusBadRequest,
					Header:     make(http.Header),
					Body:       io.NopCloser(bytes.NewBufferString(body)),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(bytes.NewBufferString(`{"code":200,"message":"success"}`)),
			}, nil
		}),
	}

	svc := &Service{
		Repo:           &Repo{DB: db},
		BarkHTTPClient: client,
		CredentialKey:  "test-bark-cred-key-32bytes-secret",
		AppEnv:         "prod",
	}
	ctx := context.Background()

	if _, err := svc.SaveBarkConfig(ctx, 7, map[string]interface{}{
		"enabled":   true,
		"serverUrl": "https://bark.example.com",
		"deviceKey": secretKey,
		"sound":     "alarm",
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Successful test push
	res, err := svc.TestBark(ctx, 7)
	if err != nil {
		t.Fatalf("TestBark failed: %v", err)
	}
	if !res.OK || res.LogID <= 0 {
		t.Fatalf("unexpected TestBark result: %+v", res)
	}
	if capturedReq == nil || capturedReq.Method != http.MethodPost || capturedReq.URL.String() != "https://bark.example.com/push" {
		t.Fatalf("unexpected Bark request: %+v", capturedReq)
	}
	if capturedBody["device_key"] != secretKey ||
		capturedBody["group"] != "SFP-测试" ||
		capturedBody["level"] != "active" ||
		capturedBody["url"] != "https://sfp.luapi.top/app/" ||
		capturedBody["sound"] != "alarm" ||
		int(capturedBody["isArchive"].(float64)) != 1 ||
		capturedBody["title"] == "" || capturedBody["subtitle"] == "" || capturedBody["body"] == "" {
		t.Fatalf("unexpected Bark push payload: %+v", capturedBody)
	}

	// 2. Failed test push must write failed log AND redact device_key everywhere
	respondFail = true
	_, ferr := svc.TestBark(ctx, 7)
	if ferr == nil {
		t.Fatal("expected TestBark error on HTTP 400")
	}
	if strings.Contains(ferr.Error(), secretKey) {
		t.Fatalf("error leaked plaintext device_key: %s", ferr.Error())
	}

	st.mu.Lock()
	logCount := len(st.logs)
	lastLog := st.logs[len(st.logs)-1]
	lastSubErr := st.subs[7].LastError.String
	st.mu.Unlock()
	if logCount != 2 || lastLog.Status != "failed" || lastLog.Market != "TEST" || lastLog.Slot != "test" {
		t.Fatalf("unexpected bark push logs: count=%d last=%+v", logCount, lastLog)
	}
	if strings.Contains(lastLog.ErrorMsg, secretKey) || strings.Contains(lastSubErr, secretKey) {
		t.Fatalf("plaintext device_key leaked to DB log/last_error: log=%q sub=%q", lastLog.ErrorMsg, lastSubErr)
	}

	// 3. Tenant-isolated pagination & cap at 100
	// Seed another user's log to verify tenant isolation.
	st.mu.Lock()
	st.logs = append(st.logs, BarkPushLog{ID: 999, UserID: 8, Market: "US", Slot: "premarket", Status: "sent"})
	st.mu.Unlock()

	page, err := svc.ListBarkLogs(ctx, 7, 1, 500, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if page.Limit != 100 || page.Total != 2 || len(page.Items) != 2 {
		t.Fatalf("unexpected log page (must cap limit=100 and isolate user 7): %+v", page)
	}
	if st.lastLogUID != 7 || st.lastLogLim != 100 {
		t.Fatalf("unexpected query params uid=%d lim=%d", st.lastLogUID, st.lastLogLim)
	}
	defPage, err := svc.ListBarkLogs(ctx, 7, 0, 0, "", "", "")
	if err != nil || defPage.Limit != 30 || defPage.Page != 1 {
		t.Fatalf("expected default page=1 limit=30, got %+v err=%v", defPage, err)
	}
}
