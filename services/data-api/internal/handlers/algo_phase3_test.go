package handlers

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
)

type phase3ReviewState struct {
	mu        sync.Mutex
	execs     []string
	committed bool
}

var phase3ReviewStates = struct {
	sync.Mutex
	states map[string]*phase3ReviewState
}{states: map[string]*phase3ReviewState{}}

type phase3ReviewDriver struct{}
type phase3ReviewConn struct{ state *phase3ReviewState }
type phase3ReviewTx struct{ state *phase3ReviewState }
type phase3ReviewRows struct{ sent bool }
type phase3ReviewResult struct{}

func init() { sql.Register("phase3_review", phase3ReviewDriver{}) }
func (phase3ReviewDriver) Open(name string) (driver.Conn, error) {
	phase3ReviewStates.Lock()
	defer phase3ReviewStates.Unlock()
	return &phase3ReviewConn{state: phase3ReviewStates.states[name]}, nil
}
func (c *phase3ReviewConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *phase3ReviewConn) Close() error                        { return nil }
func (c *phase3ReviewConn) Begin() (driver.Tx, error)           { return &phase3ReviewTx{state: c.state}, nil }
func (c *phase3ReviewConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return c.Begin()
}
func (c *phase3ReviewConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if !strings.Contains(q, "FROM symbol_entity_graph_candidate") {
		return nil, errors.New("unexpected query: " + q)
	}
	return &phase3ReviewRows{}, nil
}
func (r *phase3ReviewRows) Columns() []string {
	return []string{"src_symbol", "src_market", "dst_symbol", "dst_market", "relation_type", "suggested_weight", "status"}
}
func (r *phase3ReviewRows) Close() error { return nil }
func (r *phase3ReviewRows) Next(dest []driver.Value) error {
	if r.sent {
		return io.EOF
	}
	r.sent = true
	copy(dest, []driver.Value{"NVDA", "US", "TSM", "US", "supply_chain", float64(.25), "pending"})
	return nil
}
func (c *phase3ReviewConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	c.state.execs = append(c.state.execs, q)
	return phase3ReviewResult{}, nil
}
func (phase3ReviewResult) LastInsertId() (int64, error) { return 0, nil }
func (phase3ReviewResult) RowsAffected() (int64, error) { return 1, nil }
func (tx *phase3ReviewTx) Commit() error {
	tx.state.mu.Lock()
	defer tx.state.mu.Unlock()
	tx.state.committed = true
	return nil
}
func (*phase3ReviewTx) Rollback() error { return nil }
func openPhase3ReviewDB(t *testing.T, state *phase3ReviewState) *sql.DB {
	t.Helper()
	name := t.Name()
	phase3ReviewStates.Lock()
	phase3ReviewStates.states[name] = state
	phase3ReviewStates.Unlock()
	db, err := sql.Open("phase3_review", name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		phase3ReviewStates.Lock()
		delete(phase3ReviewStates.states, name)
		phase3ReviewStates.Unlock()
	})
	return db
}

