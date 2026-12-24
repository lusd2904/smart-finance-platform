package platform

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	sharedhalt "github.com/lusd2904/smart-finance-platform/services/sfpshared/halt"
	"github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

func TestWeightedReturnsSingleAndTwoHoldingsBelowTwentyPositions(t *testing.T) {
	// Regression: previously `length := len(series)` caused weightedReturns to always
	// return nil whenever the portfolio held fewer than 20 symbols.
	dates := make([]string, 25)
	aapl := map[string]float64{}
	msft := map[string]float64{}
	for i := 0; i < 25; i++ {
		d := fmt.Sprintf("2024-03-%02d", i+1)
		dates[i] = d
		aapl[d] = 0.01
		msft[d] = 0.03
	}

	single := weightedReturns(map[string]map[string]float64{"AAPL": aapl}, map[string]float64{"AAPL": 10000})
	if len(single) != 25 {
		t.Fatalf("expected 25 returns for 1 holding, got %d", len(single))
	}
	if math.Abs(single[0]-0.01) > 1e-9 {
		t.Fatalf("expected 0.01 return, got %v", single[0])
	}

	two := weightedReturns(
		map[string]map[string]float64{"AAPL": aapl, "MSFT": msft},
		map[string]float64{"AAPL": 5000, "MSFT": 5000},
	)
	if len(two) != 25 {
		t.Fatalf("expected 25 returns for 2 holdings, got %d", len(two))
	}
	for i, r := range two {
		if math.Abs(r-0.02) > 1e-9 {
			t.Fatalf("day %d return=%v, want 0.02", i, r)
		}
	}
}

func TestWeightedReturnsCrossMarketDateAlignment(t *testing.T) {
	// US symbol closed on day 10 (2024-04-10); HK symbol closed on day 15 (2024-04-15).
	// On every shared day, US returns +0.04 and HK returns -0.04 -> equal-weight portfolio must be 0.00.
	// On US holiday (day 10), only HK trades (-0.04 * 0.5 = -0.02).
	// On HK holiday (day 15), only US trades (+0.04 * 0.5 = +0.02).
	us := map[string]float64{}
	hk := map[string]float64{}
	for i := 1; i <= 25; i++ {
		d := fmt.Sprintf("2024-04-%02d", i)
		if i != 10 {
			us[d] = 0.04
		}
		if i != 15 {
			hk[d] = -0.04
		}
	}
	port := weightedReturns(
		map[string]map[string]float64{"AAPL": us, "0700": hk},
		map[string]float64{"AAPL": 10000, "0700": 10000},
	)
	if len(port) != 25 {
		t.Fatalf("expected 25 aligned calendar dates, got %d", len(port))
	}
	// Index 9 corresponds to 2024-04-10 (US holiday), index 14 corresponds to 2024-04-15 (HK holiday).
	if math.Abs(port[9]-(-0.02)) > 1e-9 {
		t.Fatalf("day 10 (US holiday) return=%v, want -0.02", port[9])
	}
	if math.Abs(port[14]-0.02) > 1e-9 {
		t.Fatalf("day 15 (HK holiday) return=%v, want +0.02", port[14])
	}
	// All other days must cancel cleanly to 0 without index shifting!
	for i, r := range port {
		if i == 9 || i == 14 {
			continue
		}
		if math.Abs(r) > 1e-9 {
			t.Fatalf("aligned day %d return=%v, want 0 (index shifted!)", i, r)
		}
	}
}

func TestComputeMetricsSharpeAndSortinoDenominators(t *testing.T) {
	// 20 returns: 19 days of +0.01 and 1 day of -0.02.
	rets := make([]float64, 20)
	for i := 0; i < 19; i++ {
		rets[i] = 0.01
	}
	rets[19] = -0.02

	m := computeMetrics(rets)
	rfDaily := 0.02 / 252.0
	mean := (19*0.01 - 0.02) / 20.0
	varSum := 0.0
	downSum := 0.0
	for _, r := range rets {
		d := r - mean
		varSum += d * d
		if r < rfDaily {
			ex := r - rfDaily
			downSum += ex * ex
		}
	}
	wantSigma := math.Sqrt(varSum / 19.0) // n-1 denominator
	wantSharpe := math.Round((mean-rfDaily)/wantSigma*math.Sqrt(252)*10000) / 10000

	// Sortino downside variance must divide by total sample count n=20 (NOT len(down)=1) with unified rf=0.02.
	wantDownSigma := math.Sqrt(downSum / 20.0)
	wantSortino := math.Round((mean-rfDaily)/wantDownSigma*math.Sqrt(252)*10000) / 10000

	gotSharpe, _ := m["sharpe"].(float64)
	gotSortino, _ := m["sortino"].(float64)
	if math.Abs(gotSharpe-wantSharpe) > 1e-9 {
		t.Fatalf("sharpe=%v, want %v (must use n-1 denominator and rf=0.02)", gotSharpe, wantSharpe)
	}
	if math.Abs(gotSortino-wantSortino) > 1e-9 {
		t.Fatalf("sortino=%v, want %v (must use n=20 denominator and rf=0.02)", gotSortino, wantSortino)
	}
	gotVaR, _ := m["var95"].(float64)
	gotCVaR, _ := m["cvar95"].(float64)
	if math.Abs(gotVaR-0.02) > 1e-9 || math.Abs(gotCVaR-0.02) > 1e-9 {
		t.Fatalf("expected non-negative loss VaR95=0.02 CVaR95=0.02, got var=%v cvar=%v", gotVaR, gotCVaR)
	}
}

