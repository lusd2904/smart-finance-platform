package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
	"github.com/lusd2904/smart-finance-platform/workers/quant-worker/internal/factorqc"
)

type dbExecQuerier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (s *Service) RunFactorQC(ctx context.Context, market string) (map[string]any, error) {
	market = strings.ToUpper(strings.TrimSpace(market))
	if market == "" {
		market = "US"
	}
	today := nowBeijing().Format("2006-01-02")
	insts := LoadPointInTimeUniverse(ctx, s.db, market, today)
	SaveUniverseSnapshot(ctx, s.db, market, today, quantfactor.UniverseForMarket(market))
	symbols := make([]string, 0, len(insts))
	for _, inst := range insts {
		symbols = append(symbols, inst.Symbol)
	}
	fetched, err := s.reader.QueryDailyManyValues(ctx, market, symbols, "-280d", 260)
	if err != nil {
		return nil, fmt.Errorf("query daily klines (%s): %w", market, err)
	}
	raw := make(map[string][]factorqc.OHLCVBar, len(fetched))
	for sym, bars := range fetched {
		rows := make([]factorqc.OHLCVBar, 0, len(bars))
		for _, b := range bars {
			rows = append(rows, factorqc.OHLCVBar{
				Date:     b.Date,
				Open:     b.Open,
				High:     b.High,
				Low:      b.Low,
				Close:    b.Close,
				Volume:   b.Volume,
				Turnover: b.Turnover,
			})
		}
		raw[sym] = rows
	}
	panel := factorqc.KlinesOHLCVToPanel(raw)
	enrichQCPanel(ctx, s.db, market, &panel)
	weights, _ := quantfactor.LoadEffectiveWeightsWithQC(ctx, s.db, market, nil)
	report := factorqc.ComputeReportWithWeights(panel, market, weights)
	hist := loadQCHistoryMap(ctx, s.db, market)
	report.Items = factorqc.EvaluatePruning(report.Items, report.AsOf, hist)
	saved := 0
	if len(report.Items) > 0 {
		n, err := s.persistQC(ctx, report)
		if err != nil {
			return nil, err
		}
		saved = n
		report.Saved = n
	}
	return map[string]any{
		"ok": report.OK, "engine": report.Engine, "market": report.Market,
		"asOf": report.AsOf, "symbolCount": report.SymbolCount,
		"itemCount": report.ItemCount, "okCount": report.OKCount,
		"periods": report.Periods, "message": report.Message,
		"items": report.Items, "saved": saved,
	}, nil
}

func loadQCHistoryMap(ctx context.Context, db *sql.DB, market string) map[string][]factorqc.HistoryPoint {
	out := map[string][]factorqc.HistoryPoint{}
	if db == nil {
		return out
	}
	rows, err := db.QueryContext(ctx, `
SELECT factor_key, horizon, as_of, ic_mean, t_stat, spread
FROM quant_factor_qc_history
WHERE market = ?
ORDER BY as_of ASC, id ASC`, strings.ToUpper(strings.TrimSpace(market)))
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var fk, asOf string
		var horizon int
		var ic, tStat, spread sql.NullFloat64
		if rows.Scan(&fk, &horizon, &asOf, &ic, &tStat, &spread) != nil {
			continue
		}
		var pt factorqc.HistoryPoint
		pt.AsOf = asOf
		if ic.Valid {
			v := ic.Float64
			pt.ICMean = &v
		}
		if tStat.Valid {
			v := tStat.Float64
			pt.TStat = &v
		}
		if spread.Valid {
			v := spread.Float64
			pt.Spread = &v
		}
		k := fmt.Sprintf("%s|%d", fk, horizon)
		out[k] = append(out[k], pt)
	}
	return out
}

// persistQC 在单个事务中写入整份 QC 报告（P7：避免部分写入导致报告不一致）。
// 逐条 SELECT+UPDATE/INSERT 的 N+1 仍保留（依赖唯一键语义），后续可改为批量 INSERT ... ON DUPLICATE KEY UPDATE。
func (s *Service) persistQC(ctx context.Context, report factorqc.Report) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	n, err := persistQCWithDB(ctx, tx, report)
	if err != nil {
		_ = tx.Rollback()
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return n, nil
}

const qcUpsertBatchSize = 50

