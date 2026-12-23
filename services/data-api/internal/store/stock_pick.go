package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // alpine 运行镜像无 tzdata，内嵌时区库
)

// 智能选股（只读库）：结果由 v4 notify-worker stock_pick_run 按「市场+版本」预计算写入
// market_stock_pick(market, session_type, slot, run_time ...)。旧版整单行 market='ALL'。

var pickMarkets = []string{"CN", "HK", "US"}

var pickTZ = map[string]string{"CN": "Asia/Shanghai", "HK": "Asia/Hong_Kong", "US": "America/New_York"}

var pickSessions = map[string][][4]int{
	"CN": {{9, 30, 11, 30}, {13, 0, 15, 0}},
	"HK": {{9, 30, 12, 0}, {13, 0, 16, 0}},
	"US": {{9, 30, 16, 0}},
}

var pickLabels = map[string]string{"CN": "A股", "HK": "港股", "US": "美股"}

const pickScheduleHint = "定时预计算（北京时间，节假日自动跳过）：A股 盘中 10:30 / 13:45、收盘 15:50；港股 盘中 11:00 / 14:30、收盘 16:50；美股 盘中 纽约 11:00、收盘 纽约 16:30（随夏令时自动换算）。默认显示每个市场最新一版。"

type pickRun struct {
	PickID      int64
	TradeDate   string
	Market      string
	Session     string
	Slot        string
	Status      string
	Picked      int
	AICount     int
	AICalls     sql.NullInt64
	DurationMs  sql.NullInt64
	ModelName   sql.NullString
	Message     sql.NullString
	RunTime     sql.NullTime
	UpdateTime  sql.NullTime
	ContextJSON sql.NullString
}

const pickRunCols = `pick_id, trade_date, market, session_type, slot, status, IFNULL(picked_count,0), IFNULL(ai_count,0),
ai_calls, duration_ms, model_name, message, run_time, update_time, context_json`

func scanPickRun(sc interface{ Scan(...interface{}) error }) (pickRun, error) {
	var r pickRun
	err := sc.Scan(&r.PickID, &r.TradeDate, &r.Market, &r.Session, &r.Slot, &r.Status, &r.Picked, &r.AICount,
		&r.AICalls, &r.DurationMs, &r.ModelName, &r.Message, &r.RunTime, &r.UpdateTime, &r.ContextJSON)
	return r, err
}

var pickBJ = func() *time.Location {
	if l, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		return l
	}
	return time.FixedZone("CST", 8*3600)
}()

// dbTimeAsUTC 将库内按 UTC 墙钟存储的 DATETIME 显式按 UTC 构造，
// 避免受驱动 DSN loc=Asia/Shanghai 或 loc=Local 影响，也不依赖 off == 0 猜测。
func dbTimeAsUTC(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC)
}

// fmtBJ: 库里 DATETIME 存 UTC，显式按 UTC 还原后再统一转北京时间输出，前端不再换算。
func fmtBJ(t sql.NullTime) interface{} {
	if !t.Valid {
		return nil
	}
	return dbTimeAsUTC(t.Time).In(pickBJ).Format("2006-01-02 15:04:05")
}

func pickVersionLabel(r pickRun) string {
	if r.Market == "ALL" || r.Session == "legacy" {
		return "收盘（旧版整单）"
	}
	if r.Session == "intraday" {
		lbl := "盘中 " + r.Slot
		if r.Market == "US" {
			lbl += "（纽约）"
		}
		return lbl
	}
	lbl := "收盘"
	if r.RunTime.Valid {
		if loc, err := time.LoadLocation(pickTZ[r.Market]); err == nil {
			// run_time 库里为 UTC 墙钟，先按 UTC 还原再换算为市场当地时间
			lbl += " " + dbTimeAsUTC(r.RunTime.Time).In(loc).Format("15:04")
		}
		if r.Market == "US" {
			lbl += "（纽约）"
		}
	}
	return lbl
}

