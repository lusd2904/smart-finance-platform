package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestHighRiskEventVersionedAlertCard(t *testing.T) {
	item := HighRiskEventAlertItem{ImpactID: 42, AnalysisVersion: 3, Symbol: "NVDA", Market: "US", EventType: "regulatory_probe"}
	if item.AnalysisVersion != 3 {
		t.Fatal("analysis version missing")
	}
	card := buildHighRiskEventCard([]HighRiskEventAlertItem{item})
	if card["msg_type"] != "interactive" {
		t.Fatalf("unexpected card: %#v", card)
	}
}

func TestUnknownColumnCompatibility(t *testing.T) {
	if isUnknownColumnErr(nil) {
		t.Fatal("nil error reported as unknown column")
	}
	if !isUnknownColumnErr(errors.New("Error 1054 (42S22): Unknown column 'i.revoked' in 'where clause'")) {
		t.Fatal("expected 1054 error to be detected")
	}
}

func TestHighRiskWatchlistSymbolNormalization(t *testing.T) {
	for _, tc := range []struct{ symbol, market, want string }{
		{"00700.HK", "HK", "0700"},
		{"600519.SH", "CN", "600519"},
		{"BABA.US", "US", "BABA"},
		{"BRK.B", "US", "BRK.B"},
	} {
		if got := canonicalAlertSymbol(tc.symbol, tc.market); got != tc.want {
			t.Errorf("canonicalAlertSymbol(%q,%q)=%q want %q", tc.symbol, tc.market, got, tc.want)
		}
	}
}

type hrAlertMockDB struct {
	legacySchema      bool
	missingWatchCol   bool
	queries           []string
	execs             []string
	execArgs          [][]driver.NamedValue
	impactRows        [][]driver.Value
	metaRows          map[int64][]driver.Value
	refutedRows       [][]driver.Value
	prevHistoryRows   [][]driver.Value
	watchlistRows     [][]driver.Value
}

func (m *hrAlertMockDB) Connect(context.Context) (driver.Conn, error) { return m, nil }
func (m *hrAlertMockDB) Driver() driver.Driver                        { return nil }
func (m *hrAlertMockDB) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (m *hrAlertMockDB) Close() error                                 { return nil }
func (m *hrAlertMockDB) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }

type hrMockRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *hrMockRows) Columns() []string { return r.cols }
func (r *hrMockRows) Close() error      { return nil }
func (r *hrMockRows) Next(dst []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dst, r.rows[r.idx])
	r.idx++
	return nil
}

type hrMockResult struct{}

func (hrMockResult) LastInsertId() (int64, error) { return 0, nil }
func (hrMockResult) RowsAffected() (int64, error) { return 1, nil }

func (m *hrAlertMockDB) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	m.queries = append(m.queries, q)
	switch {
	case strings.Contains(q, "FROM sentiment_entity_impact_history"):
		return &hrMockRows{
			cols: []string{"high_risk", "sentiment"},
			rows: m.prevHistoryRows,
		}, nil
	case strings.Contains(q, "c.verification_state='refuted'"):
		return &hrMockRows{
			cols: []string{"id", "cluster_id", "symbol", "market", "event_type", "sentiment", "surprise", "summary", "rep_title", "rep_source", "rep_url", "analysis_version", "verification_state", "alerted", "revoked"},
			rows: m.refutedRows,
		}, nil
	case strings.Contains(q, "IFNULL(i.salience"):
		if len(args) > 0 {
			if id, ok := args[0].Value.(int64); ok && m.metaRows != nil {
				if row, exists := m.metaRows[id]; exists {
					return &hrMockRows{
						cols: []string{"role", "salience", "confidence", "source_count", "verification_state"},
						rows: [][]driver.Value{row},
					}, nil
				}
			}
		}
		return &hrMockRows{
			cols: []string{"role", "salience", "confidence", "source_count", "verification_state"},
			rows: [][]driver.Value{{"direct", "primary", 0.9, int64(2), "confirmed"}},
		}, nil
	case strings.Contains(q, "FROM sentiment_entity_impact"):
		if strings.Contains(q, "i.revoked = 0") {
			if m.legacySchema {
				return nil, errors.New("Error 1054 (42S22): Unknown column 'i.revoked' in 'where clause'")
			}
			return &hrMockRows{
				cols: []string{"id", "cluster_id", "symbol", "market", "event_type", "sentiment", "surprise", "summary", "rep_title", "rep_source", "rep_url", "analysis_version"},
				rows: m.impactRows,
			}, nil
		}
		legacyRows := make([][]driver.Value, 0, len(m.impactRows))
		for _, r := range m.impactRows {
			legacyRows = append(legacyRows, r[:11])
		}
		return &hrMockRows{
			cols: []string{"id", "cluster_id", "symbol", "market", "event_type", "sentiment", "surprise", "summary", "rep_title", "rep_source", "rep_url"},
			rows: legacyRows,
		}, nil
	case strings.Contains(q, "FROM plat_feishu_subscription"):
		return &hrMockRows{
			cols: []string{"sub_id", "user_id", "personal_enabled", "group_enabled", "personal_webhook", "group_webhook"},
			rows: [][]driver.Value{{int64(1), int64(7), "1", "0", "https://feishu.test/hook", ""}},
		}, nil
	case strings.Contains(q, "FROM market_watchlist"):
		if m.missingWatchCol {
			return nil, errors.New("Error 1054 (42S22): Unknown column 'user_id' in 'where clause'")
		}
		return &hrMockRows{cols: []string{"market", "symbol"}, rows: m.watchlistRows}, nil
	default:
		return &hrMockRows{}, nil
	}
}

