package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/httpx"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/backtest"
	"github.com/lusd2904/smart-finance-platform/services/trade-api/internal/kline"
	"github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

// PortfolioSymbolSpec specifies one asset inside a portfolio backtest request.
type PortfolioSymbolSpec struct {
	Symbol  string `json:"symbol"`
	Market  string `json:"market"`
	LotSize int    `json:"lotSize,omitempty"`
}

// PortfolioRunInput defines request payload for POST /trade/backtest/portfolio.
type PortfolioRunInput struct {
	Symbols        []PortfolioSymbolSpec `json:"symbols"`
	Market         string                `json:"market"`
	Days           int                   `json:"days"`
	Profile        string                `json:"profile"`
	RebalanceDays  int                   `json:"rebalanceDays"`
	InitialCapital float64               `json:"initialCapital"`
	SlippageBps    float64               `json:"slippageBps"`
	UseRegime      *bool                 `json:"useRegime,omitempty"`
	UseRiskParity  *bool                 `json:"useRiskParity,omitempty"`
	Benchmark      string                `json:"benchmark,omitempty"`
	DryRun         bool                  `json:"dryRun,omitempty"`
}

// PortfolioRunView is the HTTP response for a completed portfolio backtest run.
type PortfolioRunView struct {
	backtest.PortfolioSimResult
	ID        int64    `json:"id,omitempty"`
	DryRun    bool     `json:"dryRun,omitempty"`
	Symbols   []string `json:"symbols"`
	Market    string   `json:"market"`
	Benchmark string   `json:"benchmark"`
	Strategy  string   `json:"strategy"`
}

func toBacktestKlines(src []kline.Bar) []backtest.Kline {
	out := make([]backtest.Kline, 0, len(src))
	for _, b := range src {
		if b.Date == "" || b.Close == nil || *b.Close <= 0 {
			continue
		}
		o, h, l, v := *b.Close, *b.Close, *b.Close, 0.0
		if b.Open != nil && *b.Open > 0 {
			o = *b.Open
		}
		if b.High != nil && *b.High > 0 {
			h = *b.High
		}
		if b.Low != nil && *b.Low > 0 {
			l = *b.Low
		}
		if b.Volume != nil && *b.Volume > 0 {
			v = *b.Volume
		}
		out = append(out, backtest.Kline{
			Date: b.Date, Open: o, High: h, Low: l, Close: *b.Close, Volume: v,
		})
	}
	return out
}

func defaultBenchmarkForMarket(market string) string {
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "HK":
		return "^HSI"
	case "CN":
		return "000300.SH"
	default:
		return "^GSPC"
	}
}

func (s *Service) loadPortfolioIndustries(ctx context.Context, specs []PortfolioSymbolSpec) map[string]string {
	out := map[string]string{}
	if s == nil || s.Repo == nil || s.Repo.DB == nil || len(specs) == 0 {
		return out
	}
	byMkt := map[string][]string{}
	for _, sp := range specs {
		byMkt[sp.Market] = append(byMkt[sp.Market], sp.Symbol)
	}
	for mkt, syms := range byMkt {
		if len(syms) == 0 {
			continue
		}
		holders := strings.TrimSuffix(strings.Repeat("?,", len(syms)), ",")
		args := make([]interface{}, 0, len(syms)+1)
		args = append(args, mkt)
		for _, sym := range syms {
			args = append(args, sym)
		}
		rows, err := s.Repo.DB.QueryContext(ctx, `
SELECT symbol, IFNULL(industry,'') FROM market_symbol_industry
WHERE market = ? AND symbol IN (`+holders+`)`, args...)
		if err != nil {
			continue
		}
		for rows.Next() {
			var sym, ind string
			if rows.Scan(&sym, &ind) == nil && strings.TrimSpace(ind) != "" {
				out[mkt+":"+strings.ToUpper(strings.TrimSpace(sym))] = strings.TrimSpace(ind)
			}
		}
		_ = rows.Close()
	}
	return out
}

