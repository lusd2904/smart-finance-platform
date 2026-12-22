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

type toolStubQuery struct {
	sql  string
	args []interface{}
}

type toolStubConnector struct {
	fn      func(query string, args []interface{}) (*toolStubRows, error)
	queries []toolStubQuery
}

func (c *toolStubConnector) Connect(context.Context) (driver.Conn, error) {
	return &toolStubConn{c: c}, nil
}
func (c *toolStubConnector) Driver() driver.Driver { return nil }

type toolStubConn struct{ c *toolStubConnector }

func (n *toolStubConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (n *toolStubConn) Close() error                        { return nil }
func (n *toolStubConn) Begin() (driver.Tx, error)           { return nil, nil }
func (n *toolStubConn) QueryContext(_ context.Context, query string, named []driver.NamedValue) (driver.Rows, error) {
	args := make([]interface{}, len(named))
	for i, nv := range named {
		args[i] = nv.Value
	}
	n.c.queries = append(n.c.queries, toolStubQuery{sql: query, args: args})
	if n.c.fn == nil {
		return &toolStubRows{}, nil
	}
	rows, err := n.c.fn(query, args)
	if err != nil {
		return nil, err
	}
	if rows == nil {
		return &toolStubRows{}, nil
	}
	return rows, nil
}

type toolStubRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *toolStubRows) Columns() []string { return r.cols }
func (r *toolStubRows) Close() error      { return nil }
func (r *toolStubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestNewToolUnavailableInputsFailClosed(t *testing.T) {
	if got := (&Store{}).ToolPickRankingLatest(context.Background(), "US", 30, 10); got["message"] == nil {
		t.Fatalf("expected graceful unavailable response, got %#v", got)
	}
	if got := (&Store{}).ToolResearchDebate(context.Background(), "AAPL", "US"); got["error"] == nil {
		t.Fatalf("expected unavailable response, got %#v", got)
	}
}

func TestInferToolMarket(t *testing.T) {
	cases := []struct{ symbol, market, want string }{{"AAPL", "", "US"}, {"0700.HK", "", "HK"}, {"1234", "", "HK"}, {"600519", "", "CN"}, {"830001.BJ", "", "CN"}, {"AAPL", "HK", "HK"}}
	for _, tc := range cases {
		if got := inferToolMarket(tc.symbol, tc.market); got != tc.want {
			t.Errorf("inferToolMarket(%q,%q)=%s want %s", tc.symbol, tc.market, got, tc.want)
		}
	}
}

func TestAdvancedToolsDegradeWithoutDatabase(t *testing.T) {
	st := &Store{}
	ctx := context.Background()
	if got := st.ToolEventClusters(ctx, "US", "", true, 24, 10); len(got["items"].([]map[string]interface{})) != 0 {
		t.Fatalf("expected empty legacy fallback, got %#v", got)
	}
	if got := st.ToolModelEvalFactorQC(ctx, "US"); got["modelEvaluations"] == nil || got["factorQC"] == nil {
		t.Fatalf("expected initialized fallback payload, got %#v", got)
	}
}

func TestToolFinancialsMarketIsolationAndLegacyFallback(t *testing.T) {
	// 1) 新 schema：research_company_rating 必须带 AND market=? 隔离，区分不同市场同码标的
	conn := &toolStubConnector{
		fn: func(query string, args []interface{}) (*toolStubRows, error) {
			if strings.Contains(query, "FROM research_company_financials") {
				return &toolStubRows{cols: []string{"p", "t", "y", "f", "r", "ry", "n", "ny", "o", "gm", "om", "ocf", "fcf", "ta", "tl", "te", "ea", "ee", "es", "src"}}, nil
			}
			if strings.Contains(query, "FROM research_company_rating") {
				if !strings.Contains(query, "WHERE symbol=? AND market=?") {
					t.Fatalf("expected market filter in query, got %s", query)
				}
				if args[1] == "HK" {
					return &toolStubRows{
						cols: []string{"rating", "total_score", "fwd_pe", "target_price", "target_upside", "conclusion"},
						rows: [][]driver.Value{{"BUY", 86.5, 18.2, 420.0, 21.3, "港股评级"}},
					}, nil
				}
				return &toolStubRows{cols: []string{"rating", "total_score", "fwd_pe", "target_price", "target_upside", "conclusion"}}, nil
			}
			return &toolStubRows{}, nil
		},
	}
	db := sql.OpenDB(conn)
	defer db.Close()
	st := &Store{db: db}

	us := st.ToolFinancials(context.Background(), "0700", "US")
	if us["researchRating"] != nil {
		t.Fatalf("US query must not read HK rating, got %#v", us["researchRating"])
	}
	hk := st.ToolFinancials(context.Background(), "0700", "HK")
	rMap, _ := hk["researchRating"].(map[string]interface{})
	if rMap == nil || rMap["rating"] != "BUY" || rMap["conclusion"] != "港股评级" {
		t.Fatalf("expected HK rating, got %#v", hk["researchRating"])
	}

	// 2) 旧表缺 market 列时捕获 Unknown column 并自动回退 WHERE symbol=?
	legacyConn := &toolStubConnector{
		fn: func(query string, _ []interface{}) (*toolStubRows, error) {
			if strings.Contains(query, "FROM research_company_financials") {
				return &toolStubRows{cols: []string{"p", "t", "y", "f", "r", "ry", "n", "ny", "o", "gm", "om", "ocf", "fcf", "ta", "tl", "te", "ea", "ee", "es", "src"}}, nil
			}
			if strings.Contains(query, "FROM research_company_rating") {
				if strings.Contains(query, "AND market=?") {
					return nil, errors.New("Error 1054 (42S22): Unknown column 'market' in 'where clause'")
				}
				return &toolStubRows{
					cols: []string{"rating", "total_score", "fwd_pe", "target_price", "target_upside", "conclusion"},
					rows: [][]driver.Value{{"HOLD", 71.0, nil, nil, nil, "旧表兼容"}},
				}, nil
			}
			return &toolStubRows{}, nil
		},
	}
	legacyDB := sql.OpenDB(legacyConn)
	defer legacyDB.Close()
	legacyRes := (&Store{db: legacyDB}).ToolFinancials(context.Background(), "AAPL", "US")
	lr, _ := legacyRes["researchRating"].(map[string]interface{})
	if lr == nil || lr["rating"] != "HOLD" || lr["conclusion"] != "旧表兼容" {
		t.Fatalf("expected legacy fallback rating, got %#v", legacyRes["researchRating"])
	}
}

func TestToolPickRankingLatestHandlesNullsAndAllMarkets(t *testing.T) {
	conn := &toolStubConnector{
		fn: func(query string, args []interface{}) (*toolStubRows, error) {
			if strings.Contains(query, "FROM market_stock_pick") && !strings.Contains(query, "market_stock_pick_item") {
				mkt, _ := args[0].(string)
				switch mkt {
				case "US":
					return &toolStubRows{
						cols: []string{"pick_id", "trade_date", "market", "status", "context_json"},
						rows: [][]driver.Value{{int64(101), "2026-12-13", "US", "ok", `{"run":{"regime":"bull","regimeLabel":"牛市顺风","regimeExposureMultiplier":1.0,"regimeVol20":14.2,"regimeReason":"低波上行"}}`}},
					}, nil
				case "HK":
					// context_json / status 为 NULL 时不能报错丢行
					return &toolStubRows{
						cols: []string{"pick_id", "trade_date", "market", "status", "context_json"},
						rows: [][]driver.Value{{int64(202), "2026-12-14", "HK", nil, nil}},
					}, nil
				default:
					return &toolStubRows{cols: []string{"pick_id", "trade_date", "market", "status", "context_json"}}, nil
				}
			}
			if strings.Contains(query, "FROM market_stock_pick_item") && strings.Contains(query, "WHERE pick_id=?") {
				// name / signal / recommendation / summary 允许为 NULL
				return &toolStubRows{
					cols: []string{"symbol", "name", "rank_no", "pick_score", "signal", "recommendation", "summary"},
					rows: [][]driver.Value{{"AAPL", nil, int64(1), 88.5, nil, nil, nil}},
				}, nil
			}
			if strings.Contains(query, "FROM market_stock_pick_item i") {
				if !strings.Contains(query, "COUNT(DISTINCT p.trade_date)") {
					t.Fatalf("ranking SQL must deduplicate by DISTINCT trade_date, got %s", query)
				}
				return &toolStubRows{
					cols: []string{"symbol", "market", "min_d", "max_d", "cnt", "max_score", "sig"},
					rows: [][]driver.Value{{"AAPL", "US", "2026-12-01", "2026-12-14", int64(4), 91.2, nil}},
				}, nil
			}
			return &toolStubRows{}, nil
		},
	}
	db := sql.OpenDB(conn)
	defer db.Close()
	out := (&Store{db: db}).ToolPickRankingLatest(context.Background(), "", 30, 10)

	byMkt, _ := out["latestByMarket"].([]map[string]interface{})
	if len(byMkt) != 2 {
		t.Fatalf("expected 2 markets in latestByMarket (US and HK), got %#v", out["latestByMarket"])
	}
	latest, _ := out["latest"].(map[string]interface{})
	if latest == nil || latest["market"] != "HK" || latest["tradeDate"] != "2026-12-14" {
		t.Fatalf("expected newest tradeDate HK run as latest, got %#v", out["latest"])
	}
	items, _ := byMkt[0]["items"].([]map[string]interface{})
	if len(items) != 1 || items[0]["symbol"] != "AAPL" || items[0]["pickScore"] != 88.5 {
		t.Fatalf("null pick item fields should still scan cleanly, got %#v", byMkt[0]["items"])
	}
	if byMkt[0]["regime"] != "bull" || byMkt[0]["regimeLabel"] != "牛市顺风" {
		t.Fatalf("expected parsed regime fields, got %#v", byMkt[0])
	}
	ranking, _ := out["ranking"].([]map[string]interface{})
	if len(ranking) != 1 || ranking[0]["recommendationCount"] != 4 || ranking[0]["firstRecommended"] != "2026-12-01" {
		t.Fatalf("unexpected ranking result: %#v", out["ranking"])
	}
}

func TestToolResearchDebateInfersMarketAndDecodesDebate(t *testing.T) {
	conn := &toolStubConnector{
		fn: func(query string, args []interface{}) (*toolStubRows, error) {
			if strings.Contains(query, "FROM research_company_rating_version") {
				if strings.Contains(query, "AND market=?") && args[0] == "00700.HK" && args[1] == "HK" {
					return &toolStubRows{
						cols: []string{"debate_json"},
						rows: [][]driver.Value{{`{"verdict":"BUY","bull":{"thesis":"游戏稳健"},"bear":{"risk":"估值波动"}}`}},
					}, nil
				}
				return &toolStubRows{cols: []string{"debate_json"}}, nil
			}
			if strings.Contains(query, "FROM research_company_rating") {
				if strings.Contains(query, "AND market=?") {
					return nil, errors.New("Error 1054 (42S22): Unknown column 'market' in 'where clause'")
				}
				if args[0] == "00700.HK" {
					return &toolStubRows{
						cols: []string{"rating", "total_score", "fwd_pe", "target_price", "target_upside", "conclusion"},
						rows: [][]driver.Value{{"BUY", 89.0, 16.5, 480.0, 25.0, "腾讯核心评级"}},
					}, nil
				}
				return &toolStubRows{cols: []string{"rating", "total_score", "fwd_pe", "target_price", "target_upside", "conclusion"}}, nil
			}
			return &toolStubRows{}, nil
		},
	}
	db := sql.OpenDB(conn)
	defer db.Close()
	// 传 0700.HK 且 market 为空，应自动推断 HK 并用 candidate 00700.HK 命中，且支持旧列降级
	out := (&Store{db: db}).ToolResearchDebate(context.Background(), "0700.HK", "")
	if out["market"] != "HK" {
		t.Fatalf("expected inferred market HK, got %#v", out["market"])
	}
	rating, _ := out["rating"].(map[string]interface{})
	if rating == nil || rating["rating"] != "BUY" || rating["conclusion"] != "腾讯核心评级" {
		t.Fatalf("expected candidate + legacy rating match, got %#v", out["rating"])
	}
	debate, _ := out["debate"].(map[string]interface{})
	if debate == nil || debate["verdict"] != "BUY" {
		t.Fatalf("expected decoded debate payload, got %#v", out["debate"])
	}
}