func TestEvaluateRiskRulesByRealRuleType(t *testing.T) {
	rules := []RiskRuleView{
		{RuleID: 1, RuleName: "单票仓位上限", RuleType: "max_position", Threshold: 20.0, Enabled: "1"},
		{RuleID: 2, RuleName: "集中度限制", RuleType: "concentration", Threshold: 40.0, Enabled: "1"},
		{RuleID: 3, RuleName: "单日亏损熔断", RuleType: "daily_loss", Threshold: 5.0, Enabled: "1"},
		{RuleID: 4, RuleName: "回撤告警", RuleType: "drawdown", Threshold: 8.0, Enabled: "1"},
	}
	fx := tradeexec.FxRates{USDHKD: 7.80, USDCNY: 7.20}
	account := tradeexec.Account{
		Configured: true,
		Balances: []tradeexec.Balance{
			{Currency: "USD", NetAssets: 10000, AvailableCash: 2000},
		},
	}
	// AAPL = $4500 (45% of NAV -> triggers max_position > 20% and concentration > 40%), down 6% today (triggers daily_loss >= 5%).
	// 0700.HK = 15600 HKD = $2000 USD (20% of NAV -> does NOT exceed 20%), down 10% from cost (triggers drawdown >= 8%).
	positions := []tradeexec.Position{
		{Symbol: "AAPL.US", Quantity: 30, CostPrice: 150, LastPrice: 150, MarketValue: 4500, Currency: "USD"},
		{Symbol: "0700.HK", Quantity: 100, CostPrice: 180, LastPrice: 156, MarketValue: 15600, Currency: "HKD"},
	}
	quotes := []tradeexec.Quote{
		{Symbol: "AAPL.US", LastDone: 150, PrevClose: 160}, // -6.25% daily
		{Symbol: "0700.HK", LastDone: 156, PrevClose: 156}, // 0% daily, -13.33% vs cost 180
	}
	dd := -0.10 // 10% portfolio drawdown (>= 8%)

	hits := evaluateRiskRules(rules, account, positions, quotes, fx, &dd, nil)
	byRule := map[int]int{}
	for _, h := range hits {
		byRule[h.RuleID]++
	}
	if byRule[1] != 1 {
		t.Fatalf("expected 1 max_position hit (AAPL 45%% > 20%%, 0700.HK 20%% USD ok), got %d hits: %+v", byRule[1], hits)
	}
	if byRule[2] != 1 {
		t.Fatalf("expected 1 concentration hit (AAPL 45%% > 40%%), got %d hits: %+v", byRule[2], hits)
	}
	if byRule[3] != 1 {
		t.Fatalf("expected 1 daily_loss hit (AAPL -6.25%% >= 5%%), got %d hits: %+v", byRule[3], hits)
	}
	if byRule[4] < 2 {
		t.Fatalf("expected portfolio drawdown (-10%%) + 0700.HK cost drawdown (-13.33%%) hits, got %d hits: %+v", byRule[4], hits)
	}
}

