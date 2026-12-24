package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/crypto"
)

type barkMockDB struct {
	holidays         map[string]bool // "MARKET|YYYY-MM-DD"
	subs             [][]driver.Value
	dedupSeen        map[string]bool
	watchlists       map[int64][][]driver.Value
	positions        map[int64][][]driver.Value
	missingWatchCol  bool
	clusters         [][]driver.Value
	pickID           int64
	pickItems        [][]driver.Value
	macroEvents      [][]driver.Value
	heatRow          []driver.Value
	sectors          [][]driver.Value
	highRiskImpacts  [][]driver.Value
	falsifications   [][]driver.Value
	unknownOrders    [][]driver.Value
	failedLogUpdates []string
	subLastErrors    []string
	clusterWindowArg []time.Time
}

func (m *barkMockDB) Connect(context.Context) (driver.Conn, error) { return m, nil }
func (m *barkMockDB) Driver() driver.Driver                        { return nil }
func (m *barkMockDB) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (m *barkMockDB) Close() error                                 { return nil }
func (m *barkMockDB) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }

type barkMockRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *barkMockRows) Columns() []string { return r.cols }
func (r *barkMockRows) Close() error      { return nil }
func (r *barkMockRows) Next(dst []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dst, r.rows[r.idx])
	r.idx++
	return nil
}

type barkMockResult int64

func (r barkMockResult) LastInsertId() (int64, error) { return 0, nil }
func (r barkMockResult) RowsAffected() (int64, error) { return int64(r), nil }

func (m *barkMockDB) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(q, "FROM market_holiday"):
		mkt, _ := args[0].Value.(string)
		day, _ := args[1].Value.(string)
		if m.holidays[strings.ToUpper(mkt)+"|"+day] {
			return &barkMockRows{cols: []string{"1"}, rows: [][]driver.Value{{int64(1)}}}, nil
		}
		return &barkMockRows{cols: []string{"1"}}, nil
	case strings.Contains(q, "FROM plat_bark_subscription"):
		return &barkMockRows{
			cols: []string{"sub_id", "user_id", "enabled", "server_url", "device_key", "markets", "enable_premarket", "enable_close_review", "enable_risk_alert", "enable_ops_alert", "quiet_us_close", "sound", "last_error"},
			rows: m.subs,
		}, nil
	case strings.Contains(q, "FROM sentiment_event_cluster c") && strings.Contains(q, "c.last_seen_at >="):
		if len(args) >= 2 {
			if t0, ok := args[0].Value.(time.Time); ok {
				m.clusterWindowArg = append(m.clusterWindowArg, t0)
			}
		}
		return &barkMockRows{
			cols: []string{"event_type", "rep_title", "sentiment", "news_count"},
			rows: m.clusters,
		}, nil
	case strings.Contains(q, "FROM market_stock_pick\n"):
		if m.pickID <= 0 {
			return &barkMockRows{cols: []string{"pick_id", "trade_date"}}, nil
		}
		return &barkMockRows{
			cols: []string{"pick_id", "trade_date"},
			rows: [][]driver.Value{{m.pickID, "2026-12-21"}},
		}, nil
	case strings.Contains(q, "FROM market_stock_pick_item"):
		return &barkMockRows{
			cols: []string{"symbol", "name", "sig", "score", "change_pct", "reason"},
			rows: m.pickItems,
		}, nil
	case strings.Contains(q, "FROM market_macro_event"):
		return &barkMockRows{
			cols: []string{"d", "title", "event_type"},
			rows: m.macroEvents,
		}, nil
	case strings.Contains(q, "FROM market_heat_snapshot_meta"):
		if len(m.heatRow) == 0 {
			return &barkMockRows{cols: []string{"trade_date", "heat_score", "advance", "decline", "limit_up", "limit_down"}}, nil
		}
		return &barkMockRows{
			cols: []string{"trade_date", "heat_score", "advance", "decline", "limit_up", "limit_down"},
			rows: [][]driver.Value{m.heatRow},
		}, nil
	case strings.Contains(q, "FROM market_sector_daily"):
		return &barkMockRows{
			cols: []string{"sector_name", "cap_weighted_chg", "mainline_score"},
			rows: m.sectors,
		}, nil
	case strings.Contains(q, "FROM sentiment_entity_impact i"):
		return &barkMockRows{
			cols: []string{"id", "cluster_id", "symbol", "market", "event_type", "sentiment", "surprise", "summary", "rep_title", "rep_source", "analysis_version"},
			rows: m.highRiskImpacts,
		}, nil
	case strings.Contains(q, "FROM market_stock_pick_falsification"):
		return &barkMockRows{
			cols: []string{"id", "market", "symbol", "check_date", "trigger_metric", "trigger_op", "trigger_threshold", "actual_value", "reason"},
			rows: m.falsifications,
		}, nil
	case strings.Contains(q, "FROM market_watchlist"):
		if m.missingWatchCol {
			return nil, errors.New("Error 1054 (42S22): Unknown column 'user_id'")
		}
		uid, _ := args[0].Value.(int64)
		return &barkMockRows{
			cols: []string{"market", "symbol"},
			rows: m.watchlists[uid],
		}, nil
	case strings.Contains(q, "FROM user_position"):
		uid, _ := args[0].Value.(int64)
		return &barkMockRows{
			cols: []string{"market", "symbol", "position_type"},
			rows: m.positions[uid],
		}, nil
	case strings.Contains(q, "FROM trade_order_intent"):
		return &barkMockRows{
			cols: []string{"id", "symbol", "market", "side", "message"},
			rows: m.unknownOrders,
		}, nil
	default:
		return &barkMockRows{}, nil
	}
}

