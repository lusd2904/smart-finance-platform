package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"testing"

	mwcfg "github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/config"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/influx"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
)

type roundTripFuncP6 func(*http.Request) (*http.Response, error)

func (f roundTripFuncP6) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type p6InsertedItem struct {
	Symbol     string
	PickScore  float64
	Reco       string
	Stance     string
	Summary    string
	RiskWarn   string
	Source     string
	RuleReco   string
	RuleStance string
	AIDegraded int64
	Metrics    map[string]interface{}
}

type stockPickP6Connector struct {
	base              stockPickP5Connector
	gatePassed        int64
	psiStatus         string
	aiDegraded        int64
	degradeReason     string
	rolloutMode       string
	provideAIModel    bool
	boostPositiveRule bool
	insertedItems     []p6InsertedItem
	runContextJSON    string
}

func (c *stockPickP6Connector) Connect(context.Context) (driver.Conn, error) {
	return &stockPickP6Conn{c: c}, nil
}
func (c *stockPickP6Connector) Driver() driver.Driver { return nil }

type stockPickP6Conn struct {
	c *stockPickP6Connector
}

func (c *stockPickP6Conn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (c *stockPickP6Conn) Close() error                        { return nil }
func (c *stockPickP6Conn) Begin() (driver.Tx, error)           { return &stockPickP5Tx{}, nil }

func (c *stockPickP6Conn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	switch {
	case strings.Contains(q, "FROM algo_feature_rollout_config"):
		if c.c.rolloutMode == "" {
			return &stockPickP5Rows{cols: []string{"mode"}}, nil
		}
		return &stockPickP5Rows{cols: []string{"mode"}, rows: [][]driver.Value{{c.c.rolloutMode}}}, nil
	case strings.Contains(q, "FROM algo_ml_model_eval"):
		psi := c.c.psiStatus
		if psi == "" {
			psi = "ok"
		}
		return &stockPickP5Rows{
			cols: []string{"as_of", "psi_status", "gate_passed", "gate_reason", "dsr", "rank_ic_mean"},
			rows: [][]driver.Value{{"2026-12-05", psi, c.c.gatePassed, "test-gate", 0.85, 0.045}},
		}, nil
	case strings.Contains(q, "FROM algo_ml_prediction"):
		var rows [][]driver.Value
		for i, sym := range p5PickSymbols() {
			rows = append(rows, []driver.Value{
				sym, "2026-12-05", "p6-v1",
				82.0 + float64(i), 86.0 + float64(i), 85.0 + float64(i),
				2.3 + float64(i)*0.1, 0.68, "platt", "ok",
			})
		}
		return &stockPickP5Rows{
			cols: []string{"symbol", "trade_date", "model_version", "ridge_score", "lgbm_score", "ensemble_score", "pred_excess_pct", "calibrated_prob", "calibration_method", "psi_status"},
			rows: rows,
		}, nil
	case strings.Contains(q, "FROM algo_ai_ab_attribution"):
		return &stockPickP5Rows{
			cols: []string{"ai_degraded", "delta_alpha", "t_stat", "sample_picks", "degrade_reason"},
			rows: [][]driver.Value{{c.c.aiDegraded, -1.25, -2.4, int64(25), c.c.degradeReason}},
		}, nil
	case strings.Contains(q, "FROM ai_models"):
		if !c.c.provideAIModel {
			return &stockPickP5Rows{cols: []string{"model_id", "base_url", "api_key", "model_code", "temperature", "scope"}}, nil
		}
		return &stockPickP5Rows{
			cols: []string{"model_id", "base_url", "api_key", "model_code", "temperature", "scope"},
			rows: [][]driver.Value{{int64(1), "https://mock.local/v1", "sk-test", "mock-gpt", 0.2, "all"}},
		}, nil
	case c.c.boostPositiveRule && strings.Contains(q, "FROM research_company_rating"):
		var rows [][]driver.Value
		for i, sym := range p5PickSymbols() {
			if sym == "UNH" || sym == "META" {
				rows = append(rows, []driver.Value{sym, 94.0, 88.0, 90.0, 88.0, 90.0, 38.0, 120.0})
			} else {
				rows = append(rows, []driver.Value{sym, 48.0 + float64(i), 45.0, 45.0, 45.0, 45.0, -5.0, 120.0})
			}
		}
		return &stockPickP5Rows{
			cols: []string{"symbol", "total_score", "score_valuation", "score_growth", "score_financial", "score_moat", "target_upside", "market_cap_b"},
			rows: rows,
		}, nil
	case c.c.boostPositiveRule && strings.Contains(q, "FROM algo_symbol_sentiment") && strings.Contains(q, "ts_zscore"):
		var rows [][]driver.Value
		for _, sym := range p5PickSymbols() {
			if sym == "UNH" || sym == "META" {
				rows = append(rows, []driver.Value{sym, 85.0, 2.4, 0.95, 0.0, 0.88, 0.45})
			} else {
				rows = append(rows, []driver.Value{sym, 15.0, -0.5, 0.3, 0.4, 0.1, 0.0})
			}
		}
		return &stockPickP5Rows{
			cols: []string{"symbol", "score", "ts_zscore", "cs_rank", "divergence", "absa_score", "propagated_score"},
			rows: rows,
		}, nil
	case c.c.boostPositiveRule && strings.Contains(q, "FROM algo_symbol_sentiment"):
		var rows [][]driver.Value
		for _, sym := range p5PickSymbols() {
			if sym == "UNH" || sym == "META" {
				rows = append(rows, []driver.Value{sym, 85.0})
			} else {
				rows = append(rows, []driver.Value{sym, 15.0})
			}
		}
		return &stockPickP5Rows{cols: []string{"symbol", "score"}, rows: rows}, nil
	default:
		baseConn := &stockPickP5Conn{c: &c.c.base}
		return baseConn.QueryContext(ctx, q, args)
	}
}

func TestRunStockPickP6RolloutShadowAndLegacy(t *testing.T) {
	for _, mode := range []string{"shadow", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			pickModelMu.Lock()
			pickModelCache = map[string]pickModelEntry{}
			pickModelMu.Unlock()
			conn := &stockPickP6Connector{gatePassed: 1, psiStatus: "ok", rolloutMode: mode}
			db := sql.OpenDB(conn)
			defer db.Close()
			svc := &Service{db: db, cfg: mwcfg.Config{}, influx: influx.NewReaderWithStore(buildP5MemKlines())}
			_, err := svc.RunStockPick(context.Background(), map[string]interface{}{"market": "US", "session": "close", "tradeDate": "2026-12-05", "useAi": false})
			if err != nil {
				t.Fatalf("RunStockPick failed: %v", err)
			}
			if len(conn.insertedItems) == 0 {
				t.Fatal("expected rows")
			}
			for _, it := range conn.insertedItems {
				if mode == "shadow" {
					if it.Metrics["shadowMlPickScore"] == nil || it.Metrics["shadowMlDelta"] == nil {
						t.Fatalf("shadow metrics missing: %+v", it.Metrics)
					}
					if it.Metrics["mlUsed"] != false || math.Abs(it.PickScore-floatFrom(it.Metrics["rulePickScore"])) > 0.02 {
						t.Fatalf("shadow changed visible score: %+v", it.Metrics)
					}
				} else if it.Metrics["mlUsed"] != false || math.Abs(it.PickScore-floatFrom(it.Metrics["rulePickScore"])) > 0.02 {
					t.Fatalf("legacy should disable ML blending: %+v", it.Metrics)
				}
			}
		})
	}
}

