package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/backtest"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/kline"
	"github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

func (s *Service) RunBacktest(ctx context.Context, userID int, symbol, market string, days int, profile string) (*BacktestRunResult, error) {
	return s.RunBacktestWithMode(ctx, userID, symbol, market, days, profile, "active")
}

func normalizeBacktestWeightMode(mode string) string {
	if strings.EqualFold(strings.TrimSpace(mode), "static") {
		return "static"
	}
	return "active"
}

func weightsDifferFromStatic(active, static map[string]float64) bool {
	if len(active) == 0 {
		return false
	}
	for k, av := range active {
		if math.Abs(av-static[k]) > 1e-6 {
			return true
		}
	}
	for k, sv := range static {
		if math.Abs(active[k]-sv) > 1e-6 {
			return true
		}
	}
	return false
}

func (s *Service) RunBacktestWithMode(ctx context.Context, userID int, symbol, market string, days int, profile, weightMode string) (*BacktestRunResult, error) {
	return s.RunBacktestWithOptions(ctx, userID, symbol, market, days, profile, weightMode, false)
}

func (s *Service) RunBacktestWithOptions(ctx context.Context, userID int, symbol, market string, days int, profile, weightMode string, dryRun bool) (*BacktestRunResult, error) {
	weightMode = normalizeBacktestWeightMode(weightMode)
	if userID <= 0 {
		return &BacktestRunResult{OK: false, Message: "无法识别当前用户", Symbol: symbol}, nil
	}
	profile = normalizeProfile(profile)
	if s.Influx == nil {
		return &BacktestRunResult{OK: false, Message: "K 线数据源未初始化", Symbol: symbol}, nil
	}
	if days <= 0 {
		days = 120
	}
	if days > 1500 {
		days = 1500
	}
	window := days
	if window < backtestMinDays {
		window = backtestMinDays
	}
	bars, err := s.Influx.QueryKlines(ctx, market, symbol, fmt.Sprintf("-%dd", window), "now()", nil)
	if err != nil {
		return &BacktestRunResult{OK: false, Message: httpx.PublicErrorMsg("trade-api:backtest", err), Symbol: symbol}, nil //nolint:nilerr // 回测数据源异常按 ok=false 返回前端展示
	}
	if len(bars) < backtestMinBars {
		return &BacktestRunResult{OK: false, Message: fmt.Sprintf("%s K线不足，请先同步行情", symbol), Symbol: symbol}, nil
	}
	klines := make([]backtest.Kline, 0, len(bars))
	for _, b := range bars {
		if b.Close == nil || *b.Close <= 0 {
			continue
		}
		closePx := *b.Close
		openPx := closePx
		if b.Open != nil && *b.Open > 0 {
			openPx = *b.Open
		}
		highPx := math.Max(openPx, closePx)
		if b.High != nil && *b.High > 0 {
			highPx = *b.High
		}
		lowPx := math.Min(openPx, closePx)
		if b.Low != nil && *b.Low > 0 {
			lowPx = *b.Low
		}
		vol := 0.0
		if b.Volume != nil && *b.Volume > 0 {
			vol = *b.Volume
		}
		klines = append(klines, backtest.Kline{
			Date: b.Date, Open: openPx, High: highPx, Low: lowPx, Close: closePx, Volume: vol,
		})
	}
	var customCfg map[string]interface{}
	staticWeights := quantfactor.MarketWeights(market)
	modelWeights := staticWeights
	weightSource := "market_static"
	inSampleWarning := ""
	if s.Repo != nil {
		customCfg = s.Repo.GetStrategyProfileConfig(ctx, userID, profile)
		if weightMode == "active" {
			loaded := quantfactor.LoadActiveModelWeights(ctx, s.Repo.DB, market)
			modelWeights = loaded
			if weightsDifferFromStatic(loaded, staticWeights) {
				weightSource = "active_learned"
				inSampleWarning = "当前回测使用现网已激活的自学习因子权重回放历史区间，包含样本内视角；如需无样本内偏差对照，可切换静态基准权重模式。"
			}
		}
	}
	evalCfg := quantfactor.MergeEvalConfig(profile, market, modelWeights, customCfg)
	signals := backtest.FactorSignalsForMarket(klines, profile, market, nil, evalCfg)
	opts := backtest.SimOptions{
		RiskFreeRate:       backtest.DefaultRiskFreeRate,
		ShortSampleMinDays: 60,
		WarmupBars:         backtest.Lookback,
	}
	mktNorm := strings.ToUpper(strings.TrimSpace(market))
	if mktNorm == "CN" || mktNorm == "HK" {
		opts.LotSize = 100
	}
	if mktNorm == "CN" {
		symName := ""
		if s.Repo != nil {
			symName = s.Repo.LookupInstrumentName(ctx, symbol, mktNorm)
		}
		opts.LimitMovePct = backtest.LimitMovePctForSymbol(mktNorm, symbol, symName)
	}
	sim := backtest.SimulateLongOnlyWithOptions(klines, signals, 100000, backtest.DefaultFee, backtest.DefaultSlip, opts)
	strategyName := "factor-8family:" + profile
	var id int64
	if !dryRun && s.Repo != nil && s.Repo.DB != nil {
		equityJSON, _ := json.Marshal(trimEquity(sim.Equity, 60))
		metricsJSON, _ := json.Marshal(map[string]interface{}{
			"roundTrips":      sim.RoundTrips,
			"annualReturnPct": sim.AnnualReturnPct,
			"sharpe":          sim.Sharpe,
			"sortino":         sim.Sortino,
			"calmar":          sim.Calmar,
			"turnover":        sim.Turnover,
			"cvar95":          sim.CVaR95,
			"weightMode":      weightMode,
			"weightSource":    weightSource,
		})
		var err error
		id, err = s.Repo.AddBacktestRun(ctx, userID, map[string]interface{}{
			"symbol": symbol, "market": market, "days": days, "strategy": strategyName,
			"trades": sim.Trades, "return_pct": sim.ReturnPct, "final_equity": sim.FinalEquity,
			"max_drawdown": sim.MaxDrawdown, "win_rate": sim.WinRate, "equity_curve_json": string(equityJSON),
			"metrics_json": string(metricsJSON),
			"message":      fmt.Sprintf("回测完成（%s）", strategyName),
		})
		if err != nil {
			return nil, err
		}
		_ = s.Repo.AddNotification(ctx, userID, fmt.Sprintf("回测完成 %s", symbol),
			fmt.Sprintf("%s · 收益 %.2f%% · 最大回撤 %.2f%% · 交易 %d 次", strategyName, sim.ReturnPct, sim.MaxDrawdown, sim.Trades),
			"success", "backtest")
	}
	msg := fmt.Sprintf("回测完成（%s）", strategyName)
	if dryRun {
		msg = fmt.Sprintf("只读预览完成（%s）", strategyName)
	}
	return &BacktestRunResult{
		ID: id, Symbol: symbol, Market: market, Days: days,
		Trades: sim.Trades, RoundTrips: sim.RoundTrips,
		ReturnPct: sim.ReturnPct, AnnualReturnPct: sim.AnnualReturnPct,
		FinalEquity: sim.FinalEquity, MaxDrawdown: sim.MaxDrawdown, WinRate: sim.WinRate,
		Sharpe: sim.Sharpe, Sortino: sim.Sortino, Calmar: sim.Calmar, Turnover: sim.Turnover,
		CVaR95:          sim.CVaR95,
		DryRun:          dryRun,
		SampleWarning:   sim.SampleWarning,
		WeightMode:      weightMode,
		WeightSource:    weightSource,
		InSampleWarning: inSampleWarning,
		Equity:          sim.Equity,
		TradeDetails:    sim.TradeDetails,
		Message:         msg, OK: true,
	}, nil
}

