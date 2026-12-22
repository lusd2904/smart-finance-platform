package store

import (
	"context"
	"database/sql"
	"math"
	"strings"
)

type minuteBar struct {
	open, high, low, close, volume, turnover float64
}

type microstructureMetrics struct {
	barCount                                int
	open30Ret, close30Ret, divergence       float64
	vwap, vwapDevPct, vwapSupportRatio      float64
	realizedJumpVol, volumeConcentrationHHI float64
	microScore                              float64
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
	rows, err := s.db.QueryContext(ctx, `SELECT symbol,bar_time,COALESCE(open_price,0),COALESCE(high_price,0),COALESCE(low_price,0),COALESCE(close_price,0),COALESCE(volume,0),COALESCE(turnover,0) FROM market_price_history_minute WHERE market=? AND trade_date=? ORDER BY symbol,bar_time ASC`, market, tradeDate)
	if err != nil {
		if isMicroTableMissing(err) {
			return microSkipped(market, tradeDate, "market_price_history_minute missing"), nil
		}
		return nil, err
	}
	grouped := make(map[string][]minuteBar)
	for rows.Next() {
		var symbol string
		var barTime interface{}
		var bar minuteBar
		if err := rows.Scan(&symbol, &barTime, &bar.open, &bar.high, &bar.low, &bar.close, &bar.volume, &bar.turnover); err != nil {
			_ = rows.Close()
			return nil, err
		}
		grouped[symbol] = append(grouped[symbol], bar)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	result := map[string]interface{}{"market": market, "tradeDate": tradeDate, "symbols": 0, "skippedSymbols": 0}
	for symbol, bars := range grouped {
		metrics := calculateMicrostructure(bars)
		if metrics.barCount < 4 {
			result["skippedSymbols"] = result["skippedSymbols"].(int) + 1
			continue
		}
		_, err = s.db.ExecContext(ctx, `INSERT INTO market_microstructure_daily(market,symbol,trade_date,open30_ret,close30_ret,open_close_div,vwap_dev_pct,vwap_support_ratio,realized_jump_vol,vol_concentration_hhi,micro_score,bar_count) VALUES(?,?,?,?,?,?,?,?,?,?,?,?) ON DUPLICATE KEY UPDATE open30_ret=VALUES(open30_ret),close30_ret=VALUES(close30_ret),open_close_div=VALUES(open_close_div),vwap_dev_pct=VALUES(vwap_dev_pct),vwap_support_ratio=VALUES(vwap_support_ratio),realized_jump_vol=VALUES(realized_jump_vol),vol_concentration_hhi=VALUES(vol_concentration_hhi),micro_score=VALUES(micro_score),bar_count=VALUES(bar_count),update_time=NOW()`, market, symbol, tradeDate, metrics.open30Ret, metrics.close30Ret, metrics.divergence, metrics.vwapDevPct, metrics.vwapSupportRatio, metrics.realizedJumpVol, metrics.volumeConcentrationHHI, metrics.microScore, metrics.barCount)
		if err != nil {
			if isMicroTableMissing(err) {
				result["skipped"] = true
				result["reason"] = "market_microstructure_daily missing"
				return result, nil
			}
			return nil, err
		}
		result["symbols"] = result["symbols"].(int) + 1
	}
	if len(grouped) == 0 {
		result["skipped"] = true
		result["reason"] = "no minute data"
	}
	return result, nil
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
	if firstOpen > 0 {
		m.open30Ret = (bars[openEnd].close/firstOpen - 1) * 100
	}
	last := bars[len(bars)-1].close
	closeStart := max(0, len(bars)-30)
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
