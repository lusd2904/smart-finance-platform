package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"math"
	"strings"
	"testing"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/influx"
)

// p12Connector 复用既有行情 fixture，并允许逐条模拟 DB 查询/写入故障。
type p12Connector struct {
	base  stockPickP5Connector
	query func(string, []driver.NamedValue) (driver.Rows, error, bool)
	exec  func(string, []driver.NamedValue)
}

func (c *p12Connector) Connect(context.Context) (driver.Conn, error) { return &p12Conn{c}, nil }
func (*p12Connector) Driver() driver.Driver                          { return nil }

type p12Conn struct{ c *p12Connector }

func (*p12Conn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (*p12Conn) Close() error                        { return nil }
func (*p12Conn) Begin() (driver.Tx, error)           { return &stockPickP5Tx{}, nil }
func (c *p12Conn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if c.c.query != nil {
		if rows, err, handled := c.c.query(q, args); handled {
			return rows, err
		}
	}
	return (&stockPickP5Conn{c: &c.c.base}).QueryContext(ctx, q, args)
}
func (c *p12Conn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if c.c.exec != nil {
		c.c.exec(q, args)
	}
	return (&stockPickP5Conn{c: &c.c.base}).ExecContext(ctx, q, args)
}

func TestStockPickSymbolNewsDBErrorsFailClosed(t *testing.T) {
	for _, table := range []string{"algo_symbol_sentiment", "algo_news_event"} {
		for _, tc := range []struct {
			name        string
			err         error
			wantFailure bool
		}{
			{"database unavailable", errors.New("database unavailable"), true},
			{"missing mysql table", errors.New("Error 1146: table doesn't exist"), false},
			{"missing sqlite table", errors.New("no such table: news"), false},
			{"no news", nil, false},
		} {
			t.Run(table+"/"+tc.name, func(t *testing.T) {
				failed := false
				conn := &p12Connector{query: func(q string, _ []driver.NamedValue) (driver.Rows, error, bool) {
					if strings.Contains(q, "FROM "+table) {
						if tc.err != nil {
							return nil, tc.err, true
						}
						return &stockPickP5Rows{cols: []string{"symbol", "value"}}, nil, true
					}
					return nil, nil, false
				}, exec: func(q string, args []driver.NamedValue) {
					if strings.Contains(q, "UPDATE market_stock_pick SET status=?") && len(args) > 0 && args[0].Value == "failed" {
						failed = true
					}
				}}
				db := sql.OpenDB(conn)
				defer db.Close()
				svc := &Service{db: db, influx: influx.NewReaderWithStore(buildP5MemKlines())}
				_, err := svc.runStockPickMarket(context.Background(), pickSpec{Market: "US", TradeDate: "2026-12-05", Session: "close"})
				if tc.wantFailure {
					if !errors.Is(err, tc.err) || !failed {
						t.Fatalf("must return DB error and mark failed, err=%v failed=%v", err, failed)
					}
				} else if err != nil || failed {
					t.Fatalf("missing table/empty news must pass: err=%v failed=%v", err, failed)
				}
			})
		}
	}
}

func TestStockPickMLPoolRequiresGatePassed(t *testing.T) {
	for _, tc := range []struct {
		name, asOf, psi   string
		gate              int64
		present, wantPool bool
	}{
		{"passed", "2026-12-05", "ok", 1, true, true},
		{"failed", "2026-12-05", "ok", 0, true, false},
		{"drift", "2026-12-05", "drift", 1, true, false},
		{"stale", "2026-10-01", "ok", 1, true, false},
		{"missing", "", "ok", 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			poolQueries := 0
			conn := &p12Connector{query: func(q string, _ []driver.NamedValue) (driver.Rows, error, bool) {
				if strings.Contains(q, "FROM algo_ml_model_eval") {
					rows := &stockPickP5Rows{cols: []string{"as_of", "psi_status", "gate_passed", "gate_reason", "dsr", "rank_ic_mean"}}
					if tc.present {
						rows.rows = [][]driver.Value{{tc.asOf, tc.psi, tc.gate, "test", .8, .05}}
					}
					return rows, nil, true
				}
				if strings.Contains(q, "SELECT ranked.symbol") {
					poolQueries++
					return &stockPickP5Rows{cols: []string{"symbol", "name"}, rows: [][]driver.Value{{"MLONLY", "ML only"}}}, nil, true
				}
				return nil, nil, false
			}}
			db := sql.OpenDB(conn)
			defer db.Close()
			svc := &Service{db: db, influx: influx.NewReaderWithStore(buildP5MemKlines())}
			if _, err := svc.runStockPickMarket(context.Background(), pickSpec{Market: "US", TradeDate: "2026-12-05", Session: "close"}); err != nil {
				t.Fatal(err)
			}
			if (poolQueries > 0) != tc.wantPool {
				t.Fatalf("pool queries=%d wantPool=%v", poolQueries, tc.wantPool)
			}
		})
	}
}

func TestSelectPortfolioPicksExcludesBlockedCandidates(t *testing.T) {
	rows := []map[string]interface{}{
		{"symbol": "BAD", "market": "US", "pickScore": 99.0, "signal": "BUY", "recommendation": "回避", "sentimentBlocked": true, "metrics": map[string]interface{}{}},
		{"symbol": "GOOD", "market": "US", "pickScore": 80.0, "signal": "BUY", "recommendation": "买入", "metrics": map[string]interface{}{}},
	}
	picked, _ := selectPortfolioPicks(rows, nil, "2026-12-14", 10, 1, factor.RegimeState{})
	if len(picked) != 1 || stringFrom(picked[0]["symbol"]) != "GOOD" {
		t.Fatalf("blocked candidate entered portfolio: %+v", picked)
	}
}