func (c *stockPickP6Conn) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(q, "INSERT INTO market_stock_pick ") {
		for _, a := range args {
			if s, ok := a.Value.(string); ok && strings.Contains(s, `"mlGatePassed"`) {
				c.c.runContextJSON = s
			}
		}
		return clusterInsertResult{id: 101, rows: 1}, nil
	}
	if strings.Contains(q, "UPDATE market_stock_pick SET") {
		for _, a := range args {
			if s, ok := a.Value.(string); ok && strings.Contains(s, `"mlGatePassed"`) {
				c.c.runContextJSON = s
			}
		}
		return clusterInsertResult{id: 101, rows: 1}, nil
	}
	if strings.Contains(q, "INSERT INTO market_stock_pick_item") && len(args) >= 25 {
		it := p6InsertedItem{
			Symbol:     fmt.Sprint(args[2].Value),
			PickScore:  floatFrom(args[8].Value),
			Reco:       fmt.Sprint(args[10].Value),
			Stance:     fmt.Sprint(args[11].Value),
			Summary:    fmt.Sprint(args[13].Value),
			RiskWarn:   fmt.Sprint(args[17].Value),
			Source:     fmt.Sprint(args[19].Value),
			RuleReco:   fmt.Sprint(args[22].Value),
			RuleStance: fmt.Sprint(args[23].Value),
		}
		if v, ok := args[24].Value.(int64); ok {
			it.AIDegraded = v
		}
		if fj, ok := args[20].Value.(string); ok && fj != "" {
			var m map[string]interface{}
			if json.Unmarshal([]byte(fj), &m) == nil {
				it.Metrics = m
			}
		}
		c.c.insertedItems = append(c.c.insertedItems, it)
	}
	return clusterInsertResult{id: 1, rows: 1}, nil
}

