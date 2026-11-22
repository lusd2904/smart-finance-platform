package store

import (
	"context"
	"database/sql"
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
		return map[string]any{
			"ok": false, "engine": factorqc.EngineVersion, "market": market,
			"message": err.Error(), "items": []any{}, "saved": 0,
		}, nil
	}
	raw := make(map[string][]factorqc.OHLCVBar, len(fetched))
	for sym, bars := range fetched {
		rows := make([]factorqc.OHLCVBar, 0, len(bars))
		for _, b := range bars {
			rows = append(rows, factorqc.OHLCVBar{
				Date:   b.Date,
				Open:   b.Open,
				High:   b.High,
				Low:    b.Low,
				Close:  b.Close,
				Volume: b.Volume,
			})
		}
		raw[sym] = rows
	}
	panel := factorqc.KlinesOHLCVToPanel(raw)
	report := factorqc.ComputeReport(panel, market)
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

func persistQCWithDB(ctx context.Context, db dbExecQuerier, report factorqc.Report) (int, error) {
	saved := 0
	for _, item := range report.Items {
		payload := map[string]any{
			"engine":          report.Engine,
			"family":          item.Family,
			"quantiles":       item.Quantiles,
			"icPositiveRatio": item.ICPositiveRatio,
			"tStat":           item.TStat,
			"pValue":          item.PValue,
			"turnover":        item.Turnover,
			"ok":              item.OK,
		}
		var qcID int64
		err := db.QueryRowContext(ctx, `
SELECT qc_id FROM quant_factor_qc WHERE factor_key=? AND market=? AND horizon=? AND as_of=?`,
			item.FactorKey, report.Market, item.Horizon, report.AsOf).Scan(&qcID)
		if err == nil && qcID > 0 {
			_, err = db.ExecContext(ctx, `
UPDATE quant_factor_qc
SET factor_label=?, ic_mean=?, ic_std=?, ir=?, spread=?, sample_dates=?, symbol_count=?,
    as_of=?, quantile_json=?, payload_json=?, create_time=NOW()
WHERE qc_id=?`,
				item.FactorLabel, item.ICMean, item.ICStd, item.IR, item.Spread,
				item.SampleDates, item.SymbolCount, report.AsOf,
				mustJSON(item.Quantiles), mustJSON(payload), qcID)
		} else if err == sql.ErrNoRows {
			_, err = db.ExecContext(ctx, `
INSERT INTO quant_factor_qc
(factor_key, factor_label, market, horizon, ic_mean, ic_std, ir, spread,
 sample_dates, symbol_count, as_of, quantile_json, payload_json, create_time)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NOW())
ON DUPLICATE KEY UPDATE
 factor_label=VALUES(factor_label), ic_mean=VALUES(ic_mean), ic_std=VALUES(ic_std),
 ir=VALUES(ir), spread=VALUES(spread), sample_dates=VALUES(sample_dates),
 symbol_count=VALUES(symbol_count), as_of=VALUES(as_of),
 quantile_json=VALUES(quantile_json), payload_json=VALUES(payload_json),
 create_time=NOW()`,
				item.FactorKey, item.FactorLabel, report.Market, item.Horizon,
				item.ICMean, item.ICStd, item.IR, item.Spread,
				item.SampleDates, item.SymbolCount, report.AsOf,
				mustJSON(item.Quantiles), mustJSON(payload))
		}
		if err != nil {
			return saved, err
		}
		saved++
	}
	return saved, nil
}
