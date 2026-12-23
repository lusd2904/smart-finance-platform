package store

import (
	"context"
	"database/sql"
	"math"
	"strings"
	"time"
)

const (
	minMicrostructureBars = 60
	microFlushBatchSize   = 100
)

type minuteBar struct {
	barTime                        time.Time
	hasTime                        bool
	open, high, low, close, volume float64
}

type microstructureMetrics struct {
	barCount                                 int
	open30Ret, close30Ret, divergence        float64
	vwap, vwapDevPct, vwapSupportRatio       float64
	realizedJumpVol, volumeConcentrationHHI  float64
	microScore                               float64
}

type microRow struct {
	symbol  string
	metrics microstructureMetrics
}

// ComputeMicrostructureDaily calculates minute-level market structure per
// symbol and idempotently stores results when the destination table exists.
func (s *Service) ComputeMicrostructureDaily(ctx context.Context, market, tradeDate string) (map[string]interface{}, error) {
	market = strings.ToUpper(strings.TrimSpace(market))
	markets := []string{market}
	if market == "" || market == "ALL" {
		markets = []string{"US", "HK", "CN"}
	}
	results := make(map[string]interface{}, len(markets))
	for _, current := range markets {
		result, err := s.computeMicrostructureMarket(ctx, current, tradeDate)
		if err != nil {
			return nil, err
		}
		results[current] = result
	}
	if len(markets) == 1 {
		return results[markets[0]].(map[string]interface{}), nil
	}
	return map[string]interface{}{"markets": results}, nil
}