func (m *barkMockDB) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	switch {
	case strings.Contains(q, "INSERT IGNORE INTO plat_bark_push_log"):
		if m.dedupSeen == nil {
			m.dedupSeen = map[string]bool{}
		}
		dedupKey, _ := args[4].Value.(string)
		if m.dedupSeen[dedupKey] {
			return barkMockResult(0), nil
		}
		m.dedupSeen[dedupKey] = true
		return barkMockResult(1), nil
	case strings.Contains(q, "UPDATE plat_bark_push_log SET status='failed'"):
		errMsg, _ := args[0].Value.(string)
		m.failedLogUpdates = append(m.failedLogUpdates, errMsg)
		return barkMockResult(1), nil
	case strings.Contains(q, "UPDATE plat_bark_subscription SET last_error"):
		errMsg, _ := args[0].Value.(string)
		m.subLastErrors = append(m.subLastErrors, errMsg)
		return barkMockResult(1), nil
	default:
		return barkMockResult(1), nil
	}
}

func TestBarkMarketSlotWeekendHolidayAndUSDST(t *testing.T) {
	mock := &barkMockDB{
		holidays: map[string]bool{
			"CN|2026-10-01": true,
			"CN|2026-10-02": true,
			"CN|2026-12-21": true, // test Monday holiday -> Tuesday premarket looks back to Friday!
		},
	}
	db := sql.OpenDB(mock)
	defer db.Close()

	sh := barkMarketLocation("CN")
	ny := barkMarketLocation("US")

	// 1. Weekend is silent
	satCN := time.Date(2026, 12, 19, 9, 5, 0, 0, sh)
	if _, ok := resolveBarkMarketSlot(context.Background(), db, "CN", satCN, true); ok {
		t.Fatal("Saturday must be silent for CN")
	}

	// 2. Market holiday is silent
	holidayCN := time.Date(2026, 10, 1, 9, 5, 0, 0, sh)
	if _, ok := resolveBarkMarketSlot(context.Background(), db, "CN", holidayCN, true); ok {
		t.Fatal("CN holiday 2026-10-01 must be silent")
	}

	// 3. Cross-weekend Monday premarket covers Friday 15:00 CST -> Monday 09:05 CST
	monHK := time.Date(2026, 12, 21, 9, 10, 0, 0, sh) // Monday
	specHK, ok := resolveBarkMarketSlot(context.Background(), db, "HK", monHK, true)
	if !ok || specHK.Slot != "premarket" || specHK.Group != "SFP-港股" || specHK.Level != "active" {
		t.Fatalf("unexpected HK Monday premarket slot: ok=%v spec=%+v", ok, specHK)
	}
	wantHKFrom := time.Date(2026, 12, 18, 16, 0, 0, 0, sh) // Friday 16:00 CST
	if !specHK.WindowFrom.Equal(wantHKFrom) {
		t.Fatalf("expected HK Monday premarket window from Friday %v, got %v", wantHKFrom, specHK.WindowFrom)
	}

	// 4. Holiday Monday -> Tuesday CN premarket skips holiday + weekend back to Friday 15:00 CST
	tueCN := time.Date(2026, 12, 22, 9, 5, 0, 0, sh)
	specCN, ok := resolveBarkMarketSlot(context.Background(), db, "CN", tueCN, true)
	if !ok || specCN.Slot != "premarket" {
		t.Fatalf("unexpected CN Tuesday premarket slot: ok=%v spec=%+v", ok, specCN)
	}
	wantCNFrom := time.Date(2026, 12, 18, 15, 0, 0, 0, sh)
	if !specCN.WindowFrom.Equal(wantCNFrom) {
		t.Fatalf("expected CN window from Friday %v, got %v", wantCNFrom, specCN.WindowFrom)
	}

	// 5. US Summer Time (EDT = UTC-4): July 15, 2026 16:30 EDT == 20:30 UTC
	summerUSClose := time.Date(2026, 7, 15, 20, 30, 0, 0, time.UTC)
	if _, offset := summerUSClose.In(ny).Zone(); offset != -4*3600 {
		t.Fatalf("expected EDT (-4h) in July, got offset=%d", offset)
	}
	specUSSummer, ok := resolveBarkMarketSlot(context.Background(), db, "US", summerUSClose, true)
	if !ok || specUSSummer.Slot != "close_review" || specUSSummer.Level != "passive" || specUSSummer.Group != "SFP-美股" {
		t.Fatalf("expected US summer close_review passive, got ok=%v spec=%+v", ok, specUSSummer)
	}

	// 6. US Winter Time (EST = UTC-5): Dec 16, 2026 16:30 EST == 21:30 UTC (20:30 UTC is only 15:30 EST -> outside window!)
	winterWrongUTC := time.Date(2026, 12, 16, 20, 30, 0, 0, time.UTC)
	if _, ok := resolveBarkMarketSlot(context.Background(), db, "US", winterWrongUTC, true); ok {
		t.Fatal("20:30 UTC in December is 15:30 EST and must not fire US close_review")
	}
	winterUSClose := time.Date(2026, 12, 16, 21, 30, 0, 0, time.UTC)
	if _, offset := winterUSClose.In(ny).Zone(); offset != -5*3600 {
		t.Fatalf("expected EST (-5h) in December, got offset=%d", offset)
	}
	specUSWinterActive, ok := resolveBarkMarketSlot(context.Background(), db, "US", winterUSClose, false)
	if !ok || specUSWinterActive.Slot != "close_review" || specUSWinterActive.Level != "active" {
		t.Fatalf("expected US winter close_review active when quiet_us_close=0, got ok=%v spec=%+v", ok, specUSWinterActive)
	}
}

