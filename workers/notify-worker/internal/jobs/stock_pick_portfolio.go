package jobs

import (
	"context"
	"math"
	"sort"
	"strings"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/market"
)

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
			effScore += 1000.0
		}
		bars := trimBars(klineMap[sym], tradeDate)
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
			mCopy["maxCorr"] = alloc.MaxCorr
			mCopy["corrPenalized"] = alloc.CorrPenalized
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