func (m *hrAlertMockDB) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	m.execs = append(m.execs, q)
	m.execArgs = append(m.execArgs, args)
	if m.legacySchema && strings.Contains(q, "alert_version") {
		return nil, errors.New("Error 1054 (42S22): Unknown column 'alert_version' in 'field list'")
	}
	return hrMockResult{}, nil
}

func TestPushHighRiskEventAlertsVersionedDBAndCrossMarketWatchlist(t *testing.T) {
	mock := &hrAlertMockDB{
		impactRows: [][]driver.Value{
			{int64(11), int64(101), "0700.HK", "HK", "earnings_miss", -0.8, -1.5, "盈利预警", "腾讯盈警", "hkex", "", int64(2)},
			{int64(12), int64(102), "0700", "US", "litigation", -0.7, -1.2, "美股同名代码", "美股诉讼", "reuters", "", int64(3)},
		},
		watchlistRows: [][]driver.Value{
			{"HK", "00700.HK"},
		},
	}
	db := sql.OpenDB(mock)
	defer db.Close()

	var sentCard map[string]interface{}
	sent, err := pushHighRiskEventAlertsWithSender(context.Background(), db, nil, func(_ context.Context, _ string, card map[string]interface{}) (bool, string) {
		sentCard = card
		return true, ""
	})
	if err != nil || sent != 1 {
		t.Fatalf("expected sent=1 err=nil, got sent=%d err=%v", sent, err)
	}
	// 确认查询带 i.revoked = 0 过滤且按 (market, symbol) 匹配自选股，不跨市场误命中 US/0700
	if len(mock.queries) == 0 || !strings.Contains(mock.queries[0], "AND i.revoked = 0") {
		t.Fatalf("expected revoked=0 filter in primary query: %v", mock.queries)
	}
	cardBody := sentCard["card"].(map[string]interface{})["elements"].([]map[string]interface{})[1]["text"].(map[string]interface{})["content"].(string)
	if !strings.Contains(cardBody, "**0700.HK/HK** `[自选命中]`") {
		t.Fatalf("expected HK 0700 to match HK watchlist via canonical symbol, body=%s", cardBody)
	}
	if strings.Contains(cardBody, "**0700/US** `[自选命中]`") {
		t.Fatalf("US 0700 must not falsely match HK watchlist, body=%s", cardBody)
	}
	// 确认回写按 analysis_version & revoked=0 条件更新 alert_version
	if len(mock.execs) != 2 || !strings.Contains(mock.execs[0], "alert_version=?") || !strings.Contains(mock.execs[0], "analysis_version=?") {
		t.Fatalf("expected version-fenced alert update, got %v", mock.execs)
	}
	if mock.execArgs[0][0].Value != int64(2) || mock.execArgs[1][0].Value != int64(3) {
		t.Fatalf("expected alert_version args 2 and 3, got %+v", mock.execArgs)
	}
}