func (s *Service) ListBacktests(ctx context.Context, userID int) ([]BacktestSummaryView, error) {
	rows, err := s.Repo.ListBacktests(ctx, userID, 50)
	if err != nil {
		return nil, err
	}
	out := make([]BacktestSummaryView, 0, len(rows))
	for _, r := range rows {
		rt := r.RunType
		if rt == "" {
			rt = "single"
		}
		out = append(out, BacktestSummaryView{
			ID: r.ID, Symbol: r.Symbol, Market: r.Market, Days: r.Days,
			Strategy: r.Strategy, Trades: r.Trades, ReturnPct: r.ReturnPct,
			FinalEquity: r.FinalEquity, MaxDrawdown: r.MaxDrawdown, WinRate: r.WinRate,
			Message: r.Message, RunType: rt, CreateTime: r.CreateTime,
		})
	}
	return out, nil
}

func (s *Service) GetBacktest(ctx context.Context, userID, runID int) (*BacktestDetailView, error) {
	r, err := s.Repo.GetBacktest(ctx, userID, runID)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, fmt.Errorf("回测记录不存在")
	}
	var equity []interface{}
	_ = json.Unmarshal([]byte(r.EquityCurve), &equity)
	var symbols []string
	if r.SymbolsJSON != "" {
		_ = json.Unmarshal([]byte(r.SymbolsJSON), &symbols)
	}
	var metrics map[string]interface{}
	if r.MetricsJSON != "" {
		_ = json.Unmarshal([]byte(r.MetricsJSON), &metrics)
	}
	rt := r.RunType
	if rt == "" {
		rt = "single"
	}
	return &BacktestDetailView{
		ID: r.ID, Symbol: r.Symbol, Market: r.Market, Days: r.Days,
		Strategy: r.Strategy, Trades: r.Trades, ReturnPct: r.ReturnPct,
		FinalEquity: r.FinalEquity, MaxDrawdown: r.MaxDrawdown, WinRate: r.WinRate,
		Equity: equity, Message: r.Message, RunType: rt, Symbols: symbols, Metrics: metrics, CreateTime: r.CreateTime,
	}, nil
}

