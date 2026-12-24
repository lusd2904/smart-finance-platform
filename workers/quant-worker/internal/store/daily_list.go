package store

import (
	"context"
	"database/sql"
	"sort"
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
			effective, _ := quantfactor.LoadEffectiveWeightsWithQC(ctx, s.db, w.Market, nil)
			modelWeightsByMkt[w.Market] = effective
		}
	}
	listTradeDate := tradeexec.NextTradingDay(activeWatch[0].Market, now)

	klines, _ := s.prefetchKlines(ctx, pairs, "-1y", 320)
	indexSymbols := map[string]string{"US": "^GSPC", "HK": "^HSI", "CN": "000300.SH"}
	indexBars := map[string][]quantfactor.Bar{}
	for market, symbol := range indexSymbols {
		indexKlines, _ := s.prefetchKlines(ctx, []symbolMarket{{symbol: symbol, market: market}}, "-1y", 320)
		indexBars[market] = toFactorBars(indexKlines[symbol+"|"+market])
	}
	type dailyCandidate struct {
		watch   watchItem
		metrics quantfactor.Metrics
		input   quantfactor.CrossSectionInput
	}
	rawByMarket := map[string][]dailyCandidate{}
	symbolsByMarket := map[string][]string{}
	for _, item := range activeWatch {
		symbolsByMarket[item.Market] = append(symbolsByMarket[item.Market], item.Symbol)
	}
	researchByMarket := map[string]map[string]researchRatingRow{}
	sentByMarket := map[string]map[string]sentSnapshotRow{}
	anomByMarket := map[string]map[string]heatAnomalyRow{}
	snapByMarket := map[string]snapshotMetaMaps{}
	indByMarket := map[string]map[string]string{}
	microByMarket := map[string]map[string]float64{}
	smartByMarket := map[string]map[string]float64{}
	filingByMarket := map[string]map[string]filingDiffRow{}
	for market, syms := range symbolsByMarket {
		syms = unique(syms)
		researchByMarket[market] = loadResearchFundamentals(ctx, s.db, market, syms)
		sentByMarket[market] = loadLatestSentimentInputs(ctx, s.db, market, syms)
		anomByMarket[market] = loadHeatAnomalyLatest(ctx, s.db, market, syms)
		snapByMarket[market] = loadSnapshotMeta(ctx, s.db, market, syms)
		indByMarket[market] = loadSymbolIndustries(ctx, s.db, market, syms)
		microByMarket[market] = loadRecentScore(ctx, s.db, "market_microstructure_daily", "micro_score", market, syms)
		smartByMarket[market] = loadRecentScore(ctx, s.db, "market_smart_money_daily", "smart_money_score", market, syms)
		filingByMarket[market] = loadFilingDiffs(ctx, s.db, market, syms)
		quality := loadQualityMetrics(ctx, s.db, market, syms)
		for sym, extra := range quality {
			rr := researchByMarket[market][sym]
			rr.PiotroskiFScore, rr.Accruals, rr.HasQualityMetrics = extra.PiotroskiFScore, extra.Accruals, extra.HasQualityMetrics
			researchByMarket[market][sym] = rr
		}
	}
	for _, w := range activeWatch {
		metrics := quantfactor.ComputeMetrics(toFactorBars(klines[w.Symbol+"|"+w.Market]))
		if !metrics.OK {
			continue
		}
		stockBars := toFactorBars(klines[w.Symbol+"|"+w.Market])
		quantfactor.AttachIdioMetrics(&metrics, stockBars, indexBars[w.Market])
		comp := quantfactor.ExtractFamilyComponents(metrics, profile, w.Market)
		multi := quantfactor.MultiSourceInputs{}
		if rr, ok := researchByMarket[w.Market][w.Symbol]; ok {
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
		if sr, ok := sentByMarket[w.Market][w.Symbol]; ok {
			multi.HasSentiment = true
			multi.SentimentScore = sr.Score
			multi.ABSAScore = sr.ABSAScore
			multi.PropagatedScore = sr.Propagated
			multi.TSZScore = sr.TSZScore
			multi.CSRank = sr.CSRank
			multi.Divergence = sr.Divergence
			multi.ABSASurprise = sr.ABSASurprise
			multi.ABSANovelty = sr.ABSANovelty
			multi.HighRiskCount = sr.HighRiskCount
			multi.SentMom = sr.SentMom
			multi.Disagreement = sr.Disagreement
		}
		if ar, ok := anomByMarket[w.Market][w.Symbol]; ok {
			multi.HasSectorFlow = true
			multi.AnomalyScore = ar.Score
			multi.TurnoverZ = ar.TurnoverZ
			multi.SectorChangePct = snapByMarket[w.Market].SectorAvgChg[indByMarket[w.Market][w.Symbol]]
			multi.SectorHeatScore = snapByMarket[w.Market].SectorAvgHt[indByMarket[w.Market][w.Symbol]]
			multi.AnomalyType = ar.AnomalyType
			multi.CLV = ar.CLV
			multi.ChipZ = ar.ChipZ
			multi.NewsResonance = ar.NewsResonance > 0
		}
		if score, ok := microByMarket[w.Market][w.Symbol]; ok {
			multi.MicroScore, multi.HasMicro = score, true
		}
		if score, ok := smartByMarket[w.Market][w.Symbol]; ok {
			multi.SmartMoneyScore, multi.HasSmartMoney = score, true
		}
		if filing, ok := filingByMarket[w.Market][w.Symbol]; ok {
			multi.FilingChangeScore, multi.RiskToneDelta, multi.HasFilingDiff = filing.TextChangeScore, filing.RiskToneDelta, true
		}
		cap := snapByMarket[w.Market].MarketCaps[w.Symbol]
		rawByMarket[w.Market] = append(rawByMarket[w.Market], dailyCandidate{watch: w, metrics: metrics, input: quantfactor.CrossSectionInput{Symbol: w.Symbol, Market: w.Market, Industry: indByMarket[w.Market][w.Symbol], MarketCap: cap, Components: comp, Multi: multi}})
	}
	buys := []quantfactor.Signal{}
	for market, rows := range rawByMarket {
		inputs := make([]quantfactor.CrossSectionInput, len(rows))
		for i := range rows {
			inputs[i] = rows[i].input
		}
		effective := modelWeightsByMkt[market]
		effective = quantfactor.ApplyRegimeToWeights(effective, crossSectionRegime(inputs))
		outputs := quantfactor.ScoreCrossSection(inputs, effective, quantfactor.CrossSectionOptions{Mode: quantfactor.ModeCSNeutralV1})
		for i, row := range rows {
			decision := quantfactor.DecideSignal(outputs[i].Score, profile, cfg)
			price := row.metrics.Get("latestClose", 0)
			sig := quantfactor.Signal{OK: true, Symbol: row.watch.Symbol, Market: market, Price: &price, Signal: decision.Signal, Score: outputs[i].Score.Total, Confidence: decision.Confidence, Reason: decision.Reason, Metrics: row.metrics, ScoreDetail: outputs[i].Score}
			if strings.EqualFold(sig.Signal, "BUY") {
				buys = append(buys, sig)
			}
		}
	}
	sort.SliceStable(buys, func(i, j int) bool {
		if buys[i].Score != buys[j].Score {
			return buys[i].Score > buys[j].Score
		}
		return strings.ToUpper(buys[i].Symbol) < strings.ToUpper(buys[j].Symbol)
	})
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
VALUES (?, ?, ?, ?, ?, '0', ?, ?, UTC_TIMESTAMP(), UTC_TIMESTAMP())`,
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
SET scan_date=?, profile=?, status=?, item_count=?, message=?, update_time=UTC_TIMESTAMP()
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
		res, err := tx.ExecContext(ctx,
			"INSERT INTO quant_daily_list_item (list_id, user_id, trade_date, symbol, market, name, `signal`, score, confidence, reason, selected, auto_trade, status, side, price, create_time, update_time) VALUES (?, ?, ?, ?, ?, ?, 'BUY', ?, ?, ?, '0', '0', 'listed', 'BUY', ?, UTC_TIMESTAMP(), UTC_TIMESTAMP())",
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
	if _, err := tx.ExecContext(ctx, `UPDATE quant_daily_list SET item_count=?, update_time=UTC_TIMESTAMP() WHERE list_id=?`, totalCount, listID); err != nil {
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