func TestRunStockPickP6MLGatePassedBlendsScore(t *testing.T) {
	pickModelMu.Lock()
	pickModelCache = map[string]pickModelEntry{}
	pickModelMu.Unlock()

	conn := &stockPickP6Connector{gatePassed: 1, psiStatus: "ok"}
	db := sql.OpenDB(conn)
	defer db.Close()

	svc := &Service{db: db, cfg: mwcfg.Config{}, influx: influx.NewReaderWithStore(buildP5MemKlines())}
	res, err := svc.RunStockPick(context.Background(), map[string]interface{}{
		"market": "US", "session": "close", "tradeDate": "2026-12-05", "useAi": false,
	})
	if err != nil {
		t.Fatalf("RunStockPick failed: %v", err)
	}
	if intFrom(res["picked"]) == 0 || len(conn.insertedItems) == 0 {
		t.Fatalf("expected non-empty picked rows, res=%+v", res)
	}
	it := conn.insertedItems[0]
	if it.Metrics["mlUsed"] != true {
		t.Fatalf("expected mlUsed=true when gate passed, got %+v", it.Metrics)
	}
	ruleScore := floatFrom(it.Metrics["rulePickScore"])
	mlEns := floatFrom(it.Metrics["mlEnsembleScore"])
	weight := floatFrom(it.Metrics["mlBlendWeight"])
	want := math.Round(((1-weight)*ruleScore+weight*mlEns)*100) / 100
	if math.Abs(it.PickScore-want) > 0.02 {
		t.Fatalf("expected blended pickScore=%.2f, got %.2f (rule=%.2f ml=%.2f)", want, it.PickScore, ruleScore, mlEns)
	}
	if floatFrom(it.Metrics["mlCalibratedProb"]) <= 0 || floatFrom(it.Metrics["mlPredExcess5d"]) <= 0 {
		t.Fatalf("expected mlCalibratedProb & mlPredExcess5d persisted, got %+v", it.Metrics)
	}
}

func TestRunStockPickP6MLFailClosedOnDriftOrFailedGate(t *testing.T) {
	for _, tc := range []struct {
		name string
		gate int64
		psi  string
	}{
		{"gate_failed", 0, "ok"},
		{"psi_drift", 1, "drift"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pickModelMu.Lock()
			pickModelCache = map[string]pickModelEntry{}
			pickModelMu.Unlock()

			conn := &stockPickP6Connector{gatePassed: tc.gate, psiStatus: tc.psi}
			db := sql.OpenDB(conn)
			defer db.Close()

			svc := &Service{db: db, cfg: mwcfg.Config{}, influx: influx.NewReaderWithStore(buildP5MemKlines())}
			_, err := svc.RunStockPick(context.Background(), map[string]interface{}{
				"market": "US", "session": "close", "tradeDate": "2026-12-05", "useAi": false,
			})
			if err != nil {
				t.Fatalf("RunStockPick failed: %v", err)
			}
			it := conn.insertedItems[0]
			if it.Metrics["mlUsed"] != false {
				t.Fatalf("expected fail-closed mlUsed=false, got %+v", it.Metrics)
			}
			if math.Abs(it.PickScore-floatFrom(it.Metrics["rulePickScore"])) > 0.02 {
				t.Fatalf("expected unblended rulePickScore, got pick=%.2f rule=%.2f", it.PickScore, floatFrom(it.Metrics["rulePickScore"]))
			}
		})
	}
}