func (s *Service) RiskTearsheet(ctx context.Context, userID int, days int) (*RiskTearsheetResult, error) {
	window := days
	if window < 40 {
		window = 40
	}
	if window > 400 {
		window = 400
	}
	creds, err := s.Repo.LoadCreds(ctx, userID, s.CredentialKey, s.JWTSecret, s.AppEnv)
	if err != nil {
		return nil, err
	}
	if !creds.Configured() {
		return &RiskTearsheetResult{
			Days: 0, Positions: 0, Message: "长桥凭据未配置",
		}, nil
	}
	positions, err := s.Broker.Positions(ctx, creds)
	if err != nil {
		return nil, tradeexec.ClassifyBrokerError(err)
	}
	if len(positions) == 0 {
		return &RiskTearsheetResult{
			Days: 0, Positions: 0, Message: "当前没有持仓，无法计算组合指标",
		}, nil
	}
	quotes, fx := s.fetchPositionQuotesAndFx(ctx, creds, positions)
	weights := map[string]float64{}
	markets := map[string]string{}
	symByKey := map[string]string{}
	names := map[string]string{}
	for i, pos := range positions {
		if i >= maxPositionsTearsheet {
			break
		}
		code, mkt := tradeexec.ParseSymbolMarket(pos.Symbol, "US")
		last := pos.LastPrice
		if last <= 0 {
			last = tradeexec.QuoteLastForSymbol(quotes, code, mkt, len(positions))
		}
		mvUSD := tradeexec.ExistingPositionMarketValue(&pos, last, &fx)
		if mvUSD <= 0 {
			continue
		}
		key := mkt + "|" + code
		weights[key] += mvUSD
		markets[key] = mkt
		symByKey[key] = code
		names[key] = pos.SymbolName
	}
	if len(weights) == 0 {
		return &RiskTearsheetResult{
			Days: 0, Positions: len(positions), Message: "持仓缺少市值/价格，无法计算",
		}, nil
	}
	series := map[string]map[string]float64{}
	for key, market := range markets {
		if s.Influx == nil {
			continue
		}
		bars, err := s.Influx.QueryKlines(ctx, market, symByKey[key], fmt.Sprintf("-%dd", window+45), "now()", nil)
		if err != nil || len(bars) == 0 {
			continue
		}
		rets := dailyReturnsByDate(bars)
		if len(rets) >= minReturns {
			series[key] = rets
		}
	}
	port := weightedReturns(series, weights)
	if len(port) > window {
		port = port[len(port)-window:]
	}
	m := computeMetricsResult(port)
	covered := make([]string, 0)
	for key := range weights {
		if len(series[key]) > 0 {
			covered = append(covered, key)
		}
	}
	sort.Strings(covered)
	totalW := 0.0
	for _, key := range covered {
		totalW += weights[key]
	}
	wmap := map[string]float64{}
	nlist := make([]string, 0, len(covered))
	for _, key := range covered {
		if totalW > 0 {
			wmap[key] = math.Round(weights[key]/totalW*10000) / 10000
		}
		nlist = append(nlist, names[key])
	}
	msg := ""
	if len(covered) == 0 || len(port) < minReturns {
		msg = "持仓日 K 不足，无法计算组合指标"
	}
	return &RiskTearsheetResult{
		Days: m.Days, Sharpe: m.Sharpe, Sortino: m.Sortino,
		MaxDrawdown: m.MaxDrawdown, VaR95: m.VaR95, CVaR95: m.CVaR95,
		Volatility: m.Volatility, TotalReturn: m.TotalReturn,
		Positions: len(weights), Covered: len(covered), Names: nlist, Weights: wmap, Message: msg,
	}, nil
}

