package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
)

type pickP5TestConnector struct{ withMacro bool }

func (c *pickP5TestConnector) Connect(context.Context) (driver.Conn, error) {
	return &pickP5TestConn{c: c}, nil
}
func (*pickP5TestConnector) Driver() driver.Driver { return nil }

type pickP5TestConn struct{ c *pickP5TestConnector }

func (*pickP5TestConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (*pickP5TestConn) Close() error                        { return nil }
func (*pickP5TestConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c *pickP5TestConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "market_macro_event") {
		if !c.c.withMacro {
			return nil, errors.New("table doesn't exist")
		}
		return &stockPickP5Rows{cols: []string{"title"}, rows: [][]driver.Value{{"CPI"}}}, nil
	}
	if strings.Contains(q, "algo_symbol_sentiment") {
		return &stockPickP5Rows{cols: []string{"symbol", "sent_mom", "sent_acc", "disagreement"}, rows: [][]driver.Value{{"AAPL", 0.7, 0.4, 0.2}}}, nil
	}
	return nil, errors.New("table doesn't exist")
}

func TestPickP5SignalsAndMissingTableFallback(t *testing.T) {
	db := sql.OpenDB(&pickP5TestConnector{})
	defer db.Close()
	svc := &Service{db: db}
	signals := svc.pickP5LoadSignals(context.Background(), "US", []string{"AAPL"}, "2026-12-22")
	if got := signals["AAPL"]; got.SentMom != 0.7 || got.SentAcc != 0.4 || got.Disagreement != 0.2 {
		t.Fatalf("signal query did not load expected values: %+v", got)
	}
	events, scale := pickP5MacroDefense(context.Background(), db, "US", "2026-12-22")
	if len(events) != 0 || scale != 1 {
		t.Fatalf("missing macro table should degrade to inactive: %v %.2f", events, scale)
	}
}

func TestPickP5MLUncertaintyAndCILowerBound(t *testing.T) {
	base := pickMLPred{EnsembleScore: 90, CalibratedProb: 0.7}
	plain, weight, used := pickP5BlendScoreWithML("US", "neutral", 60, base, 0.05, true)
	if !used || weight <= 0 || plain <= 60 {
		t.Fatalf("expected valid baseline blend, got %.2f %.4f %v", plain, weight, used)
	}
	uncertain := base
	uncertain.HasUncertainty = true
	uncertain.PredUncertainty = 1
	reduced, reducedWeight, _ := pickP5BlendScoreWithML("US", "neutral", 60, uncertain, 0.05, true)
	if reducedWeight >= weight || reduced >= plain {
		t.Fatalf("uncertainty should reduce ML influence: base %.2f/%.4f reduced %.2f/%.4f", plain, weight, reduced, reducedWeight)
	}
	uncertain.HasCILow = true
	uncertain.PredCILow = 1
	withCI, _, _ := pickP5BlendScoreWithML("US", "neutral", 60, uncertain, 0.05, true)
	if withCI != reduced+1.5 {
		t.Fatalf("expected 1.5 CI lower-bound bonus, got %.2f vs %.2f", withCI, reduced)
	}
}

func TestPickP5MacroDefenseScale(t *testing.T) {
	db := sql.OpenDB(&pickP5TestConnector{withMacro: true})
	defer db.Close()
	events, scale := pickP5MacroDefense(context.Background(), db, "US", "2026-12-22")
	if len(events) != 1 || scale != 0.85 {
		t.Fatalf("expected high-impact macro defense, got %v %.2f", events, scale)
	}
}

func TestSanitizePickRowCitationsStripsSrcTags(t *testing.T) {
	row := map[string]interface{}{
		"summary":     "营收增长稳健 [src1][src2]，动能偏强 [SRC3]。",
		"riskWarning": "估值高位 [src4]",
		"metrics": map[string]interface{}{
			"debate": DebateResult{
				Verdict:      "谨慎关注 [src1]",
				JudgeSummary: "综合多空证据 [src1][src2]，控制仓位。",
				Bull: DebateRoleOutput{
					Thesis:    "业绩超预期 [src1]",
					KeyPoints: []string{"毛利率提升 [src2]", "现金流稳健 [src3]"},
				},
				Bear: DebateRoleOutput{
					Thesis: "短期估值偏高 [src1]",
				},
				Risk: DebateRoleOutput{
					Thesis: "宏观波动风险 [src2]",
				},
			},
		},
	}
	sanitizePickRowCitations(row)
	if strings.Contains(stringFrom(row["summary"]), "[src") || strings.Contains(stringFrom(row["riskWarning"]), "[src") {
		t.Fatalf("row text still contains [src] tags: %+v", row)
	}
	d := row["metrics"].(map[string]interface{})["debate"].(DebateResult)
	for _, txt := range []string{d.Verdict, d.JudgeSummary, d.Bull.Thesis, d.Bull.KeyPoints[0], d.Bear.Thesis, d.Risk.Thesis} {
		if strings.Contains(strings.ToLower(txt), "[src") {
			t.Fatalf("debate text still contains [src] tag: %q", txt)
		}
	}
}
