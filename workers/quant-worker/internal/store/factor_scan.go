package store

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

const alphaInsertBatchSize = 200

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
	modelWeightsByMkt := map[string]map[string]float64{}
	for _, inst := range universe {
		if _, ok := modelWeightsByMkt[inst.Market]; !ok {
			modelWeightsByMkt[inst.Market] = quantfactor.LoadActiveModelWeights(ctx, s.db, inst.Market)
		}
	}

	items := make([]symbolMarket, 0, len(universe))
	for _, inst := range universe {
		items = append(items, symbolMarket{inst.Symbol, inst.Market})
	}
	klines, skipped := s.prefetchKlines(ctx, items, "-1y", 320)
	skipSet := map[string]bool{}
	for _, m := range skipped {
		skipSet[m] = true
	}

	snaps := []factorSnap{}
	failed := []map[string]string{}
	for _, inst := range universe {
		if skipSet[inst.Market] {
			failed = append(failed, map[string]string{"symbol": inst.Symbol, "reason": "K线拉取失败"})
			continue
		}
		effCfg := quantfactor.MergeEvalConfig(profile, inst.Market, modelWeightsByMkt[inst.Market], cfg)
		weights := quantfactor.MergeProfileConfig(profile, effCfg)
		bars := toFactorBars(klines[inst.Symbol+"|"+inst.Market])
		res := quantfactor.ComputeFromKlines(bars, profile, weights, inst.Market)
		if !res.OK {
			failed = append(failed, map[string]string{"symbol": inst.Symbol, "reason": res.Reason})
			continue
		}
		snaps = append(snaps, factorSnap{
			symbol: inst.Symbol, market: inst.Market, name: inst.Name,
			asOf: res.Metrics.TradeDate, score: res.Score, metrics: res.Metrics,
		})
	}

	csRows := make([]quantfactor.CSRow, len(snaps))
	byMkt := map[string][]int{}
	for i, sn := range snaps {
		csRows[i] = quantfactor.CSRow{
			Symbol: sn.symbol, Market: sn.market, Return20: sn.metrics.Get("return20", 0),
			RSI14: sn.metrics.Get("rsi14", 0), VolumeRatio20: sn.metrics.Get("volumeRatio20", 0),
			DistanceHigh20: sn.metrics.Get("distanceHigh20", 0), Alpha101: sn.metrics.Alpha101,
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
		"asOf": beijingNow(), "profile": profile,
		"symbolCount": len(okItems), "failedCount": len(failed),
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
