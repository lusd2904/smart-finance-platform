package jobs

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

	"github.com/lusd2904/smart-finance-platform/services/klineread"
	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	mwcfg "github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/config"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/influx"
)

type stockPickP5Connector struct {
	runContextJSON string
	itemMetrics    []map[string]interface{}
}

func (c *stockPickP5Connector) Connect(context.Context) (driver.Conn, error) {
	return &stockPickP5Conn{c: c}, nil
}
func (c *stockPickP5Connector) Driver() driver.Driver { return nil }

type stockPickP5Conn struct {
	c *stockPickP5Connector
}

func (c *stockPickP5Conn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *stockPickP5Conn) Close() error                        { return nil }
func (c *stockPickP5Conn) Begin() (driver.Tx, error)           { return &stockPickP5Tx{}, nil }

type stockPickP5Tx struct{}

func (stockPickP5Tx) Commit() error   { return nil }
func (stockPickP5Tx) Rollback() error { return nil }

type stockPickP5Rows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *stockPickP5Rows) Columns() []string { return r.cols }
func (r *stockPickP5Rows) Close() error      { return nil }
func (r *stockPickP5Rows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func p5PickSymbols() []string {
	return []string{"AAPL", "MSFT", "NVDA", "GOOGL", "AMZN", "META", "TSLA", "JPM", "XOM", "UNH"}
}

func (c *stockPickP5Conn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	syms := p5PickSymbols()
	switch {
	case strings.Contains(q, "FROM market_heat_snapshot_meta"):
		return &stockPickP5Rows{
			cols: []string{"trade_date", "snap", "is_final", "heat_score", "summary_json"},
			rows: [][]driver.Value{{"2026-12-05", "2026-12-05 16:00:00", int64(1), 65.0, `{"indices":[{"name":"S&P 500","symbol":"^GSPC","last":5900,"changePct":0.6}],"sessionProgressPct":100}`}},
		}, nil
	case strings.Contains(q, "FROM sentiment_analysis"):
		return &stockPickP5Rows{
			cols: []string{"summary", "us_score", "hk_score", "a_score", "us_direction", "hk_direction", "a_direction", "us_reason", "hk_reason", "a_reason", "create_time", "model_name"},
			rows: [][]driver.Value{{"偏暖震荡", 2.0, 1.0, 1.0, "bull", "neutral", "neutral", "AI景气", "一般", "稳健", time.Now().UTC(), "mock"}},
		}, nil
	case strings.Contains(q, "SELECT pick_id FROM market_stock_pick"):
		return &stockPickP5Rows{cols: []string{"pick_id"}}, nil
	case strings.Contains(q, "FROM market_heat_snapshot"):
		var rows [][]driver.Value
		for i, sym := range syms {
			ind := "Tech"
			if i >= 7 {
				ind = "Finance"
			}
			rows = append(rows, []driver.Value{
				sym, sym + " Corp", ind, 150.0 + float64(i)*5, 148.0 + float64(i)*5,
				2_000_000.0, 0.8 + float64(i)*0.1, 1e11 * float64(i+1), 62.0 + float64(i),
			})
		}
		return &stockPickP5Rows{
			cols: []string{"symbol", "name", "industry", "last", "prev_close", "volume", "change_pct", "market_cap", "heat_score"},
			rows: rows,
		}, nil
	case strings.Contains(q, "FROM algo_symbol_sentiment") && strings.Contains(q, "ts_zscore"):
		var rows [][]driver.Value
		for i, sym := range syms {
			rows = append(rows, []driver.Value{sym, float64(10 + i*4), 1.4, 0.5, 0.2, 0.45, 0.12})
		}
		return &stockPickP5Rows{
			cols: []string{"symbol", "score", "ts_zscore", "cs_rank", "divergence", "absa_score", "propagated_score"},
			rows: rows,
		}, nil
	case strings.Contains(q, "FROM algo_symbol_sentiment"):
		var rows [][]driver.Value
		for i, sym := range syms {
			rows = append(rows, []driver.Value{sym, float64(10 + i*4)})
		}
		return &stockPickP5Rows{cols: []string{"symbol", "score"}, rows: rows}, nil
	case strings.Contains(q, "FROM quant_factor_qc"):
		return &stockPickP5Rows{
			cols: []string{"factor_key", "horizon", "ic_mean", "rolling_ic_mean", "fail_streak", "qc_status", "weight_mult", "status_reason", "payload_json"},
			rows: [][]driver.Value{
				{"fam_momentum", int64(5), -0.02, -0.015, int64(3), "pruned", 0.0, "连续3期失效", "{}"},
				{"fam_fundamental", int64(5), 0.05, 0.045, int64(0), "active", 1.15, "稳健", "{}"},
			},
		}, nil
	case strings.Contains(q, "FROM research_company_rating"):
		var rows [][]driver.Value
		for i, sym := range syms {
			rows = append(rows, []driver.Value{sym, 72.0 + float64(i), 60.0, 68.0, 65.0, 70.0, 18.0, 120.0})
		}
		return &stockPickP5Rows{
			cols: []string{"symbol", "total_score", "score_valuation", "score_growth", "score_financial", "score_moat", "target_upside", "market_cap_b"},
			rows: rows,
		}, nil
	case strings.Contains(q, "FROM algo_heat_anomaly"):
		var rows [][]driver.Value
		for i, sym := range syms {
			rows = append(rows, []driver.Value{sym, 35.0 + float64(i*2), 1.8})
		}
		return &stockPickP5Rows{cols: []string{"symbol", "score", "turnover_z"}, rows: rows}, nil
	case strings.Contains(q, "FROM market_symbol_industry"):
		return &stockPickP5Rows{cols: []string{"symbol", "industry"}}, nil
	case strings.Contains(q, "FROM algo_model_versions"):
		return &stockPickP5Rows{cols: []string{"id", "version", "params"}}, nil
	case strings.Contains(q, "FROM algo_news_event"):
		return &stockPickP5Rows{cols: []string{"symbol", "r"}}, nil
	case strings.Contains(q, "FROM market_stock_pick_item") || strings.Contains(q, "FROM stock_news") || strings.Contains(q, "FROM sentiment_news"):
		return &stockPickP5Rows{cols: []string{"id"}}, nil
	default:
		return &stockPickP5Rows{}, nil
	}
}

func (c *stockPickP5Conn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(q, "INSERT INTO market_stock_pick ") {
		for _, a := range args {
			if s, ok := a.Value.(string); ok && strings.Contains(s, `"scoringMode"`) {
				c.c.runContextJSON = s
			}
		}
		return clusterInsertResult{id: 99, rows: 1}, nil
	}
	if strings.Contains(q, "INSERT INTO market_stock_pick_item") {
		if len(args) >= 21 {
			if fj, ok := args[20].Value.(string); ok && fj != "" {
				var m map[string]interface{}
				if json.Unmarshal([]byte(fj), &m) == nil {
					c.c.itemMetrics = append(c.c.itemMetrics, m)
				}
			}
		}
	}
	return clusterInsertResult{id: 1, rows: 1}, nil
}

func buildP5MemKlines() *klineread.MemStore {
	mem := klineread.NewMemStore()
	base := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	for sIdx, sym := range p5PickSymbols() {
		price := 100.0 + float64(sIdx)*5
		for d := 0; d < 75; d++ {
			dt := base.AddDate(0, 0, d).Format("2006-01-02")
			o := price
			c := price * (1.0 + 0.002*float64((sIdx%4)+1))
			mem.UpsertDaily(klineread.DailyRow{
				Symbol: sym, Market: "US", TradeDate: dt,
				Open: o, High: c * 1.01, Low: o * 0.99, Close: c, Volume: 1_500_000 + float64(sIdx*50_000),
			})
			price = c
		}
	}
	return mem
}

func TestRunStockPickP5CrossSectionNeutralAndQCPruning(t *testing.T) {
	pickModelMu.Lock()
	pickModelCache = map[string]pickModelEntry{}
	pickModelMu.Unlock()

	conn := &stockPickP5Connector{}
	db := sql.OpenDB(conn)
	defer db.Close()

	svc := &Service{
		db:     db,
		cfg:    mwcfg.Config{},
		influx: influx.NewReaderWithStore(buildP5MemKlines()),
	}

	res, err := svc.RunStockPick(context.Background(), map[string]interface{}{
		"market":    "US",
		"session":   "close",
		"tradeDate": "2026-12-05",
		"useAi":     false,
	})
	if err != nil {
		t.Fatalf("RunStockPick failed: %v", err)
	}
	if intFrom(res["picked"]) == 0 || len(conn.itemMetrics) == 0 {
		t.Fatalf("expected non-empty picked rows, res=%+v metricsLen=%d", res, len(conn.itemMetrics))
	}

	var ctxPayload struct {
		Run map[string]interface{} `json:"run"`
	}
	if err := json.Unmarshal([]byte(conn.runContextJSON), &ctxPayload); err != nil {
		t.Fatalf("unmarshal runContextJSON: %v body=%s", err, conn.runContextJSON)
	}
	if ctxPayload.Run["scoringMode"] != factor.ModeCSNeutralV1 || ctxPayload.Run["neutralized"] != true {
		t.Fatalf("expected cs_neutral_v1 & neutralized=true in run metadata, got %+v", ctxPayload.Run)
	}
	if pruned, ok := ctxPayload.Run["prunedFactors"].([]interface{}); !ok || len(pruned) != 1 || pruned[0] != "momentum" {
		t.Fatalf("expected prunedFactors=[momentum], got %v", ctxPayload.Run["prunedFactors"])
	}

	m0 := conn.itemMetrics[0]
	for _, key := range []string{"fundamentalScore", "absaSentimentScore", "sectorFlowScore", "legacyFactorScore", "csZScore", "csPercentile"} {
		if _, ok := m0[key]; !ok {
			t.Fatalf("missing P5 multi-source/neutral metric %q in persisted factor_json: %+v", key, m0)
		}
	}
	if m0["neutralized"] != true || m0["scoringMode"] != factor.ModeCSNeutralV1 {
		t.Fatalf("unexpected persisted item scoring metadata: %+v", m0)
	}
}

func TestRunStockPickP5LegacyModeOverride(t *testing.T) {
	pickModelMu.Lock()
	pickModelCache = map[string]pickModelEntry{}
	pickModelMu.Unlock()

	conn := &stockPickP5Connector{}
	db := sql.OpenDB(conn)
	defer db.Close()

	svc := &Service{
		db:     db,
		cfg:    mwcfg.Config{},
		influx: influx.NewReaderWithStore(buildP5MemKlines()),
	}

	_, err := svc.RunStockPick(context.Background(), map[string]interface{}{
		"market":      "US",
		"session":     "close",
		"tradeDate":   "2026-12-05",
		"useAi":       false,
		"scoringMode": "legacy",
	})
	if err != nil {
		t.Fatalf("RunStockPick legacy override failed: %v", err)
	}
	if len(conn.itemMetrics) == 0 {
		t.Fatal("expected picked items in legacy mode")
	}
	m0 := conn.itemMetrics[0]
	if m0["scoringMode"] != factor.ModeLegacy || m0["neutralized"] != false {
		t.Fatalf("expected legacy scoringMode & neutralized=false, got %+v", m0)
	}
}
