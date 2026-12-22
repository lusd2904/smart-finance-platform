package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"sort"
	"strings"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/market"
)

func rowMetrics(row map[string]interface{}) map[string]interface{} {
	metrics, _ := row["metrics"].(map[string]interface{})
	return metrics
}

func (s *Service) loadPreviousPickHoldings(ctx context.Context, mkt, tradeDate string) map[string]float64 {
	out := map[string]float64{}
	if s == nil || s.db == nil {
		return out
	}
	query := "SELECT i.symbol, IFNULL(JSON_UNQUOTE(JSON_EXTRACT(i.factor_json,'$.targetWeight')),0) FROM market_stock_pick p JOIN market_stock_pick_item i ON i.pick_id=p.pick_id WHERE p.market=? AND p.status IN ('ok','partial') AND p.pick_id=(SELECT MAX(p2.pick_id) FROM market_stock_pick p2 WHERE p2.market=? AND p2.status IN ('ok','partial') AND p2.trade_date=(SELECT MAX(p3.trade_date) FROM market_stock_pick p3 WHERE p3.market=? AND p3.trade_date<? AND p3.status IN ('ok','partial') AND EXISTS (SELECT 1 FROM market_stock_pick_item pi WHERE pi.pick_id=p3.pick_id AND pi.market=?)) AND EXISTS (SELECT 1 FROM market_stock_pick_item pi WHERE pi.pick_id=p2.pick_id AND pi.market=?))"
	rows, err := s.db.QueryContext(ctx, query, mkt, mkt, mkt, tradeDate, mkt, mkt)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var sym string
		var weight sql.NullFloat64
		if rows.Scan(&sym, &weight) == nil && sym != "" {
			out[sym] = weight.Float64
		}
	}
	return out
}

var regimeIndexCandidates = map[string][]string{
	"US": {"^GSPC", "^IXIC"},
	"HK": {"^HSI"},
	"CN": {"000300.SH", "000001.SH"},
}

func (s *Service) detectPickRegime(ctx context.Context, mkt, tradeDate string, snaps map[string]snapRow, heatScore *float64) factor.RegimeState {
	upCnt, totalCnt := 0, 0
	for _, sn := range snaps {
		totalCnt++
		if sn.Chg > 0 {
			upCnt++
		}
	}
	in := factor.RegimeInput{
		HasBreadth: totalCnt >= 5,
		HeatScore:  heatScore,
	}
	if in.HasBreadth {
		in.BreadthRatio = float64(upCnt) / float64(totalCnt)
	}
	if s != nil && s.db != nil {
		var raw sql.NullString
		if s.db.QueryRowContext(ctx, `SELECT IFNULL(summary_json,'{}') FROM market_heat_snapshot_meta WHERE market=? AND trade_date=? LIMIT 1`, mkt, tradeDate).Scan(&raw) == nil {
			var meta map[string]interface{}
			if json.Unmarshal([]byte(raw.String), &meta) == nil {
				up, down, flat, total := floatFrom(meta["advance"]), floatFrom(meta["decline"]), floatFrom(meta["flat"]), floatFrom(meta["total"])
				if total > 0 {
					in.BreadthRatio, in.HasBreadth = up/total, true
				} else if up+down+flat > 0 {
					in.BreadthRatio, in.HasBreadth = up/(up+down+flat), true
				}
			}
		}
	}
	if s != nil && s.influx != nil {
		for _, idxSym := range regimeIndexCandidates[mkt] {
			km, err := s.loadKlines(ctx, mkt, []string{idxSym})
			if err != nil {
				continue
			}
			bars := trimBars(km[idxSym], tradeDate)
			if len(bars) < 25 {
				continue
			}
			closes := make([]float64, 0, len(bars))
			for _, b := range bars {
				if b.Close > 0 {
					closes = append(closes, b.Close)
				}
			}
			if len(closes) >= 25 {
				in.IndexCloses = closes
				break
			}
		}
	}
	return factor.DetectRegime(in)
}

func trailingDatedReturns60(bars []factor.Bar) []factor.DatedReturn {
	if len(bars) < 2 {
		return nil
	}
	start := len(bars) - 61
	if start < 0 {
		start = 0
	}
	sub := bars[start:]
	rets := make([]factor.DatedReturn, 0, len(sub)-1)
	for i := 1; i < len(sub); i++ {
		if sub[i-1].Close > 0 && sub[i].Close > 0 {
			rets = append(rets, factor.DatedReturn{Date: sub[i].Date, Ret: sub[i].Close/sub[i-1].Close - 1.0})
		}
	}
	return rets
}