func TestBlendPickScoreWithMLV2GateAndResonance(t *testing.T) {
	if got, _, used := blendPickScoreWithMLV2(70, 90, 95, .8, .8, true, true, false); used || got != 70 {
		t.Fatalf("failed gate must return rules only, got %.2f used=%v", got, used)
	}
	got, w, used := blendPickScoreWithMLV2(70, 90, 95, .8, .8, true, true, true)
	if !used || w < .20 || w > .42 || got <= 70 {
		t.Fatalf("expected dynamic resonant blend, score=%.2f weight=%.2f used=%v", got, w, used)
	}
}

func TestPickTieringRegimeCapsBuys(t *testing.T) {
	rows := make([]map[string]interface{}, 10)
	for i := range rows {
		rows[i] = map[string]interface{}{"pickScore": 95.0 - float64(i), "recommendation": "关注", "source": "rule"}
	}
	applyPickTieringWithRegime(rows, 50, "neutral")
	buys := 0
	for _, r := range rows {
		if stringFrom(r["recommendation"]) == "买入" {
			buys++
		}
	}
	if buys > 2 {
		t.Fatalf("neutral regime buy cap exceeded: %d", buys)
	}
}

func TestBlendPickScoreWithMLV2ScaleAndTenDayFallback(t *testing.T) {
	got, weight, used := blendPickScoreWithMLV2(50, 90, 70, .12, .8, true, true, true)
	if !used || math.Abs(weight-.396) > .00011 {
		t.Fatalf("unexpected ML weight %.4f used=%v", weight, used)
	}
	want := math.Round(((1-weight)*50+weight*(.65*90+.35*70+2))*100) / 100
	if got != want {
		t.Fatalf("score %.2f want %.2f", got, want)
	}
	fallback, _, used := blendPickScoreWithMLV2(50, 90, 0, .12, .8, true, false, true)
	if !used || fallback <= 50 {
		t.Fatalf("invalid 10d prediction should fall back to 5d, got %.2f used=%v", fallback, used)
	}
	if got, w, used := blendPickScoreWithMLV2(50, 90, 90, .12, .8, true, false, false); used || got != 50 || w != 0 {
		t.Fatalf("closed gate must be rules-only, got %.2f weight %.2f used=%v", got, w, used)
	}
}

func TestPickTieringAvoidsUnjustifiedBottomDowngradeAndKeepsDebate(t *testing.T) {
	rows := []map[string]interface{}{
		{"pickScore": 95.0, "recommendation": "关注", "metrics": map[string]interface{}{}},
		{"pickScore": 94.0, "recommendation": "关注", "metrics": map[string]interface{}{}},
		{"pickScore": 93.0, "recommendation": "关注", "metrics": map[string]interface{}{}},
		{"pickScore": 92.0, "recommendation": "关注", "metrics": map[string]interface{}{}},
		{"pickScore": 91.0, "recommendation": "关注", "metrics": map[string]interface{}{}},
	}
	applyPickTieringWithRegime(rows, 80, "neutral")
	if stringFrom(rows[len(rows)-1]["recommendation"]) == "观望" {
		t.Fatal("high, concentrated scores must not be downgraded only for bottom rank")
	}
	locked := map[string]interface{}{"pickScore": 99.0, "recommendation": "关注", "metrics": map[string]interface{}{"debateDowngraded": true}}
	rows = append(rows, locked)
	applyPickTieringWithRegime(rows, 80, "bull")
	if stringFrom(locked["recommendation"]) != "关注" {
		t.Fatalf("tiering must preserve debate downgrade: %+v", locked)
	}
}

func TestPickTieringPreservesAIBearishStance(t *testing.T) {
	row := map[string]interface{}{"pickScore": 99.0, "recommendation": "关注", "stance": "偏空", "source": "ai"}
	rows := []map[string]interface{}{row, {"pickScore": 95.0, "recommendation": "关注", "source": "rule"}}
	applyPickTiering(rows, 50)
	if stringFrom(row["recommendation"]) != "关注" || stringFrom(row["stance"]) != "偏空" {
		t.Fatalf("legacy tiering overwrote AI bearish stance: %+v", row)
	}
	applyPickTieringWithRegime(rows, 50, "bull")
	if stringFrom(row["recommendation"]) != "关注" || stringFrom(row["stance"]) != "偏空" {
		t.Fatalf("regime tiering overwrote AI bearish stance: %+v", row)
	}
}

func TestRescalePickWeightsOnlyRedistributesAfterDowngrade(t *testing.T) {
	rows := []map[string]interface{}{
		{"recommendation": "买入", "metrics": map[string]interface{}{"targetWeight": .4}},
		{"recommendation": "关注", "metrics": map[string]interface{}{"targetWeight": .6}},
	}
	rescalePickWeights(rows, .5)
	if floatFrom(rows[0]["metrics"].(map[string]interface{})["targetWeight"]) != .4 || floatFrom(rows[1]["metrics"].(map[string]interface{})["targetWeight"]) != .6 {
		t.Fatal("weights must remain unchanged when no row was downgraded")
	}
	rows = append(rows, map[string]interface{}{"recommendation": "观望", "metrics": map[string]interface{}{"targetWeight": .2}})
	rescalePickWeights(rows, .5)
	w0 := floatFrom(rows[0]["metrics"].(map[string]interface{})["targetWeight"])
	w1 := floatFrom(rows[1]["metrics"].(map[string]interface{})["targetWeight"])
	w2 := floatFrom(rows[2]["metrics"].(map[string]interface{})["targetWeight"])
	if math.Abs(w0+w1-.5) > .0001 || w2 != 0 {
		t.Fatalf("weights should redistribute only after downgrade: %.4f %.4f %.4f", w0, w1, w2)
	}
}