func TestAlgoSymbolSentimentPhase3AndFallback(t *testing.T) {
	calls := 0
	db := openAlgoStubDB(t, func(query string, args []driver.Value) algoStubResult {
		calls++
		if calls == 1 {
			if !strings.Contains(query, "absa_surprise") || !strings.Contains(query, "GROUP BY market") || len(args) != 3 || args[0] != "US" || args[1] != "US" || args[2] != int64(30) {
				t.Fatalf("unexpected extended list query: %s %#v", query, args)
			}
			return algoStubResult{err: &mysql.MySQLError{Number: 1054, Message: "Unknown column 'absa_surprise'"}}
		}
		if strings.Contains(query, "absa_surprise") {
			t.Fatalf("fallback retained extended columns: %s", query)
		}
		return algoStubResult{cols: []string{"symbol"}, rows: [][]driver.Value{{"AAPL"}}}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	rec := httptest.NewRecorder()
	srv.AlgoSymbolSentiment(rec, httptest.NewRequest(http.MethodGet, "/?market=us", nil))
	if rec.Code != http.StatusOK || calls != 2 {
		t.Fatalf("unexpected response: %d calls=%d", rec.Code, calls)
	}
}

func TestAlgoEventClustersPhase3Filters(t *testing.T) {
	db := openAlgoStubDB(t, func(query string, args []driver.Value) algoStubResult {
		if strings.Contains(query, "FROM sentiment_event_cluster") {
			if !strings.Contains(query, "entity_anchors_json") || !strings.Contains(query, "ei3.market=?") || !strings.Contains(query, "ei3.symbol=?") || !strings.Contains(query, "AND EXISTS (SELECT 1 FROM sentiment_entity_impact ei3") || len(args) != 7 {
				t.Fatalf("unexpected filtered cluster query: %s %#v", query, args)
			}
			return algoStubResult{cols: []string{"clusterId", "sourcesJson", "entityAnchorsJson"}, rows: [][]driver.Value{{int64(9), "[]", "[]"}}}
		}
		return algoStubResult{cols: []string{"clusterId"}}
	})
	rec := httptest.NewRecorder()
	(&Server{DB: store.NewWithSQL(db)}).AlgoEventClusters(rec, httptest.NewRequest(http.MethodGet, "/?market=us&symbol=aapl", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "\"entityAnchors\":[]") {
		t.Fatalf("unexpected result: %d %s", rec.Code, rec.Body.String())
	}
}

func TestAlgoPhase3MissingTablesAndReviewValidation(t *testing.T) {
	db := openAlgoStubDB(t, func(string, []driver.Value) algoStubResult {
		return algoStubResult{err: &mysql.MySQLError{Number: 1146, Message: "Table doesn't exist"}}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	for _, fn := range []func(http.ResponseWriter, *http.Request){srv.AlgoDebateAB, srv.AlgoEventCalibration, srv.AlgoEntityGraph, srv.AlgoEntityGraphCandidates} {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "\"data\":[]") {
			t.Fatalf("missing-table response: %d %s", rec.Code, rec.Body.String())
		}
	}
	for _, body := range []string{"{\"id\":0,\"action\":\"approve\"}", "{\"id\":1,\"action\":\"approve\",\"weight\":0}", "{\"id\":1,\"action\":\"reject\",\"weight\":1.1}", "{\"id\":1,\"action\":\"delete\"}"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		srv.AlgoReviewEntityGraphCandidate(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d", body, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	srv.AlgoReviewEntityGraphCandidate(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", rec.Code)
	}
}

func TestAlgoPhase3ReadHandlersDecodeResponses(t *testing.T) {
	checks := []struct {
		name, path string
		run        func(*Server, http.ResponseWriter, *http.Request)
		columns    []string
		values     []driver.Value
		want       string
	}{
		{"debate", "/?market=us&horizon=10", func(s *Server, w http.ResponseWriter, r *http.Request) { s.AlgoDebateAB(w, r) }, []string{"market", "horizon", "debateDegraded", "detailJson"}, []driver.Value{"US", int64(10), int64(1), "{\"sample\":2}"}, "\"debateDegraded\":true"},
		{"calibration", "/?market=hk&calibratedOnly=1", func(s *Server, w http.ResponseWriter, r *http.Request) { s.AlgoEventCalibration(w, r) }, []string{"market", "calibrated", "detailJson"}, []driver.Value{"HK", int64(1), "{\"weight\":0.5}"}, "\"calibrated\":true"},
		{"graph", "/?market=us&symbol=aapl&enabledOnly=1", func(s *Server, w http.ResponseWriter, r *http.Request) { s.AlgoEntityGraph(w, r) }, []string{"srcSymbol", "enabled", "source"}, []driver.Value{"AAPL", []byte("1"), "manual"}, "\"enabled\":true"},
		{"candidates", "/?status=pending&market=us&limit=500", func(s *Server, w http.ResponseWriter, r *http.Request) { s.AlgoEntityGraphCandidates(w, r) }, []string{"status", "evidenceJson"}, []driver.Value{"pending", "{\"sources\":[\"x\"]}"}, "\"evidence\":{\"sources\":[\"x\"]}"},
	}
	for _, tc := range checks {
		t.Run(tc.name, func(t *testing.T) {
			db := openAlgoStubDB(t, func(query string, args []driver.Value) algoStubResult {
				if tc.name == "debate" || tc.name == "calibration" {
					if !strings.Contains(query, "MAX(as_of)") || !strings.Contains(query, "GROUP BY") {
						t.Fatalf("query must select latest rows: %s", query)
					}
				}
				if tc.name == "graph" && strings.Contains(query, "IFNULL(source") {
					return algoStubResult{cols: tc.columns, rows: [][]driver.Value{tc.values}}
				}
				if tc.name == "candidates" && (len(args) != 6 || args[5] != int64(200)) {
					t.Fatalf("candidate limit/filter args: %#v", args)
				}
				return algoStubResult{cols: tc.columns, rows: [][]driver.Value{tc.values}}
			})
			rec := httptest.NewRecorder()
			tc.run(&Server{DB: store.NewWithSQL(db)}, rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("unexpected %s response: %d %s", tc.name, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestAlgoReviewRejectsOversizeBody(t *testing.T) {
	db := openAlgoStubDB(t, func(string, []driver.Value) algoStubResult { return algoStubResult{} })
	body := "{\"id\":1,\"action\":\"approve\",\"note\":\"" + strings.Repeat("x", 65<<10) + "\"}"
	rec := httptest.NewRecorder()
	(&Server{DB: store.NewWithSQL(db)}).AlgoReviewEntityGraphCandidate(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected oversized request rejection, got %d", rec.Code)
	}
}

func TestAlgoReviewApproveAndRejectTransactions(t *testing.T) {
	for _, tc := range []struct {
		action, body string
		wantExec     int
		wantSQL      string
	}{
		{"approve", "{\"id\":7,\"action\":\"approve\",\"weight\":0.4,\"note\":\"verified\"}", 3, "INSERT INTO symbol_entity_graph"},
		{"reject", "{\"id\":7,\"action\":\"reject\"}", 2, "UPDATE symbol_entity_graph SET enabled='0'"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			state := &phase3ReviewState{}
			db := openPhase3ReviewDB(t, state)
			srv := &Server{DB: store.NewWithSQL(db)}
			rec := httptest.NewRecorder()
			srv.AlgoReviewEntityGraphCandidate(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body)))
			if rec.Code != http.StatusOK {
				t.Fatalf("review failed: %d %s", rec.Code, rec.Body.String())
			}
			state.mu.Lock()
			defer state.mu.Unlock()
			if !state.committed || len(state.execs) != tc.wantExec {
				t.Fatalf("transaction state: committed=%v execs=%v", state.committed, state.execs)
			}
			if !strings.Contains(state.execs[len(state.execs)-1], tc.wantSQL) {
				t.Fatalf("missing expected SQL %q in %q", tc.wantSQL, state.execs[len(state.execs)-1])
			}
		})
	}
}

func TestStockPickLatestPhase3DebateAndPortfolioFields(t *testing.T) {
	db := openAlgoStubDB(t, func(query string, _ []driver.Value) algoStubResult {
		switch {
		case strings.Contains(query, "LEFT JOIN market_stock_pick_item"):
			return algoStubResult{cols: []string{"market", "trade_date", "symbol", "name", "recommendation", "pick_score"}}
		case strings.Contains(query, "FROM market_stock_pick_item"):
			return algoStubResult{cols: []string{"symbol", "market", "name", "rank_no", "price", "change_pct", "factor_score", "pick_score", "recommendation", "stance", "confidence", "summary", "indicator_review", "sentiment_review", "operation_advice", "risk_warning", "tags_json", "source", "factor_json", "rule_recommendation", "rule_stance", "ai_degraded", "pre_debate_recommendation", "debate_verdict", "debate_downgraded"}, rows: [][]driver.Value{{"AAPL", "US", nil, int64(1), nil, nil, nil, float64(90), "Buy", "hold", nil, nil, nil, nil, nil, nil, nil, "rule", "{\"retained\":true,\"turnoverRate\":0.2,\"retainedCount\":4,\"downsideVol20\":0.1,\"cvar95\":-0.2}", "", "", int64(0), "关注", "neutral", int64(1)}}}
		case strings.Contains(query, "FROM market_stock_pick WHERE") && strings.Contains(query, "ORDER BY trade_date DESC"):
			return algoStubResult{cols: []string{"pick_id", "trade_date", "market", "session_type", "slot", "status", "picked_count", "ai_count", "ai_calls", "duration_ms", "model_name", "message", "run_time", "update_time", "context_json"}, rows: [][]driver.Value{{int64(44), "2026-12-16", "US", "close", "close", "ok", int64(1), int64(0), nil, nil, nil, nil, nil, nil, nil}}}
		case strings.Contains(query, "FROM market_stock_pick WHERE"):
			return algoStubResult{cols: []string{"pick_id", "trade_date", "market", "session_type", "slot", "status", "picked_count", "ai_count", "ai_calls", "duration_ms", "model_name", "message", "run_time", "update_time", "context_json"}}
		default:
			return algoStubResult{cols: []string{"c"}}
		}
	})
	out, err := store.NewWithSQL(db).StockPickLatest(httptest.NewRequest(http.MethodGet, "/", nil).Context(), "US", "", "")
	if err != nil {
		t.Fatal(err)
	}
	items := out["items"].([]map[string]interface{})
	if len(items) != 1 {
		t.Fatalf("unexpected items: %#v", out)
	}
	item := items[0]
	if item["preDebateRecommendation"] != "关注" || item["debateVerdict"] != "neutral" || item["debateDowngraded"] != true {
		t.Fatalf("debate fields missing: %#v", item)
	}
	portfolio := item["portfolio"].(map[string]interface{})
	for _, key := range []string{"retained", "turnoverRate", "retainedCount", "downsideVol20", "cvar95"} {
		if _, ok := portfolio[key]; !ok {
			t.Errorf("portfolio missing %s: %#v", key, portfolio)
		}
	}
}