func TestEvaluateRiskRulesSectorConcentrationAndSentimentGuard(t *testing.T) {
	rules := []RiskRuleView{
		{RuleID: 10, RuleName: "行业集中度", RuleType: "concentration", Threshold: 40.0, Enabled: "1"},
		{RuleID: 11, RuleName: "负面舆情预警", RuleType: "sentiment_guard", Threshold: 50.0, Enabled: "1"},
	}
	fx := tradeexec.FxRates{USDHKD: 7.80, USDCNY: 7.20}
	account := tradeexec.Account{
		Configured: true,
		Balances:   []tradeexec.Balance{{Currency: "USD", NetAssets: 10000, AvailableCash: 3300}},
	}
	// NVDA 25% + AMD 22% (both in Semiconductors -> 47% > 40%), MSFT 20% (Software)
	positions := []tradeexec.Position{
		{Symbol: "NVDA.US", Quantity: 25, CostPrice: 100, LastPrice: 100, MarketValue: 2500, Currency: "USD"},
		{Symbol: "AMD.US", Quantity: 22, CostPrice: 100, LastPrice: 100, MarketValue: 2200, Currency: "USD"},
		{Symbol: "MSFT.US", Quantity: 20, CostPrice: 100, LastPrice: 100, MarketValue: 2000, Currency: "USD"},
	}
	industries := map[string]string{
		"NVDA|US": "半导体",
		"AMD|US":  "半导体",
		"MSFT|US": "软件服务",
	}
	sentMap := map[string]SymbolSentimentInfo{
		"AMD|US":  {HasScore: true, Score: -62.5, NewsCount: 6, LastTitle: "AMD遭遇订单下修预期"},
		"MSFT|US": {HasScore: true, Score: 18.0, NewsCount: 3, LastTitle: "微软云增长稳健"},
	}

	hits := evaluateRiskRulesWithContext(rules, account, positions, nil, fx, nil, nil, industries, sentMap)
	if len(hits) != 2 {
		t.Fatalf("expected 2 hits (Semiconductors sector concentration + AMD sentiment_guard), got %d: %+v", len(hits), hits)
	}
	if hits[0].RuleID != 10 || hits[0].Symbol != "SECTOR:半导体" || !strings.Contains(hits[0].Content, "47.00%") {
		t.Fatalf("unexpected concentration hit: %+v", hits[0])
	}
	if hits[1].RuleID != 11 || hits[1].Symbol != "AMD" || hits[1].Level != "danger" {
		t.Fatalf("unexpected sentiment_guard hit: %+v", hits[1])
	}
}

type riskDataConn struct {
	query func(string, []driver.NamedValue) (driver.Rows, error)
}

func (c *riskDataConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *riskDataConn) Driver() driver.Driver                        { return nil }
func (c *riskDataConn) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (c *riskDataConn) Close() error                                 { return nil }
func (c *riskDataConn) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }
func (c *riskDataConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	return c.query(query, args)
}

type riskDataBroker struct {
	tradeexec.Broker
	t              *testing.T
	accountErr     error
	positionsErr   error
	positions      []tradeexec.Position
	accountCalls   int
	positionsCalls int
}

func (b *riskDataBroker) AccountBalance(_ context.Context, creds tradeexec.Creds) (tradeexec.Account, error) {
	b.accountCalls++
	if creds.UserID != 42 || !creds.Configured() {
		b.t.Fatalf("unexpected broker credentials: user=%d configured=%v", creds.UserID, creds.Configured())
	}
	return tradeexec.Account{Configured: true, Balances: []tradeexec.Balance{{Currency: "USD", NetAssets: 10000}}}, b.accountErr
}

func (b *riskDataBroker) Positions(_ context.Context, creds tradeexec.Creds) ([]tradeexec.Position, error) {
	b.positionsCalls++
	if creds.UserID != 42 {
		b.t.Fatalf("unexpected position user: %d", creds.UserID)
	}
	return b.positions, b.positionsErr
}

func (b *riskDataBroker) RealtimeQuotes(context.Context, tradeexec.Creds, []string, string) ([]tradeexec.Quote, error) {
	return nil, nil
}

func riskDataService(t *testing.T, rules []RiskRuleView, failure string) (*Service, *riskDataBroker, *int) {
	t.Helper()
	queries := 0
	db := sql.OpenDB(&riskDataConn{query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(query, "SELECT profile_id"), strings.Contains(query, "SELECT COUNT(*) FROM plat_risk_rule"):
			return &hrGuardRows{cols: []string{"id"}, vals: [][]driver.Value{{int64(1)}}}, nil
		case strings.Contains(query, "FROM plat_risk_rule"):
			if len(args) != 1 || args[0].Value != int64(42) {
				t.Fatalf("risk rules lost user isolation: %v", args)
			}
			rows := &hrGuardRows{cols: []string{"id", "user_id", "name", "type", "symbol", "threshold", "enabled", "remark", "created"}}
			for i, rule := range rules {
				rows.vals = append(rows.vals, []driver.Value{int64(i + 1), int64(42), "风控", rule.RuleType, "", float64(50), rule.Enabled, "", nil})
			}
			return rows, nil
		case strings.Contains(query, "FROM quant_longbridge_config"):
			if len(args) != 1 || args[0].Value != int64(42) {
				t.Fatalf("credentials lost user isolation: %v", args)
			}
			if failure == "credentials" {
				return nil, errors.New("credentials unavailable")
			}
			rows := &hrGuardRows{cols: []string{"app_key", "app_secret", "access_token", "region"}}
			if failure != "unconfigured" {
				rows.vals = [][]driver.Value{{"test-app", "test-secret", "test-token", "us"}}
			}
			return rows, nil
		case strings.Contains(query, "FROM quant_strategy_signal"):
			queries++
			if len(args) != 2 || args[0].Value != int64(42) {
				t.Fatalf("signals lost user isolation: %v", args)
			}
			if failure == "signals" {
				return nil, errors.New("signals unavailable")
			}
			return &hrGuardRows{cols: []string{"user_id", "symbol", "score", "signal"}}, nil
		case strings.Contains(query, "FROM algo_symbol_sentiment"), strings.Contains(query, "FROM algo_news_event"):
			if failure != "" && strings.Contains(query, "FROM "+failure) {
				return nil, errors.New("sentiment database unavailable")
			}
			return &hrGuardRows{cols: []string{"symbol", "market", "score", "count", "title"}}, nil
		case strings.Contains(query, "market_symbol_industry"), strings.Contains(query, "market_heat_snapshot"), strings.Contains(query, "research_company_rating"):
			return &hrGuardRows{}, nil
		default:
			t.Fatalf("unexpected query: %s", query)
			return nil, errors.New("unexpected query")
		}
	}})
	t.Cleanup(func() { _ = db.Close() })
	broker := &riskDataBroker{t: t}
	if failure == "account" {
		broker.accountErr = errors.New("account unavailable")
	}
	if failure == "positions" {
		broker.positionsErr = errors.New("positions unavailable")
	}
	return &Service{Repo: &Repo{DB: db}, Broker: broker}, broker, &queries
}