func TestPushHighRiskEventAlertsLegacySchemaFallback(t *testing.T) {
	mock := &hrAlertMockDB{
		legacySchema: true,
		impactRows: [][]driver.Value{
			{int64(21), int64(201), "NVDA", "US", "regulatory_probe", -0.85, -1.7, "立案调查", "反垄断调查", "sec_edgar", "", int64(1)},
		},
		watchlistRows: [][]driver.Value{
			{"US", "NVDA"},
		},
	}
	db := sql.OpenDB(mock)
	defer db.Close()

	sent, err := pushHighRiskEventAlertsWithSender(context.Background(), db, nil, func(_ context.Context, _ string, _ map[string]interface{}) (bool, string) {
		return true, ""
	})
	if err != nil || sent != 1 {
		t.Fatalf("expected legacy fallback sent=1 err=nil, got sent=%d err=%v", sent, err)
	}
	if len(mock.execs) != 1 || strings.Contains(mock.execs[0], "alert_version") {
		t.Fatalf("expected legacy alerted=1 update without alert_version, got %v", mock.execs)
	}
}

func TestHighRiskThreeBreakagesAndWatchlistFailClosed(t *testing.T) {
	// 1. loadUserWatchlist must fail closed on missing column (no cross-user fallback)
	mockMissing := &hrAlertMockDB{missingWatchCol: true}
	dbMissing := sql.OpenDB(mockMissing)
	defer dbMissing.Close()
	if _, err := loadUserWatchlist(context.Background(), dbMissing, 7); err == nil {
		t.Fatal("expected fail-closed error when market_watchlist lacks user_id column")
	}
	if len(mockMissing.queries) != 1 {
		t.Fatalf("must not issue unscoped fallback query, queries=%v", mockMissing.queries)
	}

	// 2. loadPreviousRisk filters analysis_version < ? (no self-suppression)
	mockPrev := &hrAlertMockDB{
		prevHistoryRows: [][]driver.Value{{int64(0), -0.2}},
	}
	dbPrev := sql.OpenDB(mockPrev)
	defer dbPrev.Close()
	prevHigh, prevSent, found := loadPreviousRisk(context.Background(), dbPrev, HighRiskEventAlertItem{
		ClusterID: 9, Symbol: "AAPL", Market: "US", AnalysisVersion: 2,
	})
	if !found || prevHigh || prevSent != -0.2 {
		t.Fatalf("unexpected previous risk: high=%v sent=%v found=%v", prevHigh, prevSent, found)
	}
	if len(mockPrev.queries) == 0 || !strings.Contains(mockPrev.queries[0], "AND analysis_version < ?") {
		t.Fatalf("expected analysis_version < ? predicate, got %v", mockPrev.queries)
	}

	// 3. Standalone refuted clarification uses c.verification_state and sends green card + marks alerted=3
	mockRefuted := &hrAlertMockDB{
		refutedRows: [][]driver.Value{
			{int64(88), int64(501), "TSLA", "US", "litigation", -0.1, 0.0, "已辟谣", "官方澄清", "reuters", "", int64(2), "refuted", int64(1), int64(0)},
		},
		watchlistRows: [][]driver.Value{{"US", "TSLA"}},
	}
	dbRefuted := sql.OpenDB(mockRefuted)
	defer dbRefuted.Close()
	var greenCard map[string]interface{}
	sent, err := pushHighRiskEventAlertsWithSender(context.Background(), dbRefuted, nil, func(_ context.Context, _ string, card map[string]interface{}) (bool, string) {
		greenCard = card
		return true, ""
	})
	if err != nil || sent != 1 {
		t.Fatalf("expected standalone clarification sent=1 err=nil, got sent=%d err=%v", sent, err)
	}
	if greenCard == nil || greenCard["card"].(map[string]interface{})["header"].(map[string]interface{})["template"] != "green" {
		t.Fatalf("expected green clarification card, got %+v", greenCard)
	}
	sawRefutedSQL := false
	for _, q := range mockRefuted.queries {
		if strings.Contains(q, "c.verification_state='refuted'") {
			sawRefutedSQL = true
		}
		if strings.Contains(q, "i.verification_state") {
			t.Fatalf("must use c.verification_state instead of i.verification_state: %s", q)
		}
	}
	if !sawRefutedSQL {
		t.Fatalf("expected c.verification_state='refuted' query in %v", mockRefuted.queries)
	}
}