func dailyReturnsByDate(bars []kline.Bar) map[string]float64 {
	out := make(map[string]float64, len(bars))
	var prev float64
	for _, b := range bars {
		if b.Close == nil || *b.Close <= 0 {
			continue
		}
		px := *b.Close
		if prev > 0 {
			date := strings.TrimSpace(b.Date)
			if len(date) > 10 {
				date = date[:10]
			}
			if date != "" {
				out[date] = px/prev - 1
			}
		}
		prev = px
	}
	return out
}

func computeMetrics(rets []float64) map[string]interface{} {
	return computeMetricsResult(rets).ToMap()
}

func computeMetricsResult(rets []float64) PortfolioMetrics {
	n := len(rets)
	if n < minReturns {
		return PortfolioMetrics{Days: n}
	}
	rfDaily := backtest.DefaultRiskFreeRate / float64(tradingDays)
	mean := 0.0
	for _, r := range rets {
		mean += r
	}
	mean /= float64(n)
	variance := 0.0
	downVar := 0.0
	for _, r := range rets {
		variance += (r - mean) * (r - mean)
		if r < rfDaily {
			ex := r - rfDaily
			downVar += ex * ex
		}
	}
	if n > 1 {
		variance /= float64(n - 1)
	}
	sigma := math.Sqrt(variance)
	downVar /= float64(n)
	downSigma := math.Sqrt(downVar)
	var95, cvar := backtest.HistoricalVaRCVaR95(rets)
	total := 1.0
	for _, r := range rets {
		total *= 1 + r
	}
	var sharpePtr, sortinoPtr *float64
	if sigma > 0 {
		v := math.Round((mean-rfDaily)/sigma*math.Sqrt(float64(tradingDays))*10000) / 10000
		sharpePtr = &v
	}
	if downSigma > 0 {
		v := math.Round((mean-rfDaily)/downSigma*math.Sqrt(float64(tradingDays))*10000) / 10000
		sortinoPtr = &v
	}
	mdd := math.Round(maxDrawdown(rets)*10000) / 10000
	v95 := math.Round(var95*1e6) / 1e6
	cv95 := math.Round(cvar*1e6) / 1e6
	vol := math.Round(sigma*math.Sqrt(float64(tradingDays))*10000) / 10000
	tr := math.Round((total-1)*10000) / 10000
	return PortfolioMetrics{
		Days: n, Sharpe: sharpePtr, Sortino: sortinoPtr,
		MaxDrawdown: &mdd, VaR95: &v95, CVaR95: &cv95,
		Volatility: &vol, TotalReturn: &tr,
	}
}

func maxDrawdown(rets []float64) float64 {
	equity := 1.0
	peak := 1.0
	worst := 0.0
	for _, ret := range rets {
		equity *= 1 + ret
		if equity > peak {
			peak = equity
		}
		if peak > 0 {
			dd := equity/peak - 1
			if dd < worst {
				worst = dd
			}
		}
	}
	return worst
}

// weightedReturns aligns per-symbol trade_date return maps within the common active date range
// [maxFirstDate, minLastDate], keeping holiday closures at 0 return instead of shifting array indices.
func weightedReturns(series map[string]map[string]float64, weights map[string]float64) []float64 {
	if len(series) == 0 {
		return nil
	}
	active := make(map[string]map[string]float64, len(series))
	totalW := 0.0
	maxFirst := ""
	minLast := ""
	dateSet := map[string]struct{}{}

	for sym, dm := range series {
		w := weights[sym]
		if w <= 0 || len(dm) == 0 {
			continue
		}
		symFirst := ""
		symLast := ""
		for d := range dm {
			if symFirst == "" || d < symFirst {
				symFirst = d
			}
			if symLast == "" || d > symLast {
				symLast = d
			}
			dateSet[d] = struct{}{}
		}
		if maxFirst == "" || symFirst > maxFirst {
			maxFirst = symFirst
		}
		if minLast == "" || symLast < minLast {
			minLast = symLast
		}
		active[sym] = dm
		totalW += w
	}
	if len(active) == 0 || totalW <= 0 || maxFirst == "" || maxFirst > minLast {
		return nil
	}
	dates := make([]string, 0, len(dateSet))
	for d := range dateSet {
		if d >= maxFirst && d <= minLast {
			dates = append(dates, d)
		}
	}
	if len(dates) < minReturns {
		return nil
	}
	sort.Strings(dates)

	out := make([]float64, 0, len(dates))
	for _, d := range dates {
		acc := 0.0
		for sym, dm := range active {
			if r, ok := dm[d]; ok {
				acc += (weights[sym] / totalW) * r
			}
		}
		out = append(out, acc)
	}
	return out
}

func trimEquity(points []backtest.EquityPoint, n int) []backtest.EquityPoint {
	if len(points) <= n {
		return points
	}
	return points[len(points)-n:]
}