func TestEvaluateRiskAccountSourcesFailClosed(t *testing.T) {
	for _, ruleType := range []string{"max_position", "concentration", "daily_loss", "drawdown", "sentiment_guard", "position", "loss", "max_drawdown", "sentiment", "negative_sentiment"} {
		for failure, message := range map[string]string{"broker": "券商服务不可用", "credentials": "凭据", "account": "账户", "positions": "持仓"} {
			t.Run(ruleType+"/"+failure, func(t *testing.T) {
				svc, broker, _ := riskDataService(t, []RiskRuleView{{RuleType: ruleType, Enabled: "1"}}, failure)
				if failure == "broker" {
					svc.Broker = nil
				}
				result, err := svc.EvaluateRisk(context.Background(), 42)
				if err == nil || result != nil || !strings.Contains(err.Error(), message) {
					t.Fatalf("expected fail-closed %s error, result=%+v err=%v", message, result, err)
				}
				if failure == "account" && broker.positionsCalls != 0 {
					t.Fatal("continued reading positions after account failure")
				}
			})
		}
	}
}

func TestEvaluateRiskSentimentSourcesFailClosed(t *testing.T) {
	for _, table := range []string{"algo_symbol_sentiment", "algo_news_event"} {
		t.Run(table, func(t *testing.T) {
			svc, broker, _ := riskDataService(t, []RiskRuleView{{RuleType: "sentiment_guard", Enabled: "1"}}, table)
			broker.positions = []tradeexec.Position{{Symbol: "AAPL.US", Quantity: 1, LastPrice: 100, Currency: "USD"}}
			result, err := svc.EvaluateRisk(context.Background(), 42)
			if err == nil || result != nil || !strings.Contains(err.Error(), "舆情信号") {
				t.Fatalf("expected sentiment fail-closed error, result=%+v err=%v", result, err)
			}
		})
	}
}

func TestEvaluateRiskSignalSourcesFailClosed(t *testing.T) {
	for _, ruleType := range []string{"factor", "score", "signal"} {
		t.Run(ruleType, func(t *testing.T) {
			svc, broker, queries := riskDataService(t, []RiskRuleView{{RuleType: ruleType, Enabled: "1"}}, "signals")
			svc.Broker = nil
			result, err := svc.EvaluateRisk(context.Background(), 42)
			if err == nil || result != nil || !strings.Contains(err.Error(), "策略信号") || *queries != 1 || broker.accountCalls != 0 {
				t.Fatalf("expected signal fail-closed error without account access, result=%+v err=%v queries=%d", result, err, *queries)
			}
		})
	}
}

