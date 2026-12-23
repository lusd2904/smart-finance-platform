package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

const alphaInsertBatchSize = 200

// shouldPersistAlphaLibrary gates bulk writes to quant_alpha101_value / quant_alpha158_value.
// Q-06: 默认跳过无人消费的全量 Alpha101/158 明细写库，仅在显式开启 ENABLE_ALPHA_LIBRARY_PERSIST=1 时写入。
func shouldPersistAlphaLibrary() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("ENABLE_ALPHA_LIBRARY_PERSIST")))
	return v == "1" || v == "true" || v == "yes"
}

type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type factorSnap struct {
	symbol  string
	market  string
	name    string
	asOf    string
	score   quantfactor.Score
	metrics quantfactor.Metrics
}

func (s *Service) RunFactorScan(ctx context.Context, profile string) (map[string]any, error) {
	profile = quantfactor.NormalizeProfile(profile)
	cfg := s.loadProfileConfig(ctx, profile, 0)
	universe := quantfactor.ScanUniverse()
	symsByMkt := map[string][]string{}
	items := make([]symbolMarket, 0, len(universe))
	for _, inst := range universe {
		items = append(items, symbolMarket{inst.Symbol, inst.Market})
		symsByMkt[inst.Market] = append(symsByMkt[inst.Market], inst.Symbol)
	}

	effWeightsByMkt := map[string]map[string]float64{}
	prunedByMkt := map[string][]string{}
	indByMkt := map[string]map[string]string{}
	snapByMkt := map[string]snapshotMetaMaps{}
	sentByMkt := map[string]map[string]sentSnapshotRow{}
	anomByMkt := map[string]map[string]heatAnomalyRow{}
	researchByMarket := map[string]map[string]researchRatingRow{}
	microByMarket := map[string]map[string]float64{}
	smartByMarket := map[string]map[string]float64{}
	filingByMarket := map[string]map[string]filingDiffRow{}
	profileWeights := quantfactor.MergeProfileConfig(profile, cfg)
	for mkt, syms := range symsByMkt {
		uSyms := unique(syms)
		researchByMarket[mkt] = loadResearchFundamentals(ctx, s.db, mkt, uSyms)
		quality := loadQualityMetrics(ctx, s.db, mkt, uSyms)
		for sym, extra := range quality {
			rr := researchByMarket[mkt][sym]
			rr.PiotroskiFScore, rr.Accruals, rr.HasQualityMetrics = extra.PiotroskiFScore, extra.Accruals, extra.HasQualityMetrics
			researchByMarket[mkt][sym] = rr
		}
		microByMarket[mkt] = loadRecentScore(ctx, s.db, "market_microstructure_daily", "micro_score", mkt, uSyms)
		smartByMarket[mkt] = loadRecentScore(ctx, s.db, "market_smart_money_daily", "smart_money_score", mkt, uSyms)
		filingByMarket[mkt] = loadFilingDiffs(ctx, s.db, mkt, uSyms)
		baseWeights := quantfactor.DefaultMultiSourceWeights(mkt)
		techShare := 0.0
		for _, key := range []string{"trend", "priceAction", "momentum", "breakout", "volumeFlow", "reversion", "volatility", "liquidity"} {
			techShare += baseWeights[key]
		}
		for key, weight := range profileWeights {
			if _, ok := baseWeights[key]; ok {
				baseWeights[key] = weight * techShare
			}
		}
		baseWeights = quantfactor.NormalizeAllWeights(baseWeights)
		qcW, pruned := quantfactor.LoadEffectiveWeightsWithQC(ctx, s.db, mkt, baseWeights)
		effWeightsByMkt[mkt] = qcW
		prunedByMkt[mkt] = pruned
		indByMkt[mkt] = loadSymbolIndustries(ctx, s.db, mkt, uSyms)
		snapByMkt[mkt] = loadSnapshotMeta(ctx, s.db, mkt, uSyms)
		sentByMkt[mkt] = loadLatestSentimentInputs(ctx, s.db, mkt, uSyms)
		anomByMkt[mkt] = loadHeatAnomalyLatest(ctx, s.db, mkt, uSyms)
	}

	klines, skipped := s.prefetchKlines(ctx, items, "-1y", 320)
	indexSymbols := map[string]string{"US": "^GSPC", "HK": "^HSI", "CN": "000300.SH"}
	indexBars := map[string][]quantfactor.Bar{}
	for market, symbol := range indexSymbols {
		indexKlines, _ := s.prefetchKlines(ctx, []symbolMarket{{symbol: symbol, market: market}}, "-1y", 320)
		indexBars[market] = toFactorBars(indexKlines[symbol+"|"+market])
	}
	skipSet := map[string]bool{}
	for _, m := range skipped {
		skipSet[m] = true
	}

	type rawCand struct {
		inst    quantfactor.Instrument
		metrics quantfactor.Metrics
		comp    quantfactor.FamilyScore
		csIn    quantfactor.CrossSectionInput
	}
	rawByMkt := map[string][]rawCand{}
	failed := []map[string]string{}
	for _, inst := range universe {
		if skipSet[inst.Market] {
			failed = append(failed, map[string]string{"symbol": inst.Symbol, "reason": "K线拉取失败"})
			continue
		}
		bars := toFactorBars(klines[inst.Symbol+"|"+inst.Market])
		m := quantfactor.ComputeMetrics(bars)
		if !m.OK {
			failed = append(failed, map[string]string{"symbol": inst.Symbol, "reason": m.Reason})
			continue
		}
		quantfactor.AttachIdioMetrics(&m, bars, indexBars[inst.Market])
		comp := quantfactor.ExtractFamilyComponents(m, profile, inst.Market)
		snapMeta := snapByMkt[inst.Market]
		ind := indByMkt[inst.Market][inst.Symbol]
		if ind == "" {
			ind = snapMeta.Industries[inst.Symbol]
		}
		var multi quantfactor.MultiSourceInputs
		if rr, ok := researchByMarket[inst.Market][inst.Symbol]; ok {
			multi.HasFundamental = true
			multi.RatingScore = rr.TotalScore
			multi.ValuationScore = rr.Valuation
			multi.GrowthScore = rr.Growth
			multi.QualityScore = rr.Quality
			multi.TargetUpside = rr.Upside
			multi.MarketCapB = rr.MarketCapB
			multi.PiotroskiFScore = rr.PiotroskiFScore
			multi.Accruals = rr.Accruals
			multi.HasQualityMetrics = rr.HasQualityMetrics
		}
		if sr, ok := sentByMkt[inst.Market][inst.Symbol]; ok {
			multi.HasSentiment = true
			multi.SentimentScore = sr.Score
			multi.ABSAScore = sr.ABSAScore
			multi.TSZScore = sr.TSZScore
			multi.CSRank = sr.CSRank
			multi.Divergence = sr.Divergence
			multi.PropagatedScore = sr.Propagated
			multi.ABSASurprise = sr.ABSASurprise
			multi.ABSANovelty = sr.ABSANovelty
			multi.HighRiskCount = sr.HighRiskCount
			multi.SentMom = sr.SentMom
			multi.Disagreement = sr.Disagreement
		}
		if score, ok := microByMarket[inst.Market][inst.Symbol]; ok {
			multi.MicroScore, multi.HasMicro = score, true
		}
		if score, ok := smartByMarket[inst.Market][inst.Symbol]; ok {
			multi.SmartMoneyScore, multi.HasSmartMoney = score, true
		}
		if filing, ok := filingByMarket[inst.Market][inst.Symbol]; ok {
			multi.FilingChangeScore, multi.RiskToneDelta, multi.HasFilingDiff = filing.TextChangeScore, filing.RiskToneDelta, true
		}
		ar, hasAnom := anomByMkt[inst.Market][inst.Symbol]
		_, hasSnapHeat := snapMeta.HeatScores[inst.Symbol]
		if hasAnom || hasSnapHeat {
			multi.HasSectorFlow = true
			multi.SectorChangePct = snapMeta.SectorAvgChg[ind]
			if ht, ok := snapMeta.SectorAvgHt[ind]; ok && ht > 0 {
				multi.SectorHeatScore = ht
			} else {
				multi.SectorHeatScore = snapMeta.HeatScores[inst.Symbol]
			}
			multi.AnomalyScore = ar.Score
			multi.TurnoverZ = ar.TurnoverZ
			multi.AnomalyType = ar.AnomalyType
			multi.CLV = ar.CLV
			multi.ChipZ = ar.ChipZ
			multi.NewsResonance = ar.NewsResonance > 0
		}
		rawByMkt[inst.Market] = append(rawByMkt[inst.Market], rawCand{
			inst:    inst,
			metrics: m,
			comp:    comp,
			csIn: quantfactor.CrossSectionInput{
				Symbol:     inst.Symbol,
				Market:     inst.Market,
				Industry:   ind,
				MarketCap:  snapMeta.MarketCaps[inst.Symbol],
				Components: comp,
				Multi:      multi,
			},
		})
	}

	snaps := []factorSnap{}
	for _, mkt := range []string{"US", "HK", "CN"} {
		cands := rawByMkt[mkt]
		if len(cands) == 0 {
			continue
		}
		csInputs := make([]quantfactor.CrossSectionInput, len(cands))
		for i, c := range cands {
			csInputs[i] = c.csIn
		}
		csOut := quantfactor.ScoreCrossSection(csInputs, effWeightsByMkt[mkt], quantfactor.CrossSectionOptions{
			Mode: quantfactor.ModeCSNeutralV1,
		})
		for i, c := range cands {
			snaps = append(snaps, factorSnap{
				symbol: c.inst.Symbol, market: c.inst.Market, name: c.inst.Name,
				asOf: c.metrics.TradeDate, score: csOut[i].Score, metrics: c.metrics,
			})
		}
	}

	csRows := make([]quantfactor.CSRow, len(snaps))
	byMkt := map[string][]int{}
	for i, sn := range snaps {
		csRows[i] = quantfactor.CSRow{
			Symbol: sn.symbol, Market: sn.market, Return20: strictMetric(sn.metrics, "return20"),
			RSI14: strictMetric(sn.metrics, "rsi14"), VolumeRatio20: strictMetric(sn.metrics, "volumeRatio20"),
			DistanceHigh20: strictMetric(sn.metrics, "distanceHigh20"), Alpha101: sn.metrics.Alpha101,
		}
		byMkt[sn.market] = append(byMkt[sn.market], i)
	}
	// Run cross-section ranking per market independently so US/HK/CN never mix.
	for _, idxs := range byMkt {
		sub := make([]quantfactor.CSRow, len(idxs))
		for k, idx := range idxs {
			sub[k] = csRows[idx]
		}
		quantfactor.AttachCrossSection(sub)
		for k, idx := range idxs {
			csRows[idx] = sub[k]
		}
	}

	if len(snaps) > 0 {
		if err := s.persistFactorSnaps(ctx, snaps, csRows); err != nil {
			return nil, err
		}
		asOfToday := nowBeijing().Format("2006-01-02")
		SaveUniverseSnapshot(ctx, s.db, "", asOfToday, universe)
	}
	okItems := []map[string]any{}
	for i, sn := range snaps {
		okItems = append(okItems, map[string]any{
			"symbol": sn.symbol, "market": sn.market, "name": sn.name,
			"total": sn.score.Total, "riskLevel": sn.score.RiskLevel,
			"trendDirection": sn.score.TrendDirection,
			"scoringMode":    sn.score.ScoringMode,
			"neutralized":    sn.score.Neutralized,
			"alpha101Count":  sn.metrics.Alpha101N, "alpha158Count": sn.metrics.Alpha158N,
			"alphaCsCount": csRows[i].AlphaCsCount,
		})
	}
	sort.Slice(okItems, func(i, j int) bool {
		ti, _ := okItems[i]["total"].(float64)
		tj, _ := okItems[j]["total"].(float64)
		return ti > tj
	})
	failedCap := failed
	if len(failedCap) > 20 {
		failedCap = failedCap[:20]
	}
	payload := map[string]any{
		"asOf": beijingNow(), "profile": profile, "scoringMode": quantfactor.ModeCSNeutralV1,
		"prunedFactors": prunedByMkt,
		"symbolCount":   len(okItems), "failedCount": len(failed),
		"items": okItems, "failed": failedCap, "readModelVersion": readModelV,
	}
	if err := s.addReadmodel(ctx, "factors", mustJSON(payload)); err != nil {
		return nil, err
	}
	if err := s.putScheduled(ctx, "factors", payload, factorTTL); err != nil {
		return nil, err
	}
	overview := s.buildOverview(ctx, payload)
	if err := s.addReadmodel(ctx, "overview", mustJSON(overview)); err != nil {
		return nil, err
	}
	_ = s.putScheduled(ctx, "overview", overview, overviewTTL)
	return payload, nil
}