func persistQCWithDB(ctx context.Context, db dbExecQuerier, report factorqc.Report) (int, error) {
	if len(report.Items) == 0 {
		return 0, nil
	}
	saved := 0
	for start := 0; start < len(report.Items); start += qcUpsertBatchSize {
		end := start + qcUpsertBatchSize
		if end > len(report.Items) {
			end = len(report.Items)
		}
		if err := upsertQCBatch(ctx, db, report, report.Items[start:end]); err != nil {
			return saved, err
		}
		if report.AsOf != "" {
			if err := upsertQCHistoryBatch(ctx, db, report, report.Items[start:end]); err != nil {
				return saved, err
			}
		}
		saved += end - start
	}
	return saved, nil
}

func effectiveWeightMult(item factorqc.Item) float64 {
	if item.WeightMult != nil {
		return *item.WeightMult
	}
	return 1.0
}

func effectiveQCStatus(item factorqc.Item) string {
	if item.QCStatus != "" {
		return item.QCStatus
	}
	return factorqc.QCStatusActive
}

func upsertQCBatch(ctx context.Context, db dbExecQuerier, report factorqc.Report, items []factorqc.Item) error {
	placeholders := make([]string, len(items))
	args := make([]any, 0, len(items)*18)
	for i, item := range items {
		qcStatus := effectiveQCStatus(item)
		wMult := effectiveWeightMult(item)
		payload := map[string]any{
			"engine":          report.Engine,
			"family":          item.Family,
			"quantiles":       item.Quantiles,
			"icPositiveRatio": item.ICPositiveRatio,
			"tStat":           item.TStat,
			"pValue":          item.PValue,
			"turnover":        item.Turnover,
			"ok":              item.OK,
			"qcStatus":        qcStatus,
			"weightMult":      wMult,
			"rollingIcMean":   item.RollingICMean,
			"failStreak":      item.FailStreak,
			"statusReason":    item.StatusReason,
		}
		placeholders[i] = "(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NOW())"
		args = append(args,
			item.FactorKey, item.FactorLabel, report.Market, item.Horizon,
			item.ICMean, item.ICStd, item.IR, item.Spread,
			item.SampleDates, item.SymbolCount, report.AsOf,
			mustJSON(item.Quantiles), mustJSON(payload),
			qcStatus, wMult, item.RollingICMean, item.FailStreak, item.StatusReason,
		)
	}
	query := `
INSERT INTO quant_factor_qc
(factor_key, factor_label, market, horizon, ic_mean, ic_std, ir, spread,
 sample_dates, symbol_count, as_of, quantile_json, payload_json,
 qc_status, weight_mult, rolling_ic_mean, fail_streak, status_reason, create_time)
VALUES ` + strings.Join(placeholders, ",") + `
ON DUPLICATE KEY UPDATE
 factor_label=VALUES(factor_label), ic_mean=VALUES(ic_mean), ic_std=VALUES(ic_std),
 ir=VALUES(ir), spread=VALUES(spread), sample_dates=VALUES(sample_dates),
 symbol_count=VALUES(symbol_count), as_of=VALUES(as_of),
 quantile_json=VALUES(quantile_json), payload_json=VALUES(payload_json),
 qc_status=VALUES(qc_status), weight_mult=VALUES(weight_mult),
 rolling_ic_mean=VALUES(rolling_ic_mean), fail_streak=VALUES(fail_streak),
 status_reason=VALUES(status_reason), create_time=NOW()`
	_, err := db.ExecContext(ctx, query, args...)
	return err
}

func upsertQCHistoryBatch(ctx context.Context, db dbExecQuerier, report factorqc.Report, items []factorqc.Item) error {
	placeholders := make([]string, len(items))
	args := make([]any, 0, len(items)*14)
	for i, item := range items {
		placeholders[i] = "(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NOW())"
		args = append(args,
			item.FactorKey, item.FactorLabel, item.Family, report.Market, item.Horizon, report.AsOf,
			item.ICMean, item.IR, item.TStat, item.Spread, item.Turnover,
			item.SampleDates, effectiveQCStatus(item), effectiveWeightMult(item),
		)
	}
	query := `
INSERT INTO quant_factor_qc_history
(factor_key, factor_label, family, market, horizon, as_of,
 ic_mean, ir, t_stat, spread, turnover, sample_dates, qc_status, weight_mult, create_time)
VALUES ` + strings.Join(placeholders, ",") + `
ON DUPLICATE KEY UPDATE
 factor_label=VALUES(factor_label), family=VALUES(family),
 ic_mean=VALUES(ic_mean), ir=VALUES(ir), t_stat=VALUES(t_stat),
 spread=VALUES(spread), turnover=VALUES(turnover),
 sample_dates=VALUES(sample_dates), qc_status=VALUES(qc_status),
 weight_mult=VALUES(weight_mult)`
	_, err := db.ExecContext(ctx, query, args...)
	return err
}