func TestEvaluateRiskZeroRiskAndUnconfiguredCredentials(t *testing.T) {
	for _, failure := range []string{"", "unconfigured"} {
		t.Run(failure, func(t *testing.T) {
			svc, broker, queries := riskDataService(t, []RiskRuleView{
				{RuleType: "max_position", Enabled: "1"}, {RuleType: "sentiment_guard", Enabled: "1"}, {RuleType: "factor", Enabled: "0"},
			}, failure)
			if failure == "" {
				broker.positions = []tradeexec.Position{{Symbol: "AAPL.US", Quantity: 1, LastPrice: 100, Currency: "USD"}}
			}
			result, err := svc.EvaluateRisk(context.Background(), 42)
			if err != nil || result == nil || result.Created != 0 || *queries != 0 {
				t.Fatalf("expected successful zero-risk scan, result=%+v err=%v signalQueries=%d", result, err, *queries)
			}
			if failure == "unconfigured" && (broker.accountCalls != 0 || broker.positionsCalls != 0) {
				t.Fatal("unconfigured credentials must not reach broker")
			}
		})
	}
	svc, _, _ := riskDataService(t, []RiskRuleView{{RuleType: "max_position", Enabled: "0"}}, "credentials")
	svc.Broker = nil
	result, err := svc.EvaluateRisk(context.Background(), 42)
	if err != nil || result == nil || result.Created != 0 || result.Rules != 0 {
		t.Fatalf("disabled rules should not require data sources, result=%+v err=%v", result, err)
	}
}

type sentimentErrorRows struct {
	hrGuardRows
	err error
}

func (r *sentimentErrorRows) Next([]driver.Value) error { return r.err }

func TestLoadSymbolSentimentSignalsWithErr(t *testing.T) {
	for _, table := range []string{"algo_symbol_sentiment", "algo_news_event"} {
		for _, failure := range []string{"query", "rows", "scan", "Error 1146 (42S02)", "table doesn't exist", "no such table"} {
			t.Run(table+"/"+failure, func(t *testing.T) {
				db := sql.OpenDB(&riskDataConn{query: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
					rows := &hrGuardRows{cols: []string{"symbol", "market", "score", "count", "title"}}
					if !strings.Contains(query, "FROM "+table) {
						return rows, nil
					}
					switch failure {
					case "rows":
						return &sentimentErrorRows{hrGuardRows: *rows, err: errors.New("read failed")}, nil
					case "scan":
						rows.vals = [][]driver.Value{{"AAPL", "US", "invalid-number", int64(1), "title"}}
						return rows, nil
					default:
						return nil, errors.New(failure)
					}
				}})
				defer db.Close()
				_, err := (&Repo{DB: db}).LoadSymbolSentimentSignalsWithErr(context.Background(), []Target{{Symbol: "AAPL", Market: "US"}})
				wantErr := failure == "query" || failure == "rows" || failure == "scan"
				if (err != nil) != wantErr {
					t.Fatalf("unexpected error: %v, wantErr=%v", err, wantErr)
				}
			})
		}
	}
}

type hrGuardConn struct{}

func (c *hrGuardConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *hrGuardConn) Driver() driver.Driver                        { return nil }
func (c *hrGuardConn) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (c *hrGuardConn) Close() error                                 { return nil }
func (c *hrGuardConn) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }
func (c *hrGuardConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "FROM plat_risk_rule") {
		return &hrGuardRows{
			cols: []string{"rule_name", "symbol", "threshold"},
			vals: [][]driver.Value{{"舆情熔断", "", 50.0}},
		}, nil
	}
	if strings.Contains(query, "FROM sentiment_entity_impact") {
		return &hrGuardRows{
			cols: []string{"event_type", "summary", "sentiment", "surprise"},
			vals: [][]driver.Value{{"regulatory_probe", "公司突遭监管立案调查", -0.85, -1.8}},
		}, nil
	}
	return &hrGuardRows{}, nil
}

type hrGuardRows struct {
	cols []string
	vals [][]driver.Value
	idx  int
}

func (r *hrGuardRows) Columns() []string { return r.cols }
func (r *hrGuardRows) Close() error      { return nil }
func (r *hrGuardRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.vals) {
		return io.EOF
	}
	copy(dest, r.vals[r.idx])
	r.idx++
	return nil
}

func TestCheckSentimentGuardWithDBHighRiskFastCircuit(t *testing.T) {
	db := sql.OpenDB(&hrGuardConn{})
	defer db.Close()
	blocked, reason := CheckSentimentGuardWithDB(context.Background(), db, 1, "NVDA", "US")
	if !blocked || !strings.Contains(reason, "高危事件直通熔断") || !strings.Contains(reason, "regulatory_probe") {
		t.Fatalf("expected immediate high-risk circuit breaker block, got blocked=%v reason=%q", blocked, reason)
	}
}

type phase3HRGuardConn struct {
	fn func(query string, args []driver.Value) (driver.Rows, error)
}

func (c *phase3HRGuardConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *phase3HRGuardConn) Driver() driver.Driver                        { return nil }
func (c *phase3HRGuardConn) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (c *phase3HRGuardConn) Close() error                                 { return nil }
func (c *phase3HRGuardConn) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }
func (c *phase3HRGuardConn) QueryContext(_ context.Context, query string, named []driver.NamedValue) (driver.Rows, error) {
	args := make([]driver.Value, len(named))
	for i, nv := range named {
		args[i] = nv.Value
	}
	if c.fn != nil {
		return c.fn(query, args)
	}
	return &hrGuardRows{}, nil
}

