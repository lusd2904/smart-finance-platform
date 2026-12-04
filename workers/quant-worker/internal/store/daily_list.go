package store

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/quantfactor"
	tradeexec "github.com/lusd2904/smart-finance-platform/services/trade-exec"
	"github.com/lusd2904/smart-finance-platform/workers/quant-worker/internal/calendar"
)

func (s *Service) RunDailyListScan(ctx context.Context, payload map[string]any) (map[string]any, error) {
	override := payloadString(payload, "profile")
	userID := payloadInt(payload, "userId")
	if userID > 0 {
		profile := s.resolveProfile(ctx, userID, override)
		return s.scanDailyListUser(ctx, userID, profile)
	}
	now := time.Now()
	if !tradeexec.IsTradingDay("CN", now) && !tradeexec.IsTradingDay("HK", now) && !tradeexec.IsTradingDay("US", now) {
		return map[string]any{"skipped": true, "reason": "non_trading_day", "message": "全市场非交易日跳过"}, nil
	}
	users, err := s.watchlistUsers(ctx)
	if err != nil {
		return nil, err
	}
	results := []map[string]any{}
	for _, uid := range users {
		profile := s.resolveProfile(ctx, uid, override)
		one, err := s.scanDailyListUser(ctx, uid, profile)
		if err != nil {
			results = append(results, map[string]any{"userId": uid, "error": err.Error()})
			continue
		}
		results = append(results, one)
	}
	return map[string]any{"skipped": false, "userCount": len(users), "results": results}, nil
}

func (s *Service) scanDailyListUser(ctx context.Context, userID int, profile string) (map[string]any, error) {
	now := time.Now()
	scanDate := calendar.TodayCN(now)
	defaultTradeDate := calendar.NextCNTradingDay(scanDate)

	watch, err := s.enabledWatchlist(ctx, userID)
	if err != nil {
		return nil, err
	}
	if len(watch) > maxScanSyms {
		watch = watch[:maxScanSyms]
	}
	if len(watch) == 0 {
		return s.upsertDailyList(ctx, userID, scanDate, defaultTradeDate, profile, "empty", "自选为空，未生成清单", nil, nil, nil)
	}

	activeWatch := make([]watchItem, 0, len(watch))
	for _, w := range watch {
		if tradeexec.IsTradingDay(w.Market, now) {
			activeWatch = append(activeWatch, w)
		}
	}
	if len(activeWatch) == 0 {
		return s.upsertDailyList(ctx, userID, scanDate, defaultTradeDate, profile, "skipped", "自选标的所属市场今日均非交易日，不生成可交易清单", nil, nil, nil)
	}

	cfg := s.loadProfileConfig(ctx, profile, userID)
	pairs := make([]symbolMarket, 0, len(activeWatch))
	nameMap := map[string]string{}
	itemTradeDates := map[string]string{}
	modelWeightsByMkt := map[string]map[string]float64{}
	for _, w := range activeWatch {
		pairs = append(pairs, symbolMarket{w.Symbol, w.Market})
		nameMap[w.Symbol+"|"+w.Market] = w.Name
		itemTradeDates[w.Symbol+"|"+w.Market] = tradeexec.NextTradingDay(w.Market, now).Format("2006-01-02")
		if _, ok := modelWeightsByMkt[w.Market]; !ok {
			modelWeightsByMkt[w.Market] = quantfactor.LoadActiveModelWeights(ctx, s.db, w.Market)
		}
	}
	listTradeDate := tradeexec.NextTradingDay(activeWatch[0].Market, now)

	klines, _ := s.prefetchKlines(ctx, pairs, "-1y", 320)
	buys := []quantfactor.Signal{}
	for _, w := range activeWatch {
		evalCfg := quantfactor.MergeEvalConfig(profile, w.Market, modelWeightsByMkt[w.Market], cfg)
		sig := quantfactor.EvaluateSymbol(w.Symbol, w.Market, profile, toFactorBars(klines[w.Symbol+"|"+w.Market]), evalCfg)
		if strings.EqualFold(sig.Signal, "BUY") {
			buys = append(buys, sig)
		}
	}
	if len(buys) == 0 {
		return s.upsertDailyList(ctx, userID, scanDate, listTradeDate, profile, "empty", "策略无买入标的，静默不生成可交易清单", nil, nameMap, itemTradeDates)
	}
	return s.upsertDailyList(ctx, userID, scanDate, listTradeDate, profile, "open",
		"已生成 "+itoa(len(buys))+" 只次日标的", buys, nameMap, itemTradeDates)
}