func strictMetric(m quantfactor.Metrics, key string) float64 {
	value, ok := m.GetStrict(key)
	if !ok {
		return 0
	}
	return value
}

func (s *Service) persistFactorSnaps(ctx context.Context, snaps []factorSnap, cs []quantfactor.CSRow) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	for i, sn := range snaps {
		asOf := sn.asOf
		if len(asOf) > 16 {
			asOf = asOf[:16]
		}
		alphaPayload := map[string]any{
			"alpha101Count": sn.metrics.Alpha101N,
			"alpha158Count": sn.metrics.Alpha158N,
			"alpha158Top":   quantfactor.TopAlpha(sn.metrics.Alpha158, 12),
		}
		if i < len(cs) && cs[i].AlphaCs != nil {
			alphaPayload["alphaCs"] = cs[i].AlphaCs
		}
		var snapshotID int64
		err := tx.QueryRowContext(ctx, `
SELECT snapshot_id FROM quant_factor_snapshot WHERE symbol = ? AND market = ? LIMIT 1`,
			sn.symbol, sn.market).Scan(&snapshotID)
		if err == nil && snapshotID > 0 {
			_, err = tx.ExecContext(ctx, `
UPDATE quant_factor_snapshot
SET as_of=?, score_total=?, risk_level=?, trend_direction=?,
    alpha101_count=?, alpha158_count=?, score_json=?, alpha_json=?, create_time=NOW()
WHERE snapshot_id=?`,
				asOf, sn.score.Total, sn.score.RiskLevel, sn.score.TrendDirection,
				sn.metrics.Alpha101N, sn.metrics.Alpha158N, mustJSON(sn.score), mustJSON(alphaPayload), snapshotID)
		} else {
			_, err = tx.ExecContext(ctx, `
INSERT INTO quant_factor_snapshot
(symbol, market, as_of, score_total, risk_level, trend_direction,
 alpha101_count, alpha158_count, score_json, alpha_json, create_time)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NOW())`,
				sn.symbol, sn.market, asOf, sn.score.Total, sn.score.RiskLevel, sn.score.TrendDirection,
				sn.metrics.Alpha101N, sn.metrics.Alpha158N, mustJSON(sn.score), mustJSON(alphaPayload))
		}
		if err != nil {
			return err
		}
		if shouldPersistAlphaLibrary() {
			if _, err = tx.ExecContext(ctx, `DELETE FROM quant_alpha101_value WHERE symbol=? AND market=?`, sn.symbol, sn.market); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `DELETE FROM quant_alpha158_value WHERE symbol=? AND market=?`, sn.symbol, sn.market); err != nil {
				return err
			}
			if err = batchInsertAlphaValues(ctx, tx, "quant_alpha101_value", sn.symbol, sn.market, asOf, sn.metrics.Alpha101); err != nil {
				return err
			}
			if err = batchInsertAlphaValues(ctx, tx, "quant_alpha158_value", sn.symbol, sn.market, asOf, sn.metrics.Alpha158); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}