func TestValidateBarkServerURLBlocksSSRFAndHTTP(t *testing.T) {
	for _, bad := range []string{
		"http://api.day.app",
		"https://127.0.0.1/push",
		"https://10.0.0.8/push",
		"https://192.168.1.2/push",
		"https://169.254.169.254/latest/meta-data",
		"https://100.100.100.200/latest/meta-data",
		"https://metadata.google.internal/computeMetadata/v1",
		"https://user:pass@api.day.app",
		"file:///etc/passwd",
	} {
		if _, err := ValidateBarkServerURL(bad); err == nil {
			t.Fatalf("expected SSRF/unsafe bark URL %q to be rejected", bad)
		}
	}
	if _, err := ValidateBarkServerURL("https://api.day.app"); err != nil {
		t.Fatalf("expected official Bark URL allowed, got %v", err)
	}
}

func TestRunBarkPushDedupIsolationEncryptionAndOps(t *testing.T) {
	credKey := "test-bark-encryption-secret-key"
	plainKeyA := "SecretDeviceKeyUserA_998877"
	plainKeyB := "SecretDeviceKeyUserB_112233"
	encKeyA, err := crypto.EncryptCredentialStrict(plainKeyA, credKey, "")
	if err != nil {
		t.Fatalf("encrypt key A: %v", err)
	}
	encKeyB, err := crypto.EncryptCredentialStrict(plainKeyB, credKey, "")
	if err != nil {
		t.Fatalf("encrypt key B: %v", err)
	}

	mock := &barkMockDB{
		subs: [][]driver.Value{
			// User 10: valid HTTPS Bark, CN/HK/US, premarket + risk + ops enabled
			{int64(1), int64(10), "1", "https://api.day.app", encKeyA, "CN,US", "1", "1", "1", "1", "1", "minuet", ""},
			// User 20: valid HTTPS Bark, risk enabled, different watchlist (only AAPL)
			{int64(2), int64(20), "1", "https://api.day.app", encKeyB, "CN", "0", "0", "1", "0", "1", "", ""},
			// User 30: SSRF private IP server_url -> must be blocked and never invoke sender
			{int64(3), int64(30), "1", "https://127.0.0.1:8080", encKeyB, "CN", "1", "1", "1", "0", "1", "", ""},
		},
		clusters: [][]driver.Value{
			{"policy", "央行释放流动性利好科技板块", 0.72, int64(6)},
		},
		pickID: 99,
		pickItems: [][]driver.Value{
			{"600519.SH", "贵州茅台", "买入", 86.5, 1.8, "资金净流入+均线多头"},
		},
		macroEvents: [][]driver.Value{
			{"12-21", "LPR报价公布", "rate"},
		},
		watchlists: map[int64][][]driver.Value{
			10: {{"CN", "600519.SH"}},
			20: {{"US", "AAPL"}},
		},
		highRiskImpacts: [][]driver.Value{
			{int64(501), int64(801), "600519.SH", "CN", "regulatory_probe", -0.88, -1.6, "监管问询函", "茅台收到问询函", "cninfo", int64(2)},
		},
		falsifications: [][]driver.Value{
			{int64(701), "US", "AAPL", "2026-12-21", "momentum", "<", 30.0, 21.5, "跌破动量止损线"},
		},
		unknownOrders: [][]driver.Value{
			{int64(9001), "NVDA", "US", "buy", "broker timeout"},
		},
	}
	db := sql.OpenDB(mock)
	defer db.Close()

	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	if err := rdb.LPush(context.Background(), "sfp:job:dead:llm", `{"jobId":"j1"}`).Err(); err != nil {
		t.Fatal(err)
	}

	// Monday 2026-12-21 09:05 CST (CN premarket window)
	now := time.Date(2026, 12, 21, 9, 5, 0, 0, barkMarketLocation("CN"))
	var sent []BarkMessage
	opts := BarkOptions{
		Now:           now,
		CredentialKey: credKey,
		Sender: func(_ context.Context, serverURL string, msg BarkMessage) error {
			if strings.Contains(serverURL, "127.0.0.1") {
				t.Fatalf("SSRF server_url should never reach sender: %s", serverURL)
			}
			sent = append(sent, msg)
			return nil
		},
	}

	res1, err := RunBarkPushWithOptions(context.Background(), db, rdb, opts)
	if err != nil {
		t.Fatalf("RunBarkPushWithOptions first run err: %v", err)
	}
	if res1["briefingsSent"] != 1 || res1["riskAlertsSent"] != 2 || res1["opsAlertsSent"] != 1 {
		t.Fatalf("unexpected first run counts: %+v", res1)
	}

	// Verify strict user isolation & decrypted device_key routing:
	// - User 10 gets: CN premarket briefing + 600519.SH high-risk alert + Ops alert (NOT AAPL falsification)
	// - User 20 gets: AAPL falsification alert ONLY (NOT 600519.SH high-risk, NOT ops)
	var u10Titles, u20Titles []string
	for _, m := range sent {
		if m.URL != "" {
			t.Fatalf("expected empty BarkMessage.URL, got %q in %+v", m.URL, m)
		}
		if raw, merr := json.Marshal(m); merr != nil {
			t.Fatalf("marshal BarkMessage failed: %v", merr)
		} else if strings.Contains(string(raw), `"url"`) {
			t.Fatalf("expected BarkMessage JSON to omit url field, got %s", string(raw))
		}
		switch m.DeviceKey {
		case plainKeyA:
			u10Titles = append(u10Titles, m.Title)
			if strings.Contains(m.Body, "AAPL") {
				t.Fatalf("user 10 leaked user 20 AAPL alert: %+v", m)
			}
		case plainKeyB:
			u20Titles = append(u20Titles, m.Title)
			if strings.Contains(m.Body, "600519") || m.Group == "SFP-运维告警" {
				t.Fatalf("user 20 leaked user 10 alert: %+v", m)
			}
		default:
			t.Fatalf("unexpected decrypted device_key: %q", m.DeviceKey)
		}
	}
	if len(u10Titles) != 3 || len(u20Titles) != 1 {
		t.Fatalf("unexpected per-user message counts u10=%v u20=%v", u10Titles, u20Titles)
	}

	// Second run in the same 5-minute window must be fully idempotent (0 sent, all deduped)
	res2, err := RunBarkPushWithOptions(context.Background(), db, rdb, opts)
	if err != nil {
		t.Fatalf("RunBarkPushWithOptions second run err: %v", err)
	}
	if res2["briefingsSent"] != 0 || res2["riskAlertsSent"] != 0 || res2["opsAlertsSent"] != 0 {
		t.Fatalf("expected idempotent 0 sends on repeat poll, got %+v", res2)
	}
}