func TestCheckSentimentGuardWithDBPhase3RevokedAndMarketIsolation(t *testing.T) {
	t.Run("revoked_excluded_and_market_isolated_sentiment_blocks", func(t *testing.T) {
		conn := &phase3HRGuardConn{
			fn: func(query string, args []driver.Value) (driver.Rows, error) {
				switch {
				case strings.Contains(query, "FROM plat_risk_rule"):
					return &hrGuardRows{
						cols: []string{"rule_name", "symbol", "threshold"},
						vals: [][]driver.Value{{"舆情熔断", "", 50.0}},
					}, nil
				case strings.Contains(query, "FROM sentiment_entity_impact"):
					if !strings.Contains(query, "COALESCE(revoked,0)=0") || !strings.Contains(query, "UPPER(IFNULL(market,''))") {
						t.Fatalf("expected revoked and market filter in query: %s", query)
					}
					if len(args) < 3 || args[0] != "HK" || args[1] != "HK" {
						t.Fatalf("expected HK market args first, got %#v", args)
					}
					return &hrGuardRows{cols: []string{"event_type", "summary", "sentiment", "surprise"}}, nil
				case strings.Contains(query, "FROM algo_symbol_sentiment"):
					if !strings.Contains(query, "UPPER(IFNULL(market,''))") || len(args) != 5 || args[0] != "HK" || args[1] != "HK" {
						t.Fatalf("expected 5 args with HK market filter, got %#v (%s)", args, query)
					}
					return &hrGuardRows{
						cols: []string{"score", "news_count", "last_title"},
						vals: [][]driver.Value{{-68.5, int64(4), "港股承压"}},
					}, nil
				default:
					return &hrGuardRows{}, nil
				}
			},
		}
		db := sql.OpenDB(conn)
		defer db.Close()
		blocked, reason := CheckSentimentGuardWithDB(context.Background(), db, 1, "0700.HK", "HK")
		if !blocked || !strings.Contains(reason, "触发负面舆情熔断") || !strings.Contains(reason, "港股承压") {
			t.Fatalf("expected sentiment guard block with HK isolation, got blocked=%v reason=%q", blocked, reason)
		}
	})

	t.Run("legacy_fallback_missing_both_revoked_and_market", func(t *testing.T) {
		impactCalls := 0
		wantCandLen := len(sentimentGuardCandidates("0700.HK", "HK"))
		conn := &phase3HRGuardConn{
			fn: func(query string, args []driver.Value) (driver.Rows, error) {
				if strings.Contains(query, "FROM plat_risk_rule") {
					return &hrGuardRows{
						cols: []string{"rule_name", "symbol", "threshold"},
						vals: [][]driver.Value{{"舆情熔断", "", 50.0}},
					}, nil
				}
				if strings.Contains(query, "FROM sentiment_entity_impact") {
					impactCalls++
					switch impactCalls {
					case 1:
						return nil, errors.New("Error 1054 (42S22): Unknown column 'revoked' in 'where clause'")
					case 2:
						return nil, errors.New("Error 1054 (42S22): Unknown column 'market' in 'where clause'")
					default:
						if len(args) != wantCandLen {
							t.Fatalf("expected %d candidate args after stripping revoked/market, got %d (%#v)", wantCandLen, len(args), args)
						}
						return &hrGuardRows{
							cols: []string{"event_type", "summary", "sentiment", "surprise"},
							vals: [][]driver.Value{{"delisting_risk", "退市风险警示", -0.92, -1.7}},
						}, nil
					}
				}
				return &hrGuardRows{}, nil
			},
		}
		db := sql.OpenDB(conn)
		defer db.Close()
		blocked, reason := CheckSentimentGuardWithDB(context.Background(), db, 1, "0700.HK", "HK")
		if !blocked || !strings.Contains(reason, "delisting_risk") || impactCalls != 3 {
			t.Fatalf("expected legacy 2-step fallback block (calls=%d), got blocked=%v reason=%q", impactCalls, blocked, reason)
		}
	})
}