func (s *Service) upsertDailyList(ctx context.Context, userID int, scanDate, tradeDate time.Time, profile, status, message string, buys []quantfactor.Signal, nameMap map[string]string, itemTradeDates map[string]string) (map[string]any, error) {
	scanS := calendar.FormatDate(scanDate)
	tradeS := tradeDate.Format("2006-01-02")
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	var listID int64
	err = tx.QueryRowContext(ctx, `
SELECT list_id FROM quant_daily_list WHERE user_id = ? AND trade_date = ? FOR UPDATE`, userID, tradeS).Scan(&listID)
	if err == sql.ErrNoRows {
		res, err := tx.ExecContext(ctx, `
INSERT INTO quant_daily_list
(user_id, scan_date, trade_date, profile, status, auto_enabled, item_count, message, create_time, update_time)
VALUES (?, ?, ?, ?, ?, '0', ?, ?, NOW(), NOW())`,
			userID, scanS, tradeS, profile, status, len(buys), message)
		if err != nil {
			return nil, err
		}
		listID, _ = res.LastInsertId()
	} else if err != nil {
		return nil, err
	} else {
		if _, err := tx.ExecContext(ctx, `
UPDATE quant_daily_list
SET scan_date=?, profile=?, status=?, item_count=?, message=?, update_time=NOW()
WHERE list_id=?`, scanS, profile, status, len(buys), message, listID); err != nil {
			return nil, err
		}
	}

	protected := map[string]struct{}{}
	protectedCount := 0
	pRows, err := tx.QueryContext(ctx, `
SELECT symbol, market FROM quant_daily_list_item
WHERE list_id=? AND status IN ('queued','submitting','submitted','filled','unknown')`, listID)
	if err != nil {
		return nil, err
	}
	for pRows.Next() {
		var sym, mkt string
		if scanErr := pRows.Scan(&sym, &mkt); scanErr != nil {
			_ = pRows.Close()
			return nil, scanErr
		}
		protected[strings.ToUpper(strings.TrimSpace(sym))+"|"+strings.ToUpper(strings.TrimSpace(mkt))] = struct{}{}
		protectedCount++
	}
	if err := pRows.Err(); err != nil {
		_ = pRows.Close()
		return nil, err
	}
	_ = pRows.Close()

	if _, err := tx.ExecContext(ctx, `
DELETE FROM quant_daily_list_item
WHERE list_id=? AND status NOT IN ('queued','submitting','submitted','filled','unknown')`, listID); err != nil {
		return nil, err
	}
	items := []map[string]any{}
	for _, sig := range buys {
		key := strings.ToUpper(strings.TrimSpace(sig.Symbol)) + "|" + strings.ToUpper(strings.TrimSpace(sig.Market))
		if _, exists := protected[key]; exists {
			continue
		}
		name := ""
		if nameMap != nil {
			name = nameMap[sig.Symbol+"|"+sig.Market]
		}
		itemTradeS := tradeS
		if itemTradeDates != nil {
			if td := itemTradeDates[sig.Symbol+"|"+sig.Market]; td != "" {
				itemTradeS = td
			}
		}
		var price any
		if sig.Price != nil && *sig.Price > 0 {
			price = *sig.Price
		}
		res, err := tx.ExecContext(ctx, `
INSERT INTO quant_daily_list_item
(list_id, user_id, trade_date, symbol, market, name, signal, score, confidence, reason,
 selected, auto_trade, status, side, price, create_time, update_time)
VALUES (?, ?, ?, ?, ?, ?, 'BUY', ?, ?, ?, '0', '0', 'listed', 'BUY', ?, NOW(), NOW())`,
			listID, userID, itemTradeS, sig.Symbol, sig.Market, name, sig.Score, sig.Confidence, truncate(sig.Reason, 500), price)
		if err != nil {
			return nil, err
		}
		itemID, _ := res.LastInsertId()
		items = append(items, map[string]any{
			"itemId": itemID, "listId": listID, "tradeDate": itemTradeS, "symbol": sig.Symbol, "market": sig.Market,
			"name": name, "signal": "BUY", "score": sig.Score, "confidence": sig.Confidence,
			"price": price, "reason": sig.Reason, "selected": false, "autoTrade": false, "status": "listed", "side": "BUY",
		})
	}
	totalCount := protectedCount + len(items)
	if _, err := tx.ExecContext(ctx, `UPDATE quant_daily_list SET item_count=?, update_time=NOW() WHERE list_id=?`, totalCount, listID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return map[string]any{
		"listId": listID, "userId": userID, "scanDate": scanS, "tradeDate": tradeS,
		"profile": profile, "status": status, "autoEnabled": false,
		"itemCount": totalCount, "message": message, "items": items,
	}, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	if neg {
		s = "-" + s
	}
	return s
}