func TestBarkFailureRedactsDeviceKeyInLogsAndDB(t *testing.T) {
	credKey := "test-bark-redact-key"
	plainKey := "UltraSecretBarkDeviceKey_XYZ123"
	encKey, err := crypto.EncryptCredentialStrict(plainKey, credKey, "")
	if err != nil {
		t.Fatal(err)
	}
	mock := &barkMockDB{
		subs: [][]driver.Value{
			{int64(9), int64(42), "1", "https://api.day.app", encKey, "CN", "1", "0", "0", "0", "1", "", ""},
		},
		clusters: [][]driver.Value{{"news", "盘前重磅消息", 0.5, int64(3)}},
	}
	db := sql.OpenDB(mock)
	defer db.Close()

	now := time.Date(2026, 12, 21, 9, 5, 0, 0, barkMarketLocation("CN"))
	res, err := RunBarkPushWithOptions(context.Background(), db, nil, BarkOptions{
		Now:           now,
		CredentialKey: credKey,
		Sender: func(_ context.Context, _ string, msg BarkMessage) error {
			return errors.New("upstream rejected key=" + msg.DeviceKey + " invalid")
		},
	})
	if err != nil {
		t.Fatalf("unexpected top-level error: %v", err)
	}
	if res["failed"] != 1 {
		t.Fatalf("expected failed=1, got %+v", res)
	}
	if len(mock.failedLogUpdates) != 1 || strings.Contains(mock.failedLogUpdates[0], plainKey) {
		t.Fatalf("device_key leaked in push_log error_msg: %v", mock.failedLogUpdates)
	}
	if len(mock.subLastErrors) != 1 || strings.Contains(mock.subLastErrors[0], plainKey) {
		t.Fatalf("device_key leaked in subscription last_error: %v", mock.subLastErrors)
	}
}