func TestCheckSentimentGuardFailClosedVsErrNoRows(t *testing.T) {
	ctx := context.Background()

	// 1. Nil DB fails closed
	if blocked, reason := CheckSentimentGuardWithDB(ctx, nil, 1, "AAPL", "US"); !blocked || !strings.Contains(reason, "Fail-Closed") {
		t.Fatalf("expected nil DB to fail closed, got blocked=%v reason=%q", blocked, reason)
	}

	// 2. Both sentiment tables return sql.ErrNoRows -> allow BUY (cold symbol)
	connNoRows := &phase3HRGuardConn{
		fn: func(query string, _ []driver.Value) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "FROM plat_risk_rule"):
				return &hrGuardRows{
					cols: []string{"rule_name", "symbol", "threshold"},
					vals: [][]driver.Value{{"舆情熔断", "", 50.0}},
				}, nil
			case strings.Contains(query, "FROM sentiment_entity_impact"):
				return &hrGuardRows{cols: []string{"event_type", "summary", "sentiment", "surprise"}}, nil
			case strings.Contains(query, "FROM algo_symbol_sentiment"):
				return &hrGuardRows{cols: []string{"score", "news_count", "last_title"}}, nil
			default:
				return &hrGuardRows{}, nil
			}
		},
	}
	dbNoRows := sql.OpenDB(connNoRows)
	defer dbNoRows.Close()
	if blocked, reason := CheckSentimentGuardWithDB(ctx, dbNoRows, 1, "AAPL", "US"); blocked {
		t.Fatalf("expected ErrNoRows to allow BUY, got blocked=%v reason=%q", blocked, reason)
	}

	// 3. DB error on plat_risk_rule -> Fail-Closed
	dbRuleErr := sql.OpenDB(&phase3HRGuardConn{
		fn: func(query string, _ []driver.Value) (driver.Rows, error) {
			return nil, errors.New("connection refused")
		},
	})
	defer dbRuleErr.Close()
	if blocked, reason := CheckSentimentGuardWithDB(ctx, dbRuleErr, 1, "AAPL", "US"); !blocked || !strings.Contains(reason, "Fail-Closed") {
		t.Fatalf("expected rule DB error to fail closed, got blocked=%v reason=%q", blocked, reason)
	}

	// 4. DB error on sentiment_entity_impact -> Fail-Closed
	dbImpactErr := sql.OpenDB(&phase3HRGuardConn{
		fn: func(query string, _ []driver.Value) (driver.Rows, error) {
			if strings.Contains(query, "FROM plat_risk_rule") {
				return &hrGuardRows{
					cols: []string{"rule_name", "symbol", "threshold"},
					vals: [][]driver.Value{{"舆情熔断", "", 50.0}},
				}, nil
			}
			return nil, errors.New("dial tcp: i/o timeout")
		},
	})
	defer dbImpactErr.Close()
	if blocked, reason := CheckSentimentGuardWithDB(ctx, dbImpactErr, 1, "AAPL", "US"); !blocked || !strings.Contains(reason, "Fail-Closed") {
		t.Fatalf("expected impact DB error to fail closed, got blocked=%v reason=%q", blocked, reason)
	}

	// 5. DB error on algo_symbol_sentiment -> Fail-Closed
	dbScoreErr := sql.OpenDB(&phase3HRGuardConn{
		fn: func(query string, _ []driver.Value) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "FROM plat_risk_rule"):
				return &hrGuardRows{
					cols: []string{"rule_name", "symbol", "threshold"},
					vals: [][]driver.Value{{"舆情熔断", "", 50.0}},
				}, nil
			case strings.Contains(query, "FROM sentiment_entity_impact"):
				return &hrGuardRows{cols: []string{"event_type", "summary", "sentiment", "surprise"}}, nil
			default:
				return nil, errors.New("mysql server has gone away")
			}
		},
	})
	defer dbScoreErr.Close()
	if blocked, reason := CheckSentimentGuardWithDB(ctx, dbScoreErr, 1, "AAPL", "US"); !blocked || !strings.Contains(reason, "Fail-Closed") {
		t.Fatalf("expected score DB error to fail closed, got blocked=%v reason=%q", blocked, reason)
	}
}

type haltDBConn struct {
	rows       map[string]sharedhalt.State
	queryErr   error
	execErr    error
	lastExecQ  string
	lastQueryQ string
}

func (c *haltDBConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *haltDBConn) Driver() driver.Driver                        { return nil }
func (c *haltDBConn) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (c *haltDBConn) Close() error                                 { return nil }
func (c *haltDBConn) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }
func (c *haltDBConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.lastExecQ = query
	if c.execErr != nil {
		return nil, c.execErr
	}
	if c.rows == nil {
		c.rows = map[string]sharedhalt.State{}
	}
	key := fmt.Sprint(args[0].Value)
	halted := args[1].Value.(int64) != 0
	c.rows[key] = sharedhalt.State{
		Halted: halted,
		Reason: fmt.Sprint(args[2].Value),
		By:     fmt.Sprint(args[3].Value),
		At:     time.Now().UTC().Format(time.RFC3339),
	}
	return driver.RowsAffected(1), nil
}
func (c *haltDBConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.lastQueryQ = query
	if c.queryErr != nil {
		return nil, c.queryErr
	}
	key := fmt.Sprint(args[0].Value)
	cols := []string{"halted", "reason", "by_user", "updated_at"}
	st, ok := c.rows[key]
	if !ok {
		return &hrGuardRows{cols: cols}, nil
	}
	hInt := int64(0)
	if st.Halted {
		hInt = 1
	}
	return &hrGuardRows{
		cols: cols,
		vals: [][]driver.Value{{hInt, st.Reason, st.By, time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}},
	}, nil
}