// selectPortfolioPicks selects diversified picks with corr>0.75 deduplication,
// industry caps, and inverse-volatility Risk Parity target weights scaled by grossExposure.
func selectPortfolioPicks(
	scored []map[string]interface{},
	klineMap map[string][]factor.Bar,
	tradeDate string,
	maxPicks int,
	grossExposure float64,
	regime factor.RegimeState,
) ([]map[string]interface{}, factor.PortfolioResult) {
	return selectPortfolioPicksWithPrior(scored, klineMap, tradeDate, maxPicks, grossExposure, regime, nil)
}

func selectPortfolioPicksWithPrior(
	scored []map[string]interface{}, klineMap map[string][]factor.Bar, tradeDate string,
	maxPicks int, grossExposure float64, regime factor.RegimeState, prior map[string]float64,
) ([]map[string]interface{}, factor.PortfolioResult) {
	if len(scored) == 0 {
		return nil, factor.PortfolioResult{}
	}
	if maxPicks <= 0 || maxPicks > len(scored) {
		maxPicks = market.PicksPerMarket
	}
	if grossExposure <= 0 || grossExposure > 1.0 {
		grossExposure = 1.0
	}

	bySym := make(map[string]map[string]interface{}, len(scored))
	cands := make([]factor.PortfolioCandidate, 0, len(scored))
	for _, row := range scored {
		sym := stringFrom(row["symbol"])
		if sym == "" || boolFrom(row["sentimentBlocked"], false) || stringFrom(row["recommendation"]) == "回避" || strings.EqualFold(stringFrom(row["signal"]), "SELL") {
			continue
		}
		bySym[sym] = row
		effScore := floatFrom(row["pickScore"])
		if strings.ToUpper(stringFrom(row["signal"])) == "BUY" {
			effScore += 5.0
		}
		bars := trimBars(klineMap[pickSymbolKey(stringFrom(row["market"]), sym)], tradeDate)
		datedRets := trailingDatedReturns60(bars)
		rets := make([]float64, 0, len(datedRets))
		for _, r := range datedRets {
			rets = append(rets, r.Ret)
		}
		cands = append(cands, factor.PortfolioCandidate{
			Symbol:       sym,
			Market:       stringFrom(row["market"]),
			Industry:     stringFrom(row["industry"]),
			Score:        effScore,
			Returns:      rets,
			DatedReturns: datedRets,
			MaxWeight:    floatFrom(rowMetrics(row)["maxTargetWeightCap"]),
		})
	}

	pRes := factor.ConstructPortfolio(cands, factor.PortfolioOptions{
		MaxPicks:          maxPicks,
		CorrThreshold:     0.75,
		MaxIndustryCount:  3,
		MaxIndustryWeight: 0.35,
		MinSingleWeight:   0.04,
		MaxSingleWeight:   0.25,
		GrossExposure:     grossExposure,
		PriorHoldings:     prior,
		RebalanceBuffer: map[string]float64{"US": 2.5, "CN": 3.5, "HK": 4.0}[func() string {
			if len(scored) > 0 {
				return strings.ToUpper(stringFrom(scored[0]["market"]))
			}
			return ""
		}()],
		TurnoverPenalty: 0.5,
	})

	picked := make([]map[string]interface{}, 0, len(pRes.Allocations))
	for rank, alloc := range pRes.Allocations {
		row := bySym[alloc.Symbol]
		if row == nil {
			continue
		}
		cloned := make(map[string]interface{}, len(row)+2)
		for k, v := range row {
			cloned[k] = v
		}
		cloned["rankNo"] = rank + 1
		if metrics, ok := cloned["metrics"].(map[string]interface{}); ok && metrics != nil {
			mCopy := make(map[string]interface{}, len(metrics)+6)
			for mk, mv := range metrics {
				mCopy[mk] = mv
			}
			mCopy["targetWeight"] = math.Round(alloc.TargetWeight*10000) / 10000
			mCopy["vol20"] = alloc.Volatility
			mCopy["downsideVol20"] = alloc.DownsideVol
			mCopy["cvar95"] = alloc.CVaR95
			mCopy["maxCorr"] = alloc.MaxCorr
			mCopy["corrPenalized"] = alloc.CorrPenalized
			mCopy["turnoverRate"] = pRes.TurnoverRate
			mCopy["retainedCount"] = pRes.RetainedCount
			mCopy["retained"] = alloc.Retained
			if alloc.CorrWith != "" {
				mCopy["corrWith"] = alloc.CorrWith
			}
			if regime.Regime != "" {
				mCopy["regime"] = string(regime.Regime)
				mCopy["regimeLabel"] = regime.Label
			}
			cloned["metrics"] = mCopy
		}
		picked = append(picked, cloned)
	}
	sort.Slice(picked, func(i, j int) bool {
		return intFrom(picked[i]["rankNo"]) < intFrom(picked[j]["rankNo"])
	})
	return picked, pRes
}
