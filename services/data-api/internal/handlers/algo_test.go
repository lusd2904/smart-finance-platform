package handlers

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
)

type algoStubCall struct {
	query string
	args  []driver.Value
}

type algoStubResult struct {
	cols []string
	rows [][]driver.Value
	err  error
}

type algoStubHandler func(query string, args []driver.Value) algoStubResult

var (
	algoStubMu       sync.Mutex
	algoStubHandlers = map[string]algoStubHandler{}
)

func init() {
	sql.Register("algo_stub", &algoStubDriver{})
}

type algoStubDriver struct{}

func (d *algoStubDriver) Open(name string) (driver.Conn, error) {
	algoStubMu.Lock()
	h := algoStubHandlers[name]
	algoStubMu.Unlock()
	return &algoStubConn{fn: h}, nil
}

type algoStubConn struct {
	fn algoStubHandler
}

func (c *algoStubConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *algoStubConn) Close() error                        { return nil }
func (c *algoStubConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }

func (c *algoStubConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	vals := make([]driver.Value, len(args))
	for i, a := range args {
		vals[i] = a.Value
	}
	res := c.fn(query, vals)
	if res.err != nil {
		return nil, res.err
	}
	return &algoStubRows{cols: res.cols, rows: res.rows}, nil
}

type algoStubRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *algoStubRows) Columns() []string { return r.cols }
func (r *algoStubRows) Close() error      { return nil }
func (r *algoStubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func openAlgoStubDB(t *testing.T, fn algoStubHandler) *sql.DB {
	t.Helper()
	name := t.Name()
	algoStubMu.Lock()
	algoStubHandlers[name] = fn
	algoStubMu.Unlock()
	t.Cleanup(func() {
		algoStubMu.Lock()
		delete(algoStubHandlers, name)
		algoStubMu.Unlock()
	})
	db, err := sql.Open("algo_stub", name)
	if err != nil {
		t.Fatalf("open algo_stub db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestAlgoSymbolSentimentIncludesExtendedP4Fields(t *testing.T) {
	var mu sync.Mutex
	var calls []algoStubCall
	db := openAlgoStubDB(t, func(query string, args []driver.Value) algoStubResult {
		mu.Lock()
		calls = append(calls, algoStubCall{query: query, args: args})
		mu.Unlock()
		return algoStubResult{
			cols: []string{
				"symbol", "market", "name", "score", "newsCount", "lastTitle", "asOf",
				"tsZscore", "csRank", "divergence", "absaScore", "eventCount", "dominantEvent", "propagatedScore",
			},
			rows: [][]driver.Value{
				{
					"NVDA", "US", "NVIDIA", 0.72, int64(14), "NVDA raises AI datacenter guidance", "2026-12-06",
					2.15, 0.88, -0.35, 0.78, int64(3), "guidance", 0.14,
				},
			},
		}
	})
	srv := &Server{DB: store.NewWithSQL(db)}

	// 1. 单标的查询
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/market/algo/symbol-sentiment?symbol=NVDA", nil)
	srv.AlgoSymbolSentiment(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		Code int                      `json:"code"`
		Data []map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if env.Code != 200 || len(env.Data) != 1 {
		t.Fatalf("unexpected envelope: %+v", env)
	}
	row := env.Data[0]
	for _, field := range []string{"tsZscore", "csRank", "divergence", "absaScore", "eventCount", "dominantEvent", "propagatedScore"} {
		if _, ok := row[field]; !ok {
			t.Fatalf("missing extended P4 field %q in %v", field, row)
		}
	}
	if row["dominantEvent"] != "guidance" {
		t.Fatalf("expected dominantEvent=guidance, got %v", row["dominantEvent"])
	}

	// 2. 榜单查询 + limit 上限裁剪
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/market/algo/symbol-sentiment?market=us&limit=500", nil)
	srv.AlgoSymbolSentiment(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 for list mode, got %d", rec2.Code)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("expected 2 SQL calls, got %d", len(calls))
	}
	if got := calls[1].args; len(got) != 3 || got[0] != "US" || got[1] != "US" || got[2] != int64(100) {
		t.Fatalf("unexpected list query args: %#v", got)
	}
}

func TestAlgoEventClustersSingleINQueryAndFilters(t *testing.T) {
	var mu sync.Mutex
	var calls []algoStubCall
	db := openAlgoStubDB(t, func(query string, args []driver.Value) algoStubResult {
		mu.Lock()
		calls = append(calls, algoStubCall{query: query, args: args})
		mu.Unlock()

		if strings.Contains(query, "FROM sentiment_event_cluster") {
			return algoStubResult{
				cols: []string{
					"clusterId", "fingerprint", "repNewsId", "repSource", "repTitle", "repUrl",
					"eventType", "novelty", "surprise", "sentiment", "horizonHours",
					"firstSeenAt", "lastSeenAt", "newsCount", "sourceCount", "sourcesJson",
					"cascadeVelocity", "absaStatus", "absaModel",
				},
				rows: [][]driver.Value{
					{
						int64(101), "fp-101", int64(9001), "sec_edgar", "8-K: Guidance Cut Notice", "https://sec.gov/8k",
						"guidance", 0.92, -0.78, -0.84, 72.0,
						"2026-12-06 10:00", "2026-12-06 12:30", int64(4), int64(2), `["sec_edgar","reuters"]`,
						2.5, "done", "deepseek-chat",
					},
					{
						int64(102), "fp-102", int64(9002), "hkex", "0700 AI Capex Plan", "https://hkexnews.hk/1",
						"product", 0.85, 0.45, 0.52, 48.0,
						"2026-12-06 09:00", "2026-12-06 11:00", int64(2), int64(1), `["hkex"]`,
						1.2, "done", "deepseek-chat",
					},
				},
			}
		}

		if strings.Contains(query, "FROM sentiment_entity_impact") {
			return algoStubResult{
				cols: []string{
					"clusterId", "symbol", "market", "role", "eventType",
					"sentiment", "surprise", "novelty", "horizonHours", "highRisk",
					"summary", "eventTime",
				},
				rows: [][]driver.Value{
					{
						int64(101), "AAPL", "US", "direct", "guidance",
						-0.84, -0.78, 0.92, 72.0, int64(1),
						"下调下季度毛利率与出货预期", "2026-12-06 12:30",
					},
					{
						int64(101), "002475", "CN", "supply_chain", "guidance",
						-0.50, -0.78, 0.92, 72.0, int64(0),
						"核心模组供应链短期承压", "2026-12-06 12:30",
					},
				},
			}
		}

		t.Fatalf("unexpected SQL query: %s", query)
		return algoStubResult{}
	})
	srv := &Server{DB: store.NewWithSQL(db)}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/market/algo/event-clusters?eventType=guidance&highRiskOnly=true&limit=999&hours=500", nil)
	srv.AlgoEventClusters(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}

	var env struct {
		Code int `json:"code"`
		Data []struct {
			ClusterID     int64                    `json:"clusterId"`
			EventType     string                   `json:"eventType"`
			Sources       []string                 `json:"sources"`
			HasHighRisk   bool                     `json:"hasHighRisk"`
			EntityImpacts []map[string]interface{} `json:"entityImpacts"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal clusters response: %v", err)
	}
	if env.Code != 200 || len(env.Data) != 2 {
		t.Fatalf("unexpected response data: %+v", env)
	}
	if !env.Data[0].HasHighRisk || len(env.Data[0].EntityImpacts) != 2 || len(env.Data[0].Sources) != 2 {
		t.Fatalf("unexpected cluster 0 enrichment: %+v", env.Data[0])
	}
	if env.Data[1].HasHighRisk || env.Data[1].EntityImpacts == nil || len(env.Data[1].EntityImpacts) != 0 {
		t.Fatalf("expected non-nil empty entityImpacts for cluster 1, got %+v", env.Data[1])
	}

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 {
		t.Fatalf("expected exactly 2 queries (cluster + single IN impacts), got %d", len(calls))
	}
	cArgs := calls[0].args
	if len(cArgs) != 5 || cArgs[0] != int64(168) || cArgs[1] != "guidance" || cArgs[2] != "guidance" || cArgs[3] != int64(1) || cArgs[4] != int64(100) {
		t.Fatalf("unexpected cluster query filter/clamp args: %#v", cArgs)
	}
	if !strings.Contains(calls[1].query, "WHERE cluster_id IN (?,?)") {
		t.Fatalf("expected batched IN query, got: %s", calls[1].query)
	}
	if len(calls[1].args) != 2 || calls[1].args[0] != int64(101) || calls[1].args[1] != int64(102) {
		t.Fatalf("unexpected IN args: %#v", calls[1].args)
	}
}

func TestAlgoEventClustersEmptyAndNilFallback(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	db := openAlgoStubDB(t, func(query string, args []driver.Value) algoStubResult {
		mu.Lock()
		calls++
		mu.Unlock()
		return algoStubResult{
			cols: []string{"clusterId"},
			rows: nil,
		}
	})
	srv := &Server{DB: store.NewWithSQL(db)}

	rec := httptest.NewRecorder()
	srv.AlgoEventClusters(rec, httptest.NewRequest(http.MethodGet, "/market/algo/event-clusters", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"data":[]`) {
		t.Fatalf("expected empty list response, got code=%d body=%s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	gotCalls := calls
	mu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("expected IN query to be skipped when 0 clusters returned, got %d calls", gotCalls)
	}

	nilSrv := &Server{}
	recNil := httptest.NewRecorder()
	nilSrv.AlgoEventClusters(recNil, httptest.NewRequest(http.MethodGet, "/market/algo/event-clusters", nil))
	if recNil.Code != http.StatusOK || !strings.Contains(recNil.Body.String(), `"data":[]`) {
		t.Fatalf("expected nil DB graceful fallback, got code=%d body=%s", recNil.Code, recNil.Body.String())
	}
}

func TestAlgoSentimentCorrFallsBackToBase7ColsOnUnknownColumn(t *testing.T) {
	calls := 0
	db := openAlgoStubDB(t, func(query string, args []driver.Value) algoStubResult {
		calls++
		if strings.Contains(query, "spearman_same") {
			return algoStubResult{err: &mysql.MySQLError{Number: 1054, Message: "Unknown column 'spearman_same' in 'field list'"}}
		}
		return algoStubResult{
			cols: []string{"market", "windowDays", "n", "corrSame", "corrNext", "hitNext", "updateTime"},
			rows: [][]driver.Value{
				{"US", int64(30), int64(22), 0.35, 0.21, 61.5, "2026-12-24 23:00"},
			},
		}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	rec := httptest.NewRecorder()
	srv.AlgoSentimentCorr(rec, httptest.NewRequest(http.MethodGet, "/market/algo/sentiment-corr?market=US", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		Degraded bool                     `json:"degraded"`
		Data     []map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if calls != 2 || !env.Degraded || len(env.Data) != 1 || env.Data[0]["market"] != "US" {
		t.Fatalf("expected degraded 7-col fallback with 1 real row, calls=%d env=%+v", calls, env)
	}
}