func TestReadWriteHaltStateDBAnd1146Handling(t *testing.T) {
	conn := &haltDBConn{rows: map[string]sharedhalt.State{}}
	db := sql.OpenDB(conn)
	defer db.Close()
	rp := &Repo{DB: db}
	ctx := context.Background()

	// 1. Write + Read round-trip with UTC_TIMESTAMP()
	if err := rp.WriteHaltState(ctx, sharedhalt.GlobalKey, sharedhalt.State{Halted: true, Reason: "emergency", By: "7"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(conn.lastExecQ, "UTC_TIMESTAMP()") {
		t.Fatalf("expected UTC_TIMESTAMP() in WriteHaltStateToDB: %s", conn.lastExecQ)
	}
	st, found, err := rp.ReadHaltState(ctx, sharedhalt.GlobalKey)
	if err != nil || !found || !st.Halted || st.Reason != "emergency" || st.By != "7" || st.At == "" {
		t.Fatalf("unexpected ReadHaltState: st=%+v found=%v err=%v", st, found, err)
	}

	// 2. Missing row returns found=false, err=nil
	st2, found2, err2 := rp.ReadHaltState(ctx, sharedhalt.UserKey(99))
	if err2 != nil || found2 || st2.Halted {
		t.Fatalf("expected missing row to be unhalted, got st=%+v found=%v err=%v", st2, found2, err2)
	}

	// 3. MySQL 1146 missing table: default (production) MUST Fail-Closed!
	conn.queryErr = &mysql.MySQLError{Number: 1146, Message: "Table 'sfp.trade_halt_state' doesn't exist"}
	if st3, _, err3 := rp.ReadHaltState(ctx, sharedhalt.GlobalKey); err3 == nil || !st3.Halted {
		t.Fatalf("production ReadHaltState must Fail-Closed on 1146, got st=%+v err=%v", st3, err3)
	}
	// Only explicit legacy-test toggle allows 1146 to return not-found.
	rp.AllowMissingHaltTable = true
	if st4, found4, err4 := rp.ReadHaltState(ctx, sharedhalt.GlobalKey); err4 != nil || found4 || st4.Halted {
		t.Fatalf("explicit AllowMissingHaltTable should tolerate 1146, got st=%+v found=%v err=%v", st4, found4, err4)
	}
	// Non-1146 DB errors MUST still Fail-Closed even with AllowMissingHaltTable=true.
	conn.queryErr = errors.New("connection reset by peer")
	if st5, _, err5 := rp.ReadHaltState(ctx, sharedhalt.GlobalKey); err5 == nil || !st5.Halted {
		t.Fatalf("non-1146 DB errors must always Fail-Closed, got st=%+v err=%v", st5, err5)
	}
}

func TestLoadTodayLocalBuyRecordsWithDB(t *testing.T) {
	conn := &phase3HRGuardConn{
		fn: func(query string, _ []driver.Value) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "FROM trade_order_intent"):
				return &hrGuardRows{
					cols: []string{"broker_order_id", "client_order_id", "symbol", "market", "side", "status", "quantity", "price"},
					vals: [][]driver.Value{{"", "cid-1", "AAPL", "US", "BUY", "unknown", 10.0, 150.0}},
				}, nil
			case strings.Contains(query, "FROM plat_auto_trade_decision"):
				return &hrGuardRows{
					cols: []string{"order_id", "error", "symbol", "market", "side", "status", "quantity", "price"},
					vals: [][]driver.Value{{"ORD-2", "cid=auto_1_MSFT", "MSFT", "US", "BUY", "submitted", 5.0, 300.0}},
				}, nil
			case strings.Contains(query, "FROM quant_daily_list_item"):
				return nil, &mysql.MySQLError{Number: 1146, Message: "Table 'sfp.quant_daily_list_item' doesn't exist"}
			default:
				return &hrGuardRows{}, nil
			}
		},
	}
	db := sql.OpenDB(conn)
	defer db.Close()
	recs, err := LoadTodayLocalBuyRecordsWithDB(context.Background(), db, 7)
	if err != nil {
		t.Fatalf("LoadTodayLocalBuyRecordsWithDB failed: %v", err)
	}
	if len(recs) != 2 || recs[0].ClientOrderID != "cid-1" || recs[1].ClientOrderID != "auto_1_MSFT" || recs[1].OrderID != "ORD-2" {
		t.Fatalf("unexpected local buy records: %+v", recs)
	}
}