func (s *Service) computeMicrostructureMarket(ctx context.Context, market, tradeDate string) (map[string]interface{}, error) {
	if s == nil || s.db == nil {
		return map[string]interface{}{"market": market, "tradeDate": tradeDate, "skipped": true, "reason": "database unavailable"}, nil
	}
	if tradeDate == "" {
		var latest sql.NullString
		err := s.db.QueryRowContext(ctx, `SELECT MAX(trade_date) FROM market_price_history_minute WHERE market=?`, market).Scan(&latest)
		if err != nil {
			if isMicroTableMissing(err) {
				return microSkipped(market, tradeDate, "market_price_history_minute missing"), nil
			}
			return nil, err
		}
		if latest.Valid {
			tradeDate = latest.String
		}
	}
	if tradeDate == "" {
		return microSkipped(market, tradeDate, "no minute data"), nil
	}
	// D4-01: market_price_history_minute does not carry a turnover column; stream by
	// (symbol, bar_time ASC) so only one symbol's bars reside in memory at a time.
	rows, err := s.db.QueryContext(ctx, `SELECT symbol,bar_time,COALESCE(open_price,0),COALESCE(high_price,0),COALESCE(low_price,0),COALESCE(close_price,0),COALESCE(volume,0) FROM market_price_history_minute WHERE market=? AND trade_date=? ORDER BY symbol,bar_time ASC`, market, tradeDate)
	if err != nil {
		if isMicroTableMissing(err) {
			return microSkipped(market, tradeDate, "market_price_history_minute missing"), nil
		}
		return nil, err
	}

	result := map[string]interface{}{"market": market, "tradeDate": tradeDate, "symbols": 0, "skippedSymbols": 0}
	var (
		currentSymbol string
		currentBars   []minuteBar
		pending       = make([]microRow, 0, microFlushBatchSize)
		seenAny       bool
		written       int
		skipped       int
	)

	finishSymbol := func() (bool, error) {
		if currentSymbol == "" || len(currentBars) == 0 {
			return false, nil
		}
		metrics := calculateMicrostructure(currentBars)
		currentBars = currentBars[:0]
		if metrics.barCount < minMicrostructureBars {
			skipped++
			return false, nil
		}
		pending = append(pending, microRow{symbol: currentSymbol, metrics: metrics})
		if len(pending) >= microFlushBatchSize {
			missing, ferr := s.flushMicroBatch(ctx, market, tradeDate, pending)
			if ferr != nil {
				return false, ferr
			}
			if missing {
				return true, nil
			}
			written += len(pending)
			pending = pending[:0]
		}
		return false, nil
	}

	for rows.Next() {
		var symbol string
		var rawBarTime interface{}
		var bar minuteBar
		if err := rows.Scan(&symbol, &rawBarTime, &bar.open, &bar.high, &bar.low, &bar.close, &bar.volume); err != nil {
			_ = rows.Close()
			return nil, err
		}
		bar.barTime, bar.hasTime = parseBarTime(rawBarTime)
		seenAny = true
		if currentSymbol != "" && symbol != currentSymbol {
			missing, ferr := finishSymbol()
			if ferr != nil {
				_ = rows.Close()
				return nil, ferr
			}
			if missing {
				_ = rows.Close()
				result["symbols"] = written
				result["skippedSymbols"] = skipped
				result["skipped"] = true
				result["reason"] = "market_microstructure_daily missing"
				return result, nil
			}
		}
		currentSymbol = symbol
		currentBars = append(currentBars, bar)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()

	if currentSymbol != "" && len(currentBars) > 0 {
		missing, ferr := finishSymbol()
		if ferr != nil {
			return nil, ferr
		}
		if missing {
			result["symbols"] = written
			result["skippedSymbols"] = skipped
			result["skipped"] = true
			result["reason"] = "market_microstructure_daily missing"
			return result, nil
		}
	}
	if len(pending) > 0 {
		missing, ferr := s.flushMicroBatch(ctx, market, tradeDate, pending)
		if ferr != nil {
			return nil, ferr
		}
		if missing {
			result["symbols"] = written
			result["skippedSymbols"] = skipped
			result["skipped"] = true
			result["reason"] = "market_microstructure_daily missing"
			return result, nil
		}
		written += len(pending)
	}

	result["symbols"] = written
	result["skippedSymbols"] = skipped
	if !seenAny {
		result["skipped"] = true
		result["reason"] = "no minute data"
	}
	return result, nil
}

func (s *Service) flushMicroBatch(ctx context.Context, market, tradeDate string, batch []microRow) (tableMissing bool, err error) {
	if len(batch) == 0 {
		return false, nil
	}
	var sb strings.Builder
	sb.WriteString(`INSERT INTO market_microstructure_daily(market,symbol,trade_date,open30_ret,close30_ret,open_close_div,vwap_dev_pct,vwap_support_ratio,realized_jump_vol,vol_concentration_hhi,micro_score,bar_count) VALUES `)
	args := make([]interface{}, 0, len(batch)*12)
	for i, item := range batch {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString(`(?,?,?,?,?,?,?,?,?,?,?,?)`)
		m := item.metrics
		args = append(args, market, item.symbol, tradeDate, m.open30Ret, m.close30Ret, m.divergence, m.vwapDevPct, m.vwapSupportRatio, m.realizedJumpVol, m.volumeConcentrationHHI, m.microScore, m.barCount)
	}
	sb.WriteString(` ON DUPLICATE KEY UPDATE open30_ret=VALUES(open30_ret),close30_ret=VALUES(close30_ret),open_close_div=VALUES(open_close_div),vwap_dev_pct=VALUES(vwap_dev_pct),vwap_support_ratio=VALUES(vwap_support_ratio),realized_jump_vol=VALUES(realized_jump_vol),vol_concentration_hhi=VALUES(vol_concentration_hhi),micro_score=VALUES(micro_score),bar_count=VALUES(bar_count),update_time=NOW()`)
	if _, err := s.db.ExecContext(ctx, sb.String(), args...); err != nil {
		if isMicroTableMissing(err) {
			return true, nil
		}
		return false, err
	}
	return false, nil
}

func parseBarTime(raw interface{}) (time.Time, bool) {
	switch v := raw.(type) {
	case time.Time:
		if v.IsZero() {
			return time.Time{}, false
		}
		return v, true
	case []byte:
		return parseBarTimeString(string(v))
	case string:
		return parseBarTimeString(v)
	default:
		return time.Time{}, false
	}
}

func parseBarTimeString(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		time.RFC3339,
		"2006-01-02T15:04:05",
		"15:04:05",
		"15:04",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func calculateMicrostructure(bars []minuteBar) microstructureMetrics {
	m := microstructureMetrics{barCount: len(bars)}
	if len(bars) == 0 {
		return m
	}
	firstOpen := bars[0].open
	if firstOpen <= 0 {
		firstOpen = bars[0].close
	}
	openEnd := min(29, len(bars)-1)
	closeStart := max(0, len(bars)-30)
	if bars[0].hasTime && bars[len(bars)-1].hasTime {
		// Use actual bar_time timestamps for the first/last 30-minute trading windows.
		openCutoff := bars[0].barTime.Add(30 * time.Minute)
		openEnd = 0
		for i := range bars {
			if bars[i].hasTime && !bars[i].barTime.After(openCutoff) {
				openEnd = i
			}
		}
		closeCutoff := bars[len(bars)-1].barTime.Add(-30 * time.Minute)
		closeStart = len(bars) - 1
		for i := range bars {
			if bars[i].hasTime && !bars[i].barTime.Before(closeCutoff) {
				closeStart = i
				break
			}
		}
	}
	if firstOpen > 0 {
		m.open30Ret = (bars[openEnd].close/firstOpen - 1) * 100
	}
	last := bars[len(bars)-1].close
	base := bars[closeStart].close
	if base > 0 {
		m.close30Ret = (last/base - 1) * 100
	}
	m.divergence = m.close30Ret - m.open30Ret

	volumeSum, typicalVolume, concentration, support, cumulativeVolume, cumulativeTypical := 0.0, 0.0, 0.0, 0, 0.0, 0.0
	for _, b := range bars {
		if b.volume <= 0 {
			continue
		}
		typical := b.close
		if b.high > 0 && b.low > 0 {
			typical = (b.high + b.low + b.close) / 3
		}
		volumeSum += b.volume
		typicalVolume += typical * b.volume
		cumulativeVolume += b.volume
		cumulativeTypical += typical * b.volume
		if b.close > cumulativeTypical/cumulativeVolume {
			support++
		}
	}
	if volumeSum > 0 {
		m.vwap = typicalVolume / volumeSum
		if m.vwap > 0 {
			m.vwapDevPct = (last - m.vwap) / m.vwap * 100
		}
		m.vwapSupportRatio = float64(support) / float64(len(bars))
		for _, b := range bars {
			if b.volume > 0 {
				share := b.volume / volumeSum
				concentration += share * share
			}
		}
	}
	m.volumeConcentrationHHI = concentration
	rv, bv := 0.0, 0.0
	returns := make([]float64, 0, len(bars)-1)
	for i := 1; i < len(bars); i++ {
		if bars[i-1].close > 0 && bars[i].close > 0 {
			r := math.Log(bars[i].close / bars[i-1].close)
			returns = append(returns, r)
			rv += r * r
		}
	}
	for i := 1; i < len(returns); i++ {
		bv += math.Abs(returns[i]) * math.Abs(returns[i-1])
	}
	bv *= math.Pi / 2
	m.realizedJumpVol = math.Sqrt(math.Max(0, rv-bv))
	m.microScore = math.Max(-50, math.Min(50, 2*m.close30Ret+20*(2*m.vwapSupportRatio-1)-30*math.Max(0, m.volumeConcentrationHHI-0.15)-100*math.Max(0, m.realizedJumpVol-0.02)))
	return m
}

func microSkipped(market, date, reason string) map[string]interface{} {
	return map[string]interface{}{"market": market, "tradeDate": date, "skipped": true, "reason": reason}
}

func isMicroTableMissing(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "doesn't exist") || strings.Contains(m, "does not exist") || strings.Contains(m, "no such table")
}

func isMissingTable(err error) bool { return isMicroTableMissing(err) }