func pickRunMap(r pickRun) map[string]interface{} {
	m := map[string]interface{}{
		"pickId": r.PickID, "tradeDate": r.TradeDate, "market": r.Market, "marketLabel": pickLabels[r.Market],
		"session": r.Session, "slot": r.Slot, "label": pickVersionLabel(r), "status": r.Status,
		"pickedCount": r.Picked, "aiCount": r.AICount, "modelName": nullStr(r.ModelName),
		"message": nullStr(r.Message), "runTime": fmtBJ(r.RunTime), "updatedAt": fmtBJ(r.UpdateTime),
	}
	if r.AICalls.Valid {
		m["aiCalls"] = r.AICalls.Int64
	}
	if r.DurationMs.Valid {
		m["durationMs"] = r.DurationMs.Int64
	}
	if r.ContextJSON.Valid && r.ContextJSON.String != "" {
		var ctxObj struct {
			Run map[string]interface{} `json:"run"`
		}
		if json.Unmarshal([]byte(r.ContextJSON.String), &ctxObj) == nil && ctxObj.Run != nil {
			for _, k := range []string{"regime", "regimeLabel", "regimeExposureMultiplier", "regimeVol20", "regimeReason", "portfolio"} {
				if v, ok := ctxObj.Run[k]; ok {
					m[k] = v
				}
			}
		}
	}
	return m
}