// RunPortfolioBacktest loads historical daily bars for 1..20 symbols and runs SimulatePortfolio.
func (s *Service) RunPortfolioBacktest(ctx context.Context, userID int, in PortfolioRunInput) (*PortfolioRunView, error) {
	if userID <= 0 {
		return &PortfolioRunView{
			PortfolioSimResult: backtest.PortfolioSimResult{OK: false, Message: "无法识别当前用户"},
		}, nil
	}
	if s.Influx == nil {
		return &PortfolioRunView{
			PortfolioSimResult: backtest.PortfolioSimResult{OK: false, Message: "K 线数据源未初始化"},
		}, nil
	}
	if len(in.Symbols) == 0 {
		return &PortfolioRunView{
			PortfolioSimResult: backtest.PortfolioSimResult{OK: false, Message: "请至少选择 1 个组合标的"},
		}, nil
	}
	if len(in.Symbols) > 20 {
		return &PortfolioRunView{
			PortfolioSimResult: backtest.PortfolioSimResult{OK: false, Message: "单次组合回测最多支持 20 只标的"},
		}, nil
	}

	defMkt := strings.ToUpper(strings.TrimSpace(in.Market))
	if defMkt == "" {
		defMkt = "US"
	}
	seen := map[string]bool{}
	cleanSpecs := make([]PortfolioSymbolSpec, 0, len(in.Symbols))
	symNames := make([]string, 0, len(in.Symbols))
	for _, item := range in.Symbols {
		rawSym := strings.TrimSpace(item.Symbol)
		if rawSym == "" {
			continue
		}
		mkt := strings.ToUpper(strings.TrimSpace(item.Market))
		if mkt == "" {
			mkt = defMkt
		}
		sym, parsedMkt := tradeexec.ParseSymbolMarket(rawSym, mkt)
		if parsedMkt != "" {
			mkt = parsedMkt
		}
		key := mkt + ":" + strings.ToUpper(sym)
		if seen[key] {
			continue
		}
		seen[key] = true
		lot := item.LotSize
		if lot <= 0 {
			lot = tradeexec.LotForMarket(mkt)
		}
		cleanSpecs = append(cleanSpecs, PortfolioSymbolSpec{Symbol: sym, Market: mkt, LotSize: lot})
		symNames = append(symNames, sym)
	}
	if len(cleanSpecs) == 0 {
		return &PortfolioRunView{
			PortfolioSimResult: backtest.PortfolioSimResult{OK: false, Message: "未提供有效标的代码"},
		}, nil
	}

	days := in.Days
	if days <= 0 {
		days = 180
	} else if days < 40 {
		days = 40
	} else if days > 1000 {
		days = 1000
	}
	lim := days + 100
	if lim > 1200 {
		lim = 1200
	}
	endDate := time.Now().UTC().Format("2006-01-02")
	startDate := time.Now().UTC().AddDate(0, 0, -(lim*2 + 60)).Format("2006-01-02")

	industries := s.loadPortfolioIndustries(ctx, cleanSpecs)
	assets := make([]backtest.PortfolioAssetInput, 0, len(cleanSpecs))
	for _, sp := range cleanSpecs {
		bars, err := s.Influx.QueryKlines(ctx, sp.Market, sp.Symbol, startDate, endDate, &lim)
		if err != nil {
			return &PortfolioRunView{
				PortfolioSimResult: backtest.PortfolioSimResult{
					OK:      false,
					Message: httpx.PublicErrorMsg("trade-api:portfolio-backtest", err),
				},
			}, nil //nolint:nilerr // 回测数据源异常按 ok=false 返回前端展示
		}
		kb := toBacktestKlines(bars)
		if len(kb) < 30 {
			return &PortfolioRunView{
				PortfolioSimResult: backtest.PortfolioSimResult{
					OK:      false,
					Message: fmt.Sprintf("%s 日线不足 30 条，请先同步行情", sp.Symbol),
				},
			}, nil
		}
		assets = append(assets, backtest.PortfolioAssetInput{
			Symbol:   sp.Symbol,
			Market:   sp.Market,
			Industry: industries[sp.Market+":"+strings.ToUpper(sp.Symbol)],
			LotSize:  sp.LotSize,
			Bars:     kb,
		})
	}

	primaryMkt := cleanSpecs[0].Market
	benchSym := strings.TrimSpace(in.Benchmark)
	if benchSym == "" {
		benchSym = defaultBenchmarkForMarket(primaryMkt)
	}
	var benchBars []backtest.Kline
	if bRaw, berr := s.Influx.QueryKlines(ctx, primaryMkt, benchSym, startDate, endDate, &lim); berr == nil {
		benchBars = toBacktestKlines(bRaw)
	}

	useRegime := true
	if in.UseRegime != nil {
		useRegime = *in.UseRegime
	}
	useRP := true
	if in.UseRiskParity != nil {
		useRP = *in.UseRiskParity
	}
	profile := strings.ToLower(strings.TrimSpace(in.Profile))
	if profile == "" {
		profile = "balanced"
	}

	sim := backtest.SimulatePortfolio(assets, benchBars, backtest.PortfolioRequest{
		Days:           days,
		Profile:        profile,
		RebalanceDays:  in.RebalanceDays,
		InitialCapital: in.InitialCapital,
		SlippageBps:    in.SlippageBps,
		UseRegime:      useRegime,
		UseRiskParity:  useRP,
	})
	if !sim.OK {
		return &PortfolioRunView{PortfolioSimResult: sim, Symbols: symNames, Market: primaryMkt, Benchmark: benchSym, Strategy: profile}, nil
	}

	curveJSON, _ := json.Marshal(sim.EquityCurve)
	symsJSON, _ := json.Marshal(symNames)
	metricsObj := map[string]interface{}{
		"annualReturnPct":    sim.AnnualReturnPct,
		"benchmarkReturnPct": sim.BenchmarkReturnPct,
		"sharpe":             sim.Sharpe,
		"sortino":            sim.Sortino,
		"calmar":             sim.Calmar,
		"alpha":              sim.Alpha,
		"beta":               sim.Beta,
		"informationRatio":   sim.InformationRatio,
		"annualTurnover":     sim.AnnualTurnover,
		"cvar95":             sim.CVaR95,
		"totalCostUsd":       sim.TotalCostUSD,
		"avgSlippageBps":     sim.AvgSlippageBps,
		"skippedLimitDays":   sim.SkippedLimitDays,
		"skippedSuspendDays": sim.SkippedSuspendDays,
		"benchmark":          benchSym,
		"holdings":           sim.Holdings,
		"sensitivity":        sim.Sensitivity,
	}
	metricsJSON, _ := json.Marshal(metricsObj)

	labelSym := fmt.Sprintf("PORTFOLIO(%d):%s", len(symNames), strings.Join(symNames, ","))
	if len(labelSym) > 60 {
		labelSym = labelSym[:57] + "..."
	}
	var runID int64
	if !in.DryRun && s.Repo != nil && s.Repo.DB != nil {
		id, rerr := s.Repo.AddBacktestRun(ctx, userID, map[string]interface{}{
			"symbol":            labelSym,
			"market":            primaryMkt,
			"days":              sim.Days,
			"strategy":          "portfolio:" + profile,
			"trades":            sim.Trades,
			"return_pct":        sim.ReturnPct,
			"final_equity":      sim.FinalEquity,
			"max_drawdown":      sim.MaxDrawdown,
			"win_rate":          0.0,
			"equity_curve_json": string(curveJSON),
			"message":           sim.Message,
			"run_type":          "portfolio",
			"symbols_json":      string(symsJSON),
			"metrics_json":      string(metricsJSON),
		})
		if rerr != nil {
			return nil, rerr
		}
		runID = id
	}

	return &PortfolioRunView{
		PortfolioSimResult: sim,
		ID:                 runID,
		DryRun:             in.DryRun,
		Symbols:            symNames,
		Market:             primaryMkt,
		Benchmark:          benchSym,
		Strategy:           "portfolio:" + profile,
	}, nil
}