func TestRunStockPickP6AIDegradedAdvisoryOnlyPreservesRuleReco(t *testing.T) {
	pickModelMu.Lock()
	pickModelCache = map[string]pickModelEntry{}
	pickModelMu.Unlock()

	conn := &stockPickP6Connector{
		gatePassed:        0,
		psiStatus:         "ok",
		aiDegraded:        1,
		degradeReason:     "AI近期增量Alpha=-1.25%(t=-2.40)，已自动降级为仅解释",
		provideAIModel:    true,
		boostPositiveRule: true,
	}
	db := sql.OpenDB(conn)
	defer db.Close()

	mockHTTP := &http.Client{
		Transport: roundTripFuncP6(func(_ *http.Request) (*http.Response, error) {
			body := `{"choices":[{"message":{"content":"{\"stance\":\"偏空\",\"recommendation\":\"回避\",\"confidence\":25,\"summary\":\"AI补充解释文本\",\"indicator_review\":\"均线解读\",\"sentiment_review\":\"舆情中性\",\"operation_advice\":\"AI不建议操作\",\"risk_warning\":\"波动风险\"}"}}]}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(body)),
				Header:     make(http.Header),
			}, nil
		}),
	}
	svc := &Service{
		db:     db,
		cfg:    mwcfg.Config{},
		influx: influx.NewReaderWithStore(buildP5MemKlines()),
		llm:    llm.NewClientWithHTTP(mockHTTP),
	}

	_, err := svc.RunStockPick(context.Background(), map[string]interface{}{
		"market": "US", "session": "close", "tradeDate": "2026-12-05", "useAi": true, "aiConcurrency": 1,
	})
	if err != nil {
		t.Fatalf("RunStockPick with degraded AI failed: %v", err)
	}
	if len(conn.insertedItems) == 0 {
		t.Fatal("expected inserted items")
	}
	posRuleCount := 0
	for _, it := range conn.insertedItems {
		if it.AIDegraded != 1 {
			t.Fatalf("expected ai_degraded=1 persisted for %s", it.Symbol)
		}
		if it.Source != "rule" {
			t.Fatalf("expected source preserved as 'rule' under AI degrade, got %q", it.Source)
		}
		if it.RuleReco == "" || it.RuleStance == "" {
			t.Fatalf("expected rule_recommendation and rule_stance populated, got %q / %q", it.RuleReco, it.RuleStance)
		}
		// 对 BUY/高分 买入/关注 的标的，降级模式下 AI 返回“回避/偏空”绝不得覆写规则建议
		if it.RuleReco == "买入" || it.RuleReco == "关注" {
			posRuleCount++
			if it.Reco == "回避" || it.Stance == "偏空" {
				t.Fatalf("degraded AI overwrote positive rule decision for %s: rule=%q/%q final=%q/%q",
					it.Symbol, it.RuleReco, it.RuleStance, it.Reco, it.Stance)
			}
		}
		if it.Summary != "AI补充解释文本" {
			t.Fatalf("expected AI explanation summary preserved, got %q", it.Summary)
		}
		if !strings.Contains(it.RiskWarn, "已自动降级") {
			t.Fatalf("expected degrade note in riskWarning, got %q", it.RiskWarn)
		}
	}
	if posRuleCount == 0 {
		var diag []string
		for _, it := range conn.insertedItems {
			diag = append(diag, fmt.Sprintf("%s(score=%.2f,rule=%s,final=%s)", it.Symbol, it.PickScore, it.RuleReco, it.Reco))
		}
		t.Fatalf("expected at least one positive rule pick to verify AI override block, items=%s", strings.Join(diag, ", "))
	}
}