func (d *DB) StockPickDates(ctx context.Context, limit int) (map[string]interface{}, error) {
	if limit < 1 {
		limit = 60
	}
	rows, err := d.sql.QueryContext(ctx, `
SELECT trade_date, GROUP_CONCAT(DISTINCT market ORDER BY market), COUNT(*), MAX(update_time)
FROM market_stock_pick WHERE status IN ('ok','partial','empty')
GROUP BY trade_date ORDER BY trade_date DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	dates := []map[string]interface{}{}
	for rows.Next() {
		var td string
		var mk sql.NullString
		var n int
		var upd sql.NullTime
		if err := rows.Scan(&td, &mk, &n, &upd); err != nil {
			return nil, err
		}
		markets := []string{}
		for _, p := range strings.Split(mk.String, ",") {
			if p != "" && p != "ALL" {
				markets = append(markets, p)
			}
		}
		dates = append(dates, map[string]interface{}{
			"tradeDate": td, "markets": markets, "versionCount": n, "updatedAt": fmtBJ(upd), "hasPickSheet": true,
		})
	}
	def := ""
	if len(dates) > 0 {
		def = dates[0]["tradeDate"].(string)
	}
	return map[string]interface{}{"dates": dates, "defaultTradeDate": def}, rows.Err()
}

// StockPickLatest:
//   - market 为空：每个市场取 trade_date<=所选日期 的最新一版，合并展示；
//   - market 指定：返回该市场在该交易日的全部版本（versions），默认最新一版，pickId 可切换版本。
func (d *DB) StockPickLatest(ctx context.Context, market, tradeDate, pickIDStr string) (map[string]interface{}, error) {
	market = strings.ToUpper(strings.TrimSpace(market))
	td := strings.TrimSpace(tradeDate)
	if len(td) > 10 {
		td = td[:10]
	}
	pickID, _ := strconv.ParseInt(strings.TrimSpace(pickIDStr), 10, 64)
	markets := pickMarkets
	if market != "" {
		markets = []string{market}
	}
	chosen := []pickRun{}
	var versions []map[string]interface{}
	for _, m := range markets {
		var r pickRun
		var err error
		if pickID > 0 && market != "" {
			r, err = scanPickRun(d.sql.QueryRowContext(ctx, `SELECT `+pickRunCols+` FROM market_stock_pick WHERE pick_id = ? AND market IN (?, 'ALL')`, pickID, m))
		} else {
			q := `SELECT ` + pickRunCols + ` FROM market_stock_pick WHERE market IN (?, 'ALL') AND status IN ('ok','partial','empty')`
			args := []interface{}{m}
			if td != "" {
				q += ` AND trade_date <= ?`
				args = append(args, td)
			}
			q += ` ORDER BY trade_date DESC, (market = 'ALL') ASC, IFNULL(run_time, update_time) DESC LIMIT 1`
			r, err = scanPickRun(d.sql.QueryRowContext(ctx, q, args...))
		}
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return nil, err
		}
		if r.Market == "ALL" {
			r.Market = m
			r.Session = "legacy"
		}
		chosen = append(chosen, r)
		if market != "" {
			vrows, err := d.sql.QueryContext(ctx, `SELECT `+pickRunCols+` FROM market_stock_pick
WHERE market IN (?, 'ALL') AND trade_date = ? AND status IN ('ok','partial','empty')
ORDER BY IFNULL(run_time, update_time) DESC`, m, r.TradeDate)
			if err != nil {
				return nil, err
			}
			for vrows.Next() {
				v, err := scanPickRun(vrows)
				if err != nil {
					vrows.Close()
					return nil, err
				}
				vm := pickRunMap(v)
				delete(vm, "message")
				versions = append(versions, vm)
			}
			if err := vrows.Err(); err != nil {
				vrows.Close()
				return nil, err
			}
			vrows.Close()
		}
	}
	if len(chosen) == 0 {
		return map[string]interface{}{"empty": true, "tradeDate": td, "items": []interface{}{}, "runs": []interface{}{}, "versions": []interface{}{}, "droppedItems": []interface{}{}}, nil
	}
	items := []map[string]interface{}{}
	currentByMarket := map[string][]map[string]interface{}{}
	runs := []map[string]interface{}{}
	models := []string{}
	msgs := []string{}
	maxDate := ""
	var latestUpd time.Time
	for _, r := range chosen {
		its, err := d.stockPickItems(ctx, r.PickID, r.Market)
		if err != nil {
			return nil, err
		}
		label := pickVersionLabel(r)
		for _, it := range its {
			it["versionLabel"] = label
			it["tradeDate"] = r.TradeDate
		}
		items = append(items, its...)
		currentByMarket[r.Market] = its
		rm := pickRunMap(r)
		rm["label"] = label
		runs = append(runs, rm)
		if r.ModelName.Valid && r.ModelName.String != "" && !containsStr(models, r.ModelName.String) {
			models = append(models, r.ModelName.String)
		}
		if r.Message.Valid && r.Message.String != "" && !containsStr(msgs, r.Message.String) {
			msgs = append(msgs, r.Message.String)
		}
		if r.TradeDate > maxDate {
			maxDate = r.TradeDate
		}
		t := r.RunTime
		if !t.Valid {
			t = r.UpdateTime
		}
		if t.Valid {
			utcT := dbTimeAsUTC(t.Time)
			if utcT.After(latestUpd) {
				latestUpd = utcT
			}
		}
	}
	droppedItems := []map[string]interface{}{}
	history, historyErr := d.stockPickHistory(ctx, chosen)
	if historyErr != nil {
		history = nil
	}
	for _, r := range chosen {
		status, dropped := calculatePickStreak(currentByMarket[r.Market], history[r.Market], r.TradeDate, r.Market)
		droppedItems = append(droppedItems, dropped...)
		for _, it := range currentByMarket[r.Market] {
			if sym, ok := it["symbol"].(string); ok {
				if v, ok := status[sym]; ok {
					for k, value := range v {
						it[k] = value
					}
				}
			}
		}
	}
	out := map[string]interface{}{
		"tradeDate": maxDate, "items": items, "runs": runs, "pickedCount": len(items),
		"droppedItems": droppedItems,
		"modelName":    strings.Join(models, " / "), "message": strings.Join(msgs, " "),
		"versions": versions,
	}
	if versions == nil {
		out["versions"] = []interface{}{}
	}
	if !latestUpd.IsZero() {
		out["updatedAt"] = fmtBJ(sql.NullTime{Time: latestUpd, Valid: true})
	}
	if len(chosen) == 1 {
		out["pickId"] = chosen[0].PickID
		out["status"] = chosen[0].Status
		out["versionLabel"] = pickVersionLabel(chosen[0])
	}
	return out, nil
}

type pickHistoryDay struct {
	tradeDate string
	items     []map[string]interface{}
}

func (d *DB) stockPickHistory(ctx context.Context, chosen []pickRun) (map[string][]pickHistoryDay, error) {
	history := map[string][]pickHistoryDay{}
	markets, latestDates := []string{}, map[string]string{}
	for _, r := range chosen {
		if !containsStr(markets, r.Market) {
			markets = append(markets, r.Market)
		}
		latestDates[r.Market] = r.TradeDate
	}
	if len(markets) == 0 {
		return history, nil
	}
	args := []interface{}{}
	branches := make([]string, 0, len(markets))
	for _, m := range markets {
		args = append(args, m, m, latestDates[m], m)
		if len(markets) == 1 {
			branches = append(branches, `SELECT ? AS market, d.trade_date, i.symbol, i.name, i.recommendation, i.pick_score
FROM (
  SELECT pick_id, trade_date FROM (
    SELECT p.pick_id, p.trade_date,
           ROW_NUMBER() OVER (PARTITION BY p.trade_date ORDER BY (p.market = 'ALL') ASC, IFNULL(p.run_time,p.update_time) DESC, p.pick_id DESC) AS version_rank
    FROM market_stock_pick p
    WHERE p.market IN (?, 'ALL') AND p.status IN ('ok','partial','empty') AND p.trade_date < ?
  ) r WHERE r.version_rank = 1
  ORDER BY trade_date DESC LIMIT 30
) d
LEFT JOIN market_stock_pick_item i ON i.pick_id = d.pick_id AND i.market = ?
ORDER BY d.trade_date DESC, i.rank_no`)
		} else {
			branches = append(branches, `(SELECT ? AS market, d.trade_date, i.symbol, i.name, i.recommendation, i.pick_score, i.rank_no
FROM (
  SELECT pick_id, trade_date FROM (
    SELECT p.pick_id, p.trade_date,
           ROW_NUMBER() OVER (PARTITION BY p.trade_date ORDER BY (p.market = 'ALL') ASC, IFNULL(p.run_time,p.update_time) DESC, p.pick_id DESC) AS version_rank
    FROM market_stock_pick p
    WHERE p.market IN (?, 'ALL') AND p.status IN ('ok','partial','empty') AND p.trade_date < ?
  ) r WHERE r.version_rank = 1
    ORDER BY trade_date DESC LIMIT 30
) d
LEFT JOIN market_stock_pick_item i ON i.pick_id = d.pick_id AND i.market = ?)`)
		}
	}
	q := branches[0]
	if len(branches) > 1 {
		q = `SELECT t.market, t.trade_date, t.symbol, t.name, t.recommendation, t.pick_score
FROM (` + strings.Join(branches, " UNION ALL ") + `) t
ORDER BY t.market, t.trade_date DESC, t.rank_no`
	}
	rows, err := d.sql.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byDate := map[string]map[string][]map[string]interface{}{}
	for rows.Next() {
		var m, td string
		var symbol, name, recommendation sql.NullString
		var score sql.NullFloat64
		if err := rows.Scan(&m, &td, &symbol, &name, &recommendation, &score); err != nil {
			return nil, err
		}
		if byDate[m] == nil {
			byDate[m] = map[string][]map[string]interface{}{}
		}
		if symbol.Valid {
			byDate[m][td] = append(byDate[m][td], map[string]interface{}{"symbol": symbol.String, "name": nullStr(name), "recommendation": nullStr(recommendation), "pickScore": nullFloat(score), "market": m})
		} else {
			byDate[m][td] = []map[string]interface{}{}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for m, days := range byDate {
		dates := make([]string, 0, len(days))
		for td := range days {
			dates = append(dates, td)
		}
		sort.Sort(sort.Reverse(sort.StringSlice(dates)))
		for _, td := range dates {
			history[m] = append(history[m], pickHistoryDay{tradeDate: td, items: days[td]})
		}
	}
	return history, nil
}

func calculatePickStreak(current []map[string]interface{}, history []pickHistoryDay, tradeDate, market string) (map[string]map[string]interface{}, []map[string]interface{}) {
	status, currentSymbols := map[string]map[string]interface{}{}, map[string]bool{}
	for _, item := range current {
		symbol, _ := item["symbol"].(string)
		if symbol == "" {
			continue
		}
		currentSymbols[symbol] = true
		days, first := 1, tradeDate
		for _, day := range history {
			if !containsSymbol(day.items, symbol) {
				break
			}
			days++
			first = day.tradeDate
		}
		entry := "new"
		if len(history) > 0 && containsSymbol(history[0].items, symbol) {
			entry = "continued"
		}
		status[symbol] = map[string]interface{}{"entryStatus": entry, "consecutiveDays": days, "firstPickedDate": first}
	}
	dropped := []map[string]interface{}{}
	if len(history) > 0 {
		for _, previous := range history[0].items {
			symbol, _ := previous["symbol"].(string)
			if currentSymbols[symbol] {
				continue
			}
			dropped = append(dropped, map[string]interface{}{"symbol": symbol, "name": previous["name"], "market": market, "prevRecommendation": previous["recommendation"], "prevPickScore": previous["pickScore"], "prevTradeDate": history[0].tradeDate, "reason": "较上期调出"})
		}
	}
	return status, dropped
}

func containsSymbol(items []map[string]interface{}, symbol string) bool {
	for _, item := range items {
		if item["symbol"] == symbol {
			return true
		}
	}
	return false
}

func containsStr(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func (d *DB) stockPickItems(ctx context.Context, pickID int64, market string) ([]map[string]interface{}, error) {
	const baseQuery = `
SELECT symbol, market, name, rank_no, price, change_pct, factor_score, pick_score, recommendation, stance,
       confidence, summary, indicator_review, sentiment_review, operation_advice, risk_warning, tags_json, source,
       IFNULL(factor_json,'{}'), IFNULL(rule_recommendation,''), IFNULL(rule_stance,''), IFNULL(ai_degraded,0)
FROM market_stock_pick_item WHERE pick_id = ? AND market = ? ORDER BY rank_no`
	query := strings.Replace(baseQuery, "IFNULL(ai_degraded,0)", "IFNULL(ai_degraded,0), IFNULL(pre_debate_recommendation,''), IFNULL(debate_verdict,''), IFNULL(debate_downgraded,0)", 1)
	rows, err := d.sql.QueryContext(ctx, query, pickID, market)
	extended := true
	if IsMySQLUnknownColumn(err) {
		extended = false
		rows, err = d.sql.QueryContext(ctx, baseQuery, pickID, market)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	extended = extended && len(columns) == 25
	items := []map[string]interface{}{}
	for rows.Next() {
		var preDebate, verdict sql.NullString
		var downgraded sql.NullInt64
		var symbolVal, marketVal string
		var name, recommendation, stance, summary, indicatorReview, sentimentReview, operationAdvice, riskWarning, tagsJSON, source sql.NullString
		var factorJSON, ruleReco, ruleStance sql.NullString
		var rankNo int
		var price, changePct, factorScore, pickScore sql.NullFloat64
		var confidence, aiDegraded sql.NullInt64
		scanArgs := []interface{}{&symbolVal, &marketVal, &name, &rankNo, &price, &changePct, &factorScore, &pickScore,
			&recommendation, &stance, &confidence, &summary, &indicatorReview, &sentimentReview,
			&operationAdvice, &riskWarning, &tagsJSON, &source,
			&factorJSON, &ruleReco, &ruleStance, &aiDegraded}
		if extended {
			scanArgs = append(scanArgs, &preDebate, &verdict, &downgraded)
		}
		if err := rows.Scan(scanArgs...); err != nil {
			return nil, err
		}
		var conf interface{}
		if confidence.Valid {
			conf = confidence.Int64
		}
		var ps interface{}
		if pickScore.Valid {
			ps = math.Round(pickScore.Float64*10) / 10
		}
		item := map[string]interface{}{
			"symbol": symbolVal, "market": marketVal, "name": nullStr(name), "rankNo": rankNo,
			"price": nullFloat(price), "changePct": nullFloat(changePct),
			"factorScore": nullFloat(factorScore), "pickScore": ps, "score": ps,
			"recommendation": nullStr(recommendation), "stance": nullStr(stance), "confidence": conf,
			"summary": nullStr(summary), "reason": nullStr(summary),
			"indicatorReview": nullStr(indicatorReview), "sentimentReview": nullStr(sentimentReview),
			"operationAdvice": nullStr(operationAdvice), "riskWarning": nullStr(riskWarning),
			"source": nullStr(source), "aiPick": source.String == "ai",
			"ruleRecommendation": nullStr(ruleReco), "ruleStance": nullStr(ruleStance),
			"aiDegraded": aiDegraded.Int64 != 0,
		}
		if preDebate.String != "" {
			item["preDebateRecommendation"] = preDebate.String
		}
		if verdict.String != "" {
			item["debateVerdict"] = verdict.String
		}
		if extended {
			item["debateDowngraded"] = downgraded.Int64 != 0
		}
		if tagsJSON.Valid && tagsJSON.String != "" {
			var tags []interface{}
			if json.Unmarshal([]byte(tagsJSON.String), &tags) == nil {
				item["tags"] = tags
			}
		}
		if factorJSON.Valid && factorJSON.String != "" {
			attachPickFactorMetadata(item, factorJSON.String)
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func attachPickFactorMetadata(item map[string]interface{}, raw string) {
	var fObj map[string]interface{}
	if json.Unmarshal([]byte(raw), &fObj) != nil || fObj == nil {
		return
	}
	mlMeta := map[string]interface{}{}
	for _, k := range []string{"mlEnsembleScore", "mlRidgeScore", "mlLgbmScore", "mlCalibratedProb", "mlPredExcess5d", "mlPsiStatus", "mlUsed", "mlEnsemble10d", "mlResonance", "mlBlendWeight", "mlFromPool", "mlUncertainty", "mlCiLow", "mlCiHigh", "predUncertainty", "predCiLow", "predCiHigh"} {
		if v, ok := fObj[k]; ok {
			mlMeta[k] = v
		}
	}
	if len(mlMeta) > 0 {
		item["ml"] = mlMeta
	}
	portMeta := map[string]interface{}{}
	for _, k := range []string{"targetWeight", "vol20", "maxCorr", "corrPenalized", "corrWith", "regime", "regimeLabel", "liquidityAvg20", "retained", "turnoverRate", "retainedCount", "downsideVol20", "cvar95"} {
		if v, ok := fObj[k]; ok {
			portMeta[k] = v
		}
	}
	if len(portMeta) > 0 {
		item["portfolio"] = portMeta
	}
	for _, key := range []string{"upcomingEarningsDate", "atrStopLoss", "atrTakeProfit1", "atrTakeProfit2", "rr20", "attribution", "regime", "piotroskiFScore", "accruals", "smartMoneyScore", "microScore", "filingDiff", "filingRiskToneDelta", "macroDefenseActive", "falsificationTriggers"} {
		if value, ok := fObj[key]; ok {
			item[key] = value
		}
	}
	if deb, ok := fObj["debate"]; ok && deb != nil {
		item["debate"] = deb
	}
	if downgraded, ok := fObj["debateDowngraded"]; ok {
		item["debateGuard"] = map[string]interface{}{"downgraded": downgraded, "riskNote": fObj["debateRiskNote"]}
	} else if note, ok := fObj["debateRiskNote"]; ok {
		item["debateGuard"] = map[string]interface{}{"downgraded": false, "riskNote": note}
	}
}

// StockPickMood：交易时段（时区 + 当日行情快照判断节假日）、各市场指数（热度快照）、最新舆情。
func (d *DB) StockPickMood(ctx context.Context) (map[string]interface{}, error) {
	now := time.Now()
	sessions := map[string]interface{}{}
	openMarkets := []string{}
	indices := []map[string]interface{}{}
	heats := map[string]interface{}{}
	for _, m := range pickMarkets {
		loc, err := time.LoadLocation(pickTZ[m])
		if err != nil {
			loc = time.UTC
		}
		local := now.In(loc)
		today := local.Format("2006-01-02")
		var tdate, snap, summary sql.NullString
		var final sql.NullInt64
		var heat sql.NullFloat64
		err = d.sql.QueryRowContext(ctx, `
SELECT trade_date, DATE_FORMAT(snap_time,'%Y-%m-%d %H:%i'), is_final, heat_score, summary_json
FROM market_heat_snapshot_meta WHERE market = ? ORDER BY trade_date DESC LIMIT 1`, m).Scan(&tdate, &snap, &final, &heat, &summary)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		inHours, status := pickSessionState(m, local)
		tradingDay := tdate.String == today
		open := inHours && tradingDay
		if !tradingDay && local.Weekday() != time.Saturday && local.Weekday() != time.Sunday && status != "盘前" {
			status = "休市"
		}
		if open {
			openMarkets = append(openMarkets, m)
		}
		sessions[m] = map[string]interface{}{
			"market": m, "open": open, "status": status, "localTime": local.Format("2006-01-02 15:04"),
			"timezone": pickTZ[m], "tradeDate": tdate.String, "snapTime": snap.String, "final": final.Int64 == 1,
		}
		heats[m] = map[string]interface{}{"market": m, "tradeDate": tdate.String, "heatScore": nullFloat(heat)}
		var sj map[string]interface{}
		if summary.Valid && json.Unmarshal([]byte(summary.String), &sj) == nil {
			if arr, ok := sj["indices"].([]interface{}); ok {
				for _, it := range arr {
					if im, ok := it.(map[string]interface{}); ok {
						indices = append(indices, map[string]interface{}{
							"market": m, "name": im["name"], "symbol": im["symbol"], "last": im["last"],
							"changePct": im["changePct"], "tradeDate": tdate.String, "final": final.Int64 == 1,
						})
					}
				}
			}
		}
	}
	var sentiment interface{}
	{
		var summary, usDir, hkDir, aDir, model sql.NullString
		var usScore, hkScore, aScore sql.NullFloat64
		var ct sql.NullTime
		err := d.sql.QueryRowContext(ctx, `
SELECT summary, us_score, hk_score, a_score, us_direction, hk_direction, a_direction, create_time, model_name
FROM sentiment_analysis WHERE status = '0' ORDER BY create_time DESC LIMIT 1`).Scan(
			&summary, &usScore, &hkScore, &aScore, &usDir, &hkDir, &aDir, &ct, &model)
		if err == nil {
			sentiment = map[string]interface{}{
				"summary": nullStr(summary), "usScore": nullFloat(usScore), "hkScore": nullFloat(hkScore), "aScore": nullFloat(aScore),
				"usDirection": nullStr(usDir), "hkDirection": nullStr(hkDir), "aDirection": nullStr(aDir),
				"analyzedAt": fmtBJ(ct), "modelName": nullStr(model),
			}
		} else if err != sql.ErrNoRows {
			return nil, err
		}
	}
	headlines := []map[string]interface{}{}
	if hr, err := d.sql.QueryContext(ctx, `SELECT title, source, pub_time FROM sentiment_news WHERE skip_analysis = 0 AND pub_time IS NOT NULL ORDER BY pub_time DESC LIMIT 6`); err == nil {
		for hr.Next() {
			var title, source sql.NullString
			var pub sql.NullTime
			if hr.Scan(&title, &source, &pub) == nil && title.String != "" {
				headlines = append(headlines, map[string]interface{}{"title": title.String, "source": source.String, "pubTime": fmtTime(pub)})
			}
		}
		if herr := hr.Err(); herr != nil {
			hr.Close()
			return nil, herr
		}
		hr.Close()
	}
	sort.Strings(openMarkets)
	return map[string]interface{}{
		"sessions": sessions, "openMarkets": openMarkets, "indices": indices,
		"sentiment": sentiment, "heat": heats, "headlines": headlines,
		"hint": pickScheduleHint, "degraded": false,
	}, nil
}

func pickSessionState(m string, local time.Time) (bool, string) {
	if local.Weekday() == time.Saturday || local.Weekday() == time.Sunday {
		return false, "周末休市"
	}
	cur := local.Hour()*60 + local.Minute()
	wins := pickSessions[m]
	if len(wins) == 0 {
		return false, "休市"
	}
	first := wins[0][0]*60 + wins[0][1]
	last := wins[len(wins)-1][2]*60 + wins[len(wins)-1][3]
	for _, w := range wins {
		if cur >= w[0]*60+w[1] && cur < w[2]*60+w[3] {
			return true, "交易中"
		}
	}
	switch {
	case cur < first:
		return false, "盘前"
	case cur >= last:
		return false, "已收盘"
	default:
		return false, "午间休市"
	}
}