func batchInsertAlphaValues(ctx context.Context, exec sqlExecer, table, symbol, market, asOf string, values map[string]float64) error {
	if len(values) == 0 {
		return nil
	}
	if table != "quant_alpha101_value" && table != "quant_alpha158_value" {
		return fmt.Errorf("invalid alpha table: %s", table)
	}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i := 0; i < len(keys); i += alphaInsertBatchSize {
		end := i + alphaInsertBatchSize
		if end > len(keys) {
			end = len(keys)
		}
		chunk := keys[i:end]
		var sb strings.Builder
		sb.WriteString("INSERT INTO ")
		sb.WriteString(table)
		sb.WriteString(" (symbol, market, as_of, factor_key, factor_value, create_time) VALUES ")
		args := make([]any, 0, len(chunk)*5)
		for j, k := range chunk {
			if j > 0 {
				sb.WriteString(",")
			}
			sb.WriteString("(?, ?, ?, ?, ?, NOW())")
			args = append(args, symbol, market, asOf, truncate(k, 32), values[k])
		}
		if _, err := exec.ExecContext(ctx, sb.String(), args...); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) buildOverview(ctx context.Context, factorScan map[string]any) map[string]any {
	board := s.latestReadmodel(ctx, "board")
	items, _ := board["items"].([]any)
	if len(items) > 16 {
		items = items[:16]
	}
	return map[string]any{
		"configured":       false,
		"asset":            map[string]any{"configured": false},
		"position":         map[string]any{"count": 0, "positions": []any{}},
		"factorScan":       factorScan,
		"board":            map[string]any{"count": board["count"], "asOf": board["asOf"], "items": items},
		"refreshTime":      beijingNow(),
		"readModelVersion": readModelV,
		"source":           "scheduled",
	}
}

func replaceAlphaForSignalExec(ctx context.Context, exec sqlExecer, symbol, market, asOf string, a101, a158 map[string]float64) error {
	if !shouldPersistAlphaLibrary() {
		return nil
	}
	if len(asOf) > 16 {
		asOf = asOf[:16]
	}
	if asOf == "" {
		asOf = strings.Split(beijingNow(), " ")[0]
	}
	if _, err := exec.ExecContext(ctx, `DELETE FROM quant_alpha101_value WHERE symbol=? AND market=?`, symbol, market); err != nil {
		return err
	}
	if _, err := exec.ExecContext(ctx, `DELETE FROM quant_alpha158_value WHERE symbol=? AND market=?`, symbol, market); err != nil {
		return err
	}
	if err := batchInsertAlphaValues(ctx, exec, "quant_alpha101_value", symbol, market, asOf, a101); err != nil {
		return err
	}
	if err := batchInsertAlphaValues(ctx, exec, "quant_alpha158_value", symbol, market, asOf, a158); err != nil {
		return err
	}
	return nil
}
