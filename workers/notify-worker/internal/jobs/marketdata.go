package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"time"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
	crypto "github.com/lusd2904/smart-finance-platform/services/sfpshared/crypto"
	"github.com/lusd2904/smart-finance-platform/services/sfpshared/symnorm"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/influx"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/market"
)

var marketsAll = []string{"CN", "HK", "US"}

var marketLabels = map[string]string{"US": "美股", "HK": "港股", "CN": "A股"}

type benchmarkSpec struct {
	Symbol string
	Name   string
}

var marketBenchmarks = map[string][]benchmarkSpec{
	"US": {{"^DJI", "道指"}, {"^GSPC", "标普500"}, {"^IXIC", "纳指"}},
	"HK": {{"^HSI", "恒生指数"}, {"HSCEI", "国企指数"}, {"HSTECH", "恒生科技"}},
	"CN": {{"000001.SH", "上证指数"}, {"399001", "深证成指"}, {"399006", "创业板指"}},
}

var benchmarkSymbolAliases = map[string][]string{
	"^HSI":      {"^HSI", "HSI", "HSI.HK"},
	"000001.SH": {"000001.SH", "^SSEC"},
	"^SSEC":     {"^SSEC", "000001.SH"},
	"399001":    {"399001", "399001.SZ"},
	"399006":    {"399006", "399006.SZ"},
}

func benchmarkQuerySymbols(benches []benchmarkSpec) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(benches)*2)
	for _, b := range benches {
		candidates := benchmarkSymbolAliases[b.Symbol]
		if len(candidates) == 0 {
			candidates = []string{b.Symbol}
		}
		for _, sym := range candidates {
			if !seen[sym] {
				seen[sym] = true
				out = append(out, sym)
			}
		}
	}
	return out
}

func resolveBenchmarkBars(grouped map[string][]influx.KlineBar, sym string) []influx.KlineBar {
	if bars := grouped[sym]; len(bars) > 0 {
		return bars
	}
	for _, alias := range benchmarkSymbolAliases[sym] {
		if bars := grouped[alias]; len(bars) > 0 {
			return bars
		}
	}
	return nil
}

var marketNewsKeywords = map[string][]string{
	"US": {"美股", "美联储", "纳斯达克", "标普", "道琼斯", "US", "Fed"},
	"HK": {"港股", "恒生", "港交所", "HK", "香港"},
	"CN": {"A股", "上证", "深证", "创业板", "科创板", "央行", "中国"},
}

func (s *Service) influxReader() *influx.Reader {
	if s.influx == nil {
		s.influx = influx.NewReader(s.db)
	}
	return s.influx
}

func (s *Service) listMarketModels(ctx context.Context) ([]aiModelRow, error) {
	rows, err := s.listAllModels(ctx)
	if err != nil {
		return nil, err
	}
	return orderMarketModels(rows), nil
}

func (s *Service) listAllModels(ctx context.Context) ([]aiModelRow, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT model_id, base_url, api_key, model_code, temperature, scope
FROM ai_models WHERE status = '0' ORDER BY model_sort, model_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []aiModelRow{}
	for rows.Next() {
		var r aiModelRow
		var baseURL, apiKey, modelCode, scope sql.NullString
		var temp sql.NullFloat64
		if err := rows.Scan(&r.ModelID, &baseURL, &apiKey, &modelCode, &temp, &scope); err != nil {
			return nil, err
		}
		r.BaseURL = strings.TrimSpace(baseURL.String)
		r.APIKey = crypto.DecryptCredential(strings.TrimSpace(apiKey.String), s.cfg.CredentialKey, s.cfg.JWTSecret)
		r.ModelCode = strings.TrimSpace(modelCode.String)
		if temp.Valid {
			r.Temperature = temp.Float64
		}
		r.Scope = scope.String
		if r.BaseURL != "" && r.APIKey != "" && r.ModelCode != "" {
			out = append(out, r)
		}
	}
	return out, rows.Err()
}

func orderMarketModels(models []aiModelRow) []aiModelRow {
	preferred := []string{"grok-4.6", "x-ai/grok-4.6"}
	scopeRank := map[string]int{"market": 30, "global": 20, "chat": 10}
	scored := make([]struct {
		row   aiModelRow
		score int
	}, len(models))
	for i, m := range models {
		score := scopeRank[m.Scope]
		for j, code := range preferred {
			if m.ModelCode == code {
				score += 50 - j
			}
		}
		scored[i] = struct {
			row   aiModelRow
			score int
		}{row: m, score: score}
	}
	for i := 0; i < len(scored); i++ {
		for j := i + 1; j < len(scored); j++ {
			if scored[j].score > scored[i].score {
				scored[i], scored[j] = scored[j], scored[i]
			}
		}
	}
	out := make([]aiModelRow, len(scored))
	for i, item := range scored {
		out[i] = item.row
	}
	return out
}

type moodPayload struct {
	OpenMarkets []string
	Sentiment   map[string]interface{}
	Heat        map[string]map[string]interface{}
	Indices     []map[string]interface{}
	Hint        string
	Sessions    map[string]map[string]interface{}
}

func (s *Service) loadMood(ctx context.Context) (moodPayload, error) {
	now := nowBeijing()
	sessions := market.ListSessionStatus(now)
	openMarkets := []string{}
	for mkt, info := range sessions {
		if boolFrom(info["open"], false) {
			openMarkets = append(openMarkets, mkt)
		}
	}
	sentiment, err := s.loadLatestSentiment(ctx, "", "")
	if err != nil {
		return moodPayload{}, err
	}
	heats, err := s.loadLatestHeats(ctx)
	if err != nil {
		return moodPayload{}, err
	}
	indices := s.loadIndexQuotes(ctx, openMarkets)
	hint := "三市场均未开盘，已去掉实时指数，按指标+舆情分析。"
	if len(openMarkets) > 0 {
		hint = "仅开盘市场附带实时指数；休市市场只用指标和舆情动态分析。"
	}
	return moodPayload{
		OpenMarkets: openMarkets,
		Sentiment:   sentiment,
		Heat:        heats,
		Indices:     indices,
		Hint:        hint,
		Sessions:    sessions,
	}, nil
}

// marketSentimentStaleAfter 实时运行时市场级舆情（sentiment_analysis 最新一条）的最大可用年龄，超过即视为过期。
const marketSentimentStaleAfter = 6 * time.Hour

// marketSentimentStale 判定市场级舆情是否过期，并返回数据年龄（分钟，向下取整）。
// createTime 为零值表示无数据：stale=true、ageMin=-1。
// backfill 时不判过期，now 传补跑截断时点（asOf+1天 00:00 UTC），年龄仅供记录。
// createTime 晚于 now（时钟偏差）时年龄按 0 计，ageMin 不为负。「超过」6 小时才过期：恰好 6 小时不过期。
func marketSentimentStale(createTime, now time.Time, backfill bool) (bool, int) {
	if createTime.IsZero() {
		return true, -1
	}
	age := now.Sub(createTime)
	if age < 0 {
		age = 0
	}
	ageMin := int(age / time.Minute)
	if backfill {
		return false, ageMin
	}
	return age > marketSentimentStaleAfter, ageMin
}

// loadLatestSentiment 读取市场级舆情（sentiment_analysis 不分市场）最新一条成功记录，附带 stale/ageMin。
// mkt 只用于按该市场当前本地日期判定 asOf 是否补跑（与多源因子加载同口径，见 pickBackfillAsOf）。
// asOf 为空、等于或晚于该市场今天：取全局最新一条，以当前时间判过期；
// 补跑：只取 create_time < asOf+1天 的最新一条，不判过期。
// create_time 由驱动按 DSN loc=UTC 写入与读回，是真实时刻，按 time 运算求年龄无需时区修正。
// 非法 asOf fail-closed：不查库，返回无数据（stale=true、ageMin=-1）。
func (s *Service) loadLatestSentiment(ctx context.Context, mkt, asOf string) (map[string]interface{}, error) {
	noData := map[string]interface{}{"stale": true, "ageMin": -1}
	d, backfill, err := pickBackfillAsOf(mkt, asOf)
	if err != nil {
		return noData, nil //nolint:nilerr // 非法 asOf fail-closed：不查库，返回 stale=true 的无数据结果
	}
	q := `
SELECT summary, us_score, hk_score, a_score, us_direction, hk_direction, a_direction,
       us_reason, hk_reason, a_reason, create_time, model_name
FROM sentiment_analysis WHERE status = '0'`
	var args []any
	ref := time.Now()
	if backfill {
		upper := d.AddDate(0, 0, 1)
		q += " AND create_time < ?"
		args = append(args, upper.Format(pickAsOfLayout))
		ref = upper
	}
	q += " ORDER BY create_time DESC LIMIT 1"
	row := s.db.QueryRowContext(ctx, q, args...)
	var summary, usDir, hkDir, aDir, usReason, hkReason, aReason, model sql.NullString
	var usScore, hkScore, aScore sql.NullFloat64
	var createTime sql.NullTime
	if err := row.Scan(&summary, &usScore, &hkScore, &aScore, &usDir, &hkDir, &aDir, &usReason, &hkReason, &aReason, &createTime, &model); err == sql.ErrNoRows {
		return noData, nil
	} else if err != nil {
		return nil, err
	}
	out := map[string]interface{}{
		"summary": summary.String,
		"usScore": nullFloat(usScore), "hkScore": nullFloat(hkScore), "aScore": nullFloat(aScore),
		"usDirection": usDir.String, "hkDirection": hkDir.String, "aDirection": aDir.String,
		"usReason": usReason.String, "hkReason": hkReason.String, "aReason": aReason.String,
		"modelName": model.String,
	}
	var ct time.Time
	if createTime.Valid {
		ct = createTime.Time
		out["analyzedAt"] = formatBeijing(createTime.Time)
	}
	stale, ageMin := marketSentimentStale(ct, ref, backfill)
	out["stale"] = stale
	out["ageMin"] = ageMin
	return out, nil
}

func (s *Service) loadLatestHeats(ctx context.Context) (map[string]map[string]interface{}, error) {
	out := map[string]map[string]interface{}{}
	for _, mkt := range marketsAll {
		row := s.db.QueryRowContext(ctx, `
SELECT trade_date, heat_score, heat_summary FROM market_heat_daily
WHERE market = ? ORDER BY trade_date DESC LIMIT 1`, mkt)
		var tradeDate sql.NullString
		var heatScore sql.NullFloat64
		var summary sql.NullString
		if err := row.Scan(&tradeDate, &heatScore, &summary); err == sql.ErrNoRows {
			continue
		} else if err != nil {
			return nil, err
		}
		out[mkt] = map[string]interface{}{
			"market": mkt, "tradeDate": tradeDate.String,
			"heatScore": nullFloat(heatScore), "heatSummary": summary.String,
		}
	}
	return out, nil
}

func (s *Service) loadIndexQuotes(ctx context.Context, openMarkets []string) []map[string]interface{} {
	items := []map[string]interface{}{}
	reader := s.influxReader()
	for _, mkt := range openMarkets {
		benches := marketBenchmarks[mkt]
		if len(benches) == 0 {
			continue
		}
		symbols := benchmarkQuerySymbols(benches)
		grouped, err := reader.QueryLatestKlines(ctx, mkt, symbols, 2, "-60d")
		if err != nil {
			continue
		}
		for _, b := range benches {
			quote := buildQuoteFromKlines(resolveBenchmarkBars(grouped, b.Symbol))
			if quote == nil {
				continue
			}
			quote["market"] = mkt
			quote["name"] = b.Name
			quote["symbol"] = b.Symbol
			items = append(items, quote)
		}
	}
	return items
}

func buildQuoteFromKlines(bars []influx.KlineBar) map[string]interface{} {
	if len(bars) == 0 {
		return nil
	}
	last := bars[len(bars)-1]
	prev := last.Close
	if len(bars) > 1 {
		prev = bars[len(bars)-2].Close
	}
	change := 0.0
	if prev != 0 {
		change = (last.Close - prev) / prev * 100
	}
	return map[string]interface{}{
		"last": last.Close, "prevClose": prev, "changePct": change,
		"tradeDate": last.Date,
	}
}

func (s *Service) loadKlines(ctx context.Context, marketName string, symbols []string) (map[string][]factor.Bar, error) {
	reader := s.influxReader()
	grouped, err := reader.QueryKlinesMany(ctx, marketName, symbols, "-400d", 320)
	if err != nil {
		return nil, err
	}
	out := map[string][]factor.Bar{}
	for sym, bars := range grouped {
		converted := make([]factor.Bar, 0, len(bars))
		for _, b := range bars {
			converted = append(converted, factor.Bar{
				Date: b.Date, Open: b.Open, High: b.High, Low: b.Low, Close: b.Close, Volume: b.Volume, Turnover: b.Turnover,
			})
		}
		key := pickSymbolKey(marketName, sym)
		if existing, ok := out[key]; !ok || len(converted) > len(existing) {
			out[key] = converted
		}
	}
	return out, nil
}

// symbolKlineQueryAliases builds the deduplicated candidate symbol list used to
// query market_price_history_daily without cross-exchange collisions (e.g.
// 000001.SH never expands to bare 000001, while bare 600885 queries both
// 600885 and 600885.SH).
func symbolKlineQueryAliases(marketName, symbol string) []string {
	raw := strings.TrimSpace(symbol)
	if raw == "" {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, 6)
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	add(raw)
	upper := strings.ToUpper(raw)
	add(upper)
	for _, a := range benchmarkSymbolAliases[upper] {
		add(a)
	}
	for _, a := range symnorm.Aliases(upper, marketName) {
		add(a)
	}
	return out
}

// loadSymbolKlines loads daily bars for a single symbol across its canonical
// and legacy spellings and resolves the result using the same normalized key
// contract as loadKlines.
func (s *Service) loadSymbolKlines(ctx context.Context, marketName, symbol string) ([]factor.Bar, error) {
	aliases := symbolKlineQueryAliases(marketName, symbol)
	if len(aliases) == 0 {
		return nil, nil
	}
	klines, err := s.loadKlines(ctx, marketName, aliases)
	if err != nil {
		return nil, err
	}
	return lookupSymbolKlines(klines, marketName, symbol), nil
}

func lookupSymbolKlines(klines map[string][]factor.Bar, marketName, symbol string) []factor.Bar {
	if len(klines) == 0 {
		return nil
	}
	if bars := klines[pickSymbolKey(marketName, symbol)]; len(bars) > 0 {
		return bars
	}
	if bars := klines[symbol]; len(bars) > 0 {
		return bars
	}
	for _, cand := range symbolKlineQueryAliases(marketName, symbol) {
		if bars := klines[pickSymbolKey(marketName, cand)]; len(bars) > 0 {
			return bars
		}
		if bars := klines[cand]; len(bars) > 0 {
			return bars
		}
	}
	return nil
}

func (s *Service) resolveInstrumentName(symbol, marketName string) string {
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	for _, inst := range factor.TargetUniverse {
		if strings.EqualFold(inst.Symbol, symbol) && inst.Market == strings.ToUpper(marketName) {
			return inst.Name
		}
	}
	return symbol
}

func (s *Service) buildAnalyzerContext(mood moodPayload) map[string]interface{} {
	indexChg := map[string]float64{}
	for _, item := range mood.Indices {
		mkt := strings.ToUpper(stringFrom(item["market"]))
		if chg, ok := item["changePct"].(float64); ok && mkt != "" && indexChg[mkt] == 0 {
			indexChg[mkt] = chg
		}
	}
	marketsCtx := map[string]interface{}{}
	for _, mkt := range marketsAll {
		open := containsString(mood.OpenMarkets, mkt)
		heat := mood.Heat[mkt]
		var heatScore interface{}
		if heat != nil {
			heatScore = heat["heatScore"]
		}
		sentField := market.SentimentField[mkt]
		marketsCtx[mkt] = map[string]interface{}{
			"open": open, "heatScore": heatScore,
			"indexChangePct": indexChg[mkt],
			"sentiment":      mood.Sentiment[sentField],
		}
	}
	return map[string]interface{}{"markets": marketsCtx, "sentiment": mood.Sentiment}
}

// loadSymbolSentiment returns latest algo_symbol_sentiment score (-100..100) per symbol for market.
// asOf empty → CURDATE(); only rows with as_of >= asOf-2 days (≈72h window).
func (s *Service) loadSymbolSentiment(ctx context.Context, mkt string, symbols []string, asOf string) (map[string]float64, error) {
	out := map[string]float64{}
	if len(symbols) == 0 {
		return out, nil
	}
	if asOf == "" {
		asOf = time.Now().In(time.FixedZone("CST", 8*3600)).Format("2006-01-02")
	}
	// chunk IN clause
	const chunk = 200
	for i := 0; i < len(symbols); i += chunk {
		j := i + chunk
		if j > len(symbols) {
			j = len(symbols)
		}
		part := symbols[i:j]
		ph := make([]string, len(part))
		args := make([]any, 0, len(part)+2)
		args = append(args, mkt, asOf)
		for k, sym := range part {
			ph[k] = "?"
			args = append(args, sym)
		}
		q := `SELECT symbol, score FROM algo_symbol_sentiment
WHERE market=? AND as_of>=DATE_SUB(?, INTERVAL 2 DAY) AND as_of<=? AND symbol IN (` + strings.Join(ph, ",") + `)
ORDER BY as_of ASC`
		args2 := append([]any{}, args[:2]...)
		args2 = append(args2, asOf)
		args2 = append(args2, args[2:]...)
		rows, err := s.db.QueryContext(ctx, q, args2...)
		if err != nil {
			return out, err
		}
		for rows.Next() {
			var sym string
			var score sql.NullFloat64
			if err := rows.Scan(&sym, &score); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if score.Valid {
				out[pickSymbolKey(mkt, sym)] = score.Float64 // last as_of wins
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}

func escapeLikePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func isShortASCIITicker(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 3 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

func stripSymbolMarketSuffix(symbol string) string {
	bare := strings.TrimSpace(symbol)
	upper := strings.ToUpper(bare)
	for _, suf := range []string{".HK", ".SH", ".SZ", ".BJ", ".US"} {
		if strings.HasSuffix(upper, suf) {
			return bare[:len(bare)-len(suf)]
		}
	}
	return bare
}

func cleanSymbolMatchTerms(symbol, name string) []string {
	terms := []string{}
	add := func(t string) {
		t = strings.TrimSpace(t)
		if len([]rune(t)) < 2 || isShortASCIITicker(t) {
			return
		}
		for _, prev := range terms {
			if strings.EqualFold(prev, t) {
				return
			}
		}
		terms = append(terms, t)
	}
	symTrim := strings.TrimSpace(symbol)
	bare := stripSymbolMarketSuffix(symTrim)
	// Do not emit bare short ASCII tickers (e.g. "A", "AI", "JD", "AMD") or "<short>.US"
	// into substring LIKE queries; rely on company name or explicit delimited ticker tokens.
	if !strings.HasSuffix(strings.ToUpper(symTrim), ".US") || !isShortASCIITicker(bare) {
		add(symTrim)
	}
	add(bare)
	cleanedName := strings.TrimSpace(name)
	for _, suffix := range []string{"股份有限公司", "控股有限公司", "集团有限公司", "有限公司", "股份", "控股", "集团", "公司"} {
		cleanedName = strings.TrimSuffix(cleanedName, suffix)
	}
	cleanedName = strings.TrimSpace(cleanedName)
	if cleanedName != "" && !strings.EqualFold(cleanedName, symTrim) {
		add(cleanedName)
	}
	return terms
}

func buildSymbolNewsMatchPatterns(symbol, resolvedName string) []string {
	patterns := make([]string, 0, 6)
	seen := map[string]bool{}
	addPat := func(p string) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		patterns = append(patterns, p)
	}
	for _, kw := range cleanSymbolMatchTerms(symbol, resolvedName) {
		if isShortASCIITicker(kw) {
			continue
		}
		addPat("%" + escapeLikePattern(kw) + "%")
	}
	// For 2-3 char ASCII tickers (e.g. AI, JD, AMD), only match explicit delimited forms
	// such as "$AI ", "[$AI]", "[AI]", or "(AI)" — never bare substring LIKE '%AI%'.
	bare := strings.ToUpper(stripSymbolMarketSuffix(symbol))
	if isShortASCIITicker(bare) && len(bare) >= 2 {
		esc := escapeLikePattern(bare)
		addPat("%$" + esc + " %")
		addPat("%[" + esc + "]%")
		addPat("%(" + esc + ")%")
	}
	return patterns
}

// loadSymbolNewsBundle loads per-symbol 72h sentiment, surge events, and top-5 matching sentiment_news titles.
// asOf 为补跑交易日（见 isPickBackfill）时按 asOf 截断：algo_symbol_sentiment.as_of 与 algo_news_event.day ∈ [asOf-3天, asOf]，
// sentiment_news 取 [asOf-2天, asOf+1天)；asOf 为空或非补跑保持 CURDATE()/UTC_TIMESTAMP() 实时语义；非法 asOf fail-closed 返回空 bundle。
func (s *Service) loadSymbolNewsBundle(ctx context.Context, marketName, symbol, name, asOf string) map[string]interface{} {
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	marketName = strings.ToUpper(strings.TrimSpace(marketName))
	out := emptySymbolNewsBundle()
	if s == nil || s.db == nil || symbol == "" {
		return out
	}
	asOfDay, backfill, err := pickBackfillAsOf(marketName, asOf)
	if err != nil {
		return out
	}
	sentCond, eventCond := "as_of >= DATE_SUB(CURDATE(), INTERVAL 3 DAY)", "day >= DATE_SUB(CURDATE(), INTERVAL 3 DAY)"
	newsCond := "COALESCE(pub_time, create_time) >= DATE_SUB(UTC_TIMESTAMP(), INTERVAL 72 HOUR)"
	var winArgs, newsArgs []any
	if backfill {
		sentCond, eventCond = "as_of >= ? AND as_of <= ?", "day >= ? AND day <= ?"
		newsCond = "COALESCE(pub_time, create_time) >= ? AND COALESCE(pub_time, create_time) < ?"
		winArgs = []any{asOfDay.AddDate(0, 0, -3).Format(pickAsOfLayout), asOfDay.Format(pickAsOfLayout)}
		newsArgs = []any{asOfDay.AddDate(0, 0, -2).Format(pickAsOfLayout), asOfDay.AddDate(0, 0, 1).Format(pickAsOfLayout)}
	}
	resolvedName := strings.TrimSpace(name)
	if resolvedName == "" {
		resolvedName = s.resolveInstrumentName(symbol, marketName)
	}
	if resolvedName == "" || strings.EqualFold(resolvedName, symbol) {
		var dbName sql.NullString
		if err := s.db.QueryRowContext(ctx, `SELECT name FROM market_instrument WHERE symbol=? AND market=? LIMIT 1`, symbol, marketName).Scan(&dbName); err == nil && dbName.Valid && strings.TrimSpace(dbName.String) != "" {
			resolvedName = strings.TrimSpace(dbName.String)
		}
	}

	var sentAsOf sql.NullString
	var score sql.NullFloat64
	var sentCount sql.NullInt64
	var lastTitle sql.NullString
	if err := s.db.QueryRowContext(ctx, `
SELECT DATE_FORMAT(as_of,'%Y-%m-%d'), score, news_count, IFNULL(last_title,'')
FROM algo_symbol_sentiment
WHERE symbol=? AND market=? AND `+sentCond+`
ORDER BY as_of DESC LIMIT 1`, append([]any{symbol, marketName}, winArgs...)...).Scan(&sentAsOf, &score, &sentCount, &lastTitle); err == nil {
		if sentAsOf.Valid && sentAsOf.String != "" {
			out["asOf"] = sentAsOf.String
		}
		if score.Valid {
			out["score"] = score.Float64
		}
		if sentCount.Valid {
			out["newsCount"] = int(sentCount.Int64)
		}
		if lastTitle.Valid && strings.TrimSpace(lastTitle.String) != "" {
			out["lastTitle"] = llm.TruncateRunes(strings.TrimSpace(lastTitle.String), 120)
		}
	}

	events := []map[string]interface{}{}
	if eRows, err := s.db.QueryContext(ctx, `
SELECT DATE_FORMAT(day,'%Y-%m-%d'), news_count, ratio, IFNULL(sample_title,'')
FROM algo_news_event
WHERE symbol=? AND market=? AND `+eventCond+`
ORDER BY day DESC LIMIT 2`, append([]any{symbol, marketName}, winArgs...)...); err == nil {
		for eRows.Next() {
			var day string
			var cnt sql.NullInt64
			var ratio sql.NullFloat64
			var sampleTitle string
			if eRows.Scan(&day, &cnt, &ratio, &sampleTitle) == nil {
				events = append(events, map[string]interface{}{
					"day":         day,
					"newsCount":   cnt.Int64,
					"ratio":       ratio.Float64,
					"sampleTitle": llm.TruncateRunes(strings.TrimSpace(sampleTitle), 120),
				})
			}
		}
		_ = eRows.Close()
	}
	out["events"] = events

	patterns := buildSymbolNewsMatchPatterns(symbol, resolvedName)
	news := []map[string]interface{}{}
	if len(patterns) > 0 {
		likes := make([]string, 0, len(patterns))
		args := make([]interface{}, 0, len(patterns)*2+len(newsArgs))
		args = append(args, newsArgs...)
		for _, pat := range patterns {
			likes = append(likes, "(title LIKE ? OR content LIKE ?)")
			args = append(args, pat, pat)
		}
		q := `SELECT title, IFNULL(source,''), DATE_FORMAT(COALESCE(pub_time, create_time), '%Y-%m-%d %H:%i')
FROM sentiment_news
WHERE COALESCE(skip_analysis,0)=0
  AND ` + newsCond + `
  AND (` + strings.Join(likes, " OR ") + `)
ORDER BY COALESCE(pub_time, create_time) DESC LIMIT 5`
		if nRows, err := s.db.QueryContext(ctx, q, args...); err == nil {
			for nRows.Next() {
				var title, src, pub string
				if nRows.Scan(&title, &src, &pub) == nil {
					news = append(news, map[string]interface{}{
						"title":   llm.TruncateRunes(strings.TrimSpace(title), 120),
						"source":  strings.TrimSpace(src),
						"pubTime": pub,
					})
				}
			}
			_ = nRows.Close()
		}
	}
	out["news"] = news
	return out
}

func emptySymbolNewsBundle() map[string]interface{} {
	return map[string]interface{}{
		"score":     nil,
		"newsCount": 0,
		"lastTitle": "",
		"events":    []map[string]interface{}{},
		"news":      []map[string]interface{}{},
	}
}

func formatSymbolNewsReview(bundle map[string]interface{}) string {
	if bundle == nil {
		return "暂无近72h个股相关新闻"
	}
	parts := []string{}
	if s, ok := bundle["score"].(float64); ok {
		parts = append(parts, fmt.Sprintf("个股舆情分 %.1f（%d条）", s, intFrom(bundle["newsCount"])))
	}
	if evs, ok := bundle["events"].([]map[string]interface{}); ok && len(evs) > 0 {
		parts = append(parts, fmt.Sprintf("突增事件 %v（%.1f倍）", evs[0]["day"], floatFrom(evs[0]["ratio"])))
	}
	if news, ok := bundle["news"].([]map[string]interface{}); ok && len(news) > 0 {
		titles := make([]string, 0, 3)
		for i, item := range news {
			if i >= 3 {
				break
			}
			if t := strings.TrimSpace(stringFrom(item["title"])); t != "" {
				titles = append(titles, t)
			}
		}
		if len(titles) > 0 {
			parts = append(parts, fmt.Sprintf("近72h新闻 %d 条：%s", len(news), strings.Join(titles, "；")))
		}
	} else if lt := strings.TrimSpace(stringFrom(bundle["lastTitle"])); lt != "" {
		parts = append(parts, "最新标题："+lt)
	}
	if len(parts) == 0 {
		return "暂无近72h个股相关新闻"
	}
	return llm.TruncateRunes(strings.Join(parts, "；"), 300)
}

// loadSymbolNewsEventRatios 取各 symbol 近期资讯突增倍数 MAX(ratio)。补跑（见 isPickBackfill）时 day ∈ [asOf-1天, asOf]；
// asOf 为空或非补跑保持 day >= CURDATE()-1 的实时语义；非法 asOf fail-closed 返回空 map。
// algo_news_event.day 为 DATE 列，直接与 YYYY-MM-DD 参数比较，列上不包函数。
func (s *Service) loadSymbolNewsEventRatios(ctx context.Context, mkt string, symbols []string, asOf string) map[string]float64 {
	out, _ := s.loadSymbolNewsEventRatiosWithErr(ctx, mkt, symbols, asOf)
	return out
}

func isMissingPickTableErr(err error) bool {
	return isMissingTableErr(err) || (err != nil && strings.Contains(strings.ToLower(err.Error()), "no such table"))
}

func (s *Service) loadSymbolNewsEventRatiosWithErr(ctx context.Context, mkt string, symbols []string, asOf string) (map[string]float64, error) {
	out := map[string]float64{}
	if s == nil || s.db == nil || len(symbols) == 0 {
		return out, nil
	}
	asOfDay, backfill, err := pickBackfillAsOf(mkt, asOf)
	if err != nil {
		return out, fmt.Errorf("pickBackfillAsOf: %w", err)
	}
	dayCond := "day >= DATE_SUB(CURDATE(), INTERVAL 1 DAY)"
	var dayArgs []any
	if backfill {
		dayCond = "day >= ? AND day <= ?"
		dayArgs = []any{asOfDay.AddDate(0, 0, -1).Format(pickAsOfLayout), asOfDay.Format(pickAsOfLayout)}
	}
	const chunk = 200
	for i := 0; i < len(symbols); i += chunk {
		j := i + chunk
		if j > len(symbols) {
			j = len(symbols)
		}
		part := symbols[i:j]
		ph := make([]string, len(part))
		args := make([]any, 0, len(part)+1+len(dayArgs))
		args = append(args, mkt)
		args = append(args, dayArgs...)
		for k, sym := range part {
			ph[k] = "?"
			args = append(args, sym)
		}
		q := `SELECT symbol, MAX(ratio) FROM algo_news_event
WHERE market=? AND ` + dayCond + ` AND symbol IN (` + strings.Join(ph, ",") + `)
GROUP BY symbol`
		rows, err := s.db.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var sym string
			var ratio sql.NullFloat64
			if err := rows.Scan(&sym, &ratio); err != nil {
				_ = rows.Close()
				return nil, err
			}
			key := pickSymbolKey(mkt, sym)
			if ratio.Valid && ratio.Float64 > out[key] {
				out[key] = ratio.Float64
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}

func isNegativeSentimentBlocked(score *float64, eventRatio float64) (bool, string) {
	if score == nil {
		return false, ""
	}
	if *score <= -50 {
		return true, fmt.Sprintf("近72h负面舆情分 %.1f <= -50", *score)
	}
	if eventRatio >= 3.0 && *score <= -20 {
		return true, fmt.Sprintf("资讯突增 %.1f倍且情绪偏空(%.1f)", eventRatio, *score)
	}
	return false, ""
}

func extractSymbolNewsRiskParams(symbolNews map[string]interface{}) (*float64, float64) {
	if symbolNews == nil {
		return nil, 0
	}
	var scorePtr *float64
	if rawScore, exists := symbolNews["score"]; exists && rawScore != nil {
		switch v := rawScore.(type) {
		case float64:
			s := v
			scorePtr = &s
		case float32:
			s := float64(v)
			scorePtr = &s
		case int:
			s := float64(v)
			scorePtr = &s
		case int64:
			s := float64(v)
			scorePtr = &s
		case *float64:
			if v != nil {
				s := *v
				scorePtr = &s
			}
		}
	}
	maxRatio := 0.0
	switch evs := symbolNews["events"].(type) {
	case []map[string]interface{}:
		for _, ev := range evs {
			if r := floatFrom(ev["ratio"]); r > maxRatio {
				maxRatio = r
			}
		}
	case []interface{}:
		for _, raw := range evs {
			if ev, ok := raw.(map[string]interface{}); ok {
				if r := floatFrom(ev["ratio"]); r > maxRatio {
					maxRatio = r
				}
			}
		}
	}
	return scorePtr, maxRatio
}

func applyAISentimentConsistencyGuard(row map[string]interface{}, symbolNews map[string]interface{}) {
	if row == nil || symbolNews == nil {
		return
	}
	scorePtr, maxRatio := extractSymbolNewsRiskParams(symbolNews)
	blocked, reason := isNegativeSentimentBlocked(scorePtr, maxRatio)
	if !blocked {
		return
	}
	row["sentimentBlocked"] = true
	if stringFrom(row["recommendation"]) == "买入" {
		row["recommendation"] = "观望"
		row["stance"] = "中性"
		if op := strings.TrimSpace(stringFrom(row["operationAdvice"])); op == "" || op == "买入" {
			row["operationAdvice"] = "观望（触发负面舆情一致性风控）"
		}
	}
	guardNote := "负面舆情风控降级：" + reason
	rw := strings.TrimSpace(stringFrom(row["riskWarning"]))
	if rw == "" || rw == "无" {
		row["riskWarning"] = guardNote
	} else if !strings.Contains(rw, reason) {
		row["riskWarning"] = rw + "；" + guardNote
	}
	if tags, ok := row["tags"].([]string); ok {
		if !containsString(tags, "负面舆情警示") {
			row["tags"] = append(tags, "负面舆情警示")
		}
	}
}

// resolveSymbolSentiment100 maps per-symbol algo_symbol_sentiment to [0, 100];
// uncovered symbols fall back to neutral 50.0, matching learner.go backtest semantics.
func resolveSymbolSentiment100(symSent map[string]float64, symbol string) float64 {
	if symSent != nil {
		if v, ok := symSent[symbol]; ok {
			vv := v
			return market.NormalizeSymbolSentiment(&vv)
		}
	}
	return 50.0
}

func (s *Service) scoreSymbolRow(ctx context.Context, symbol, name, marketName string, bars []factor.Bar, mood moodPayload) map[string]interface{} {
	pm := s.activePickModel(ctx, marketName)
	res := factor.ComputeCoreFromKlines(bars, "balanced", copyWeights(pm.Weights), marketName)
	if !res.OK {
		return nil
	}
	decision := factor.DecideSignal(res.Score, "balanced", nil)
	indexChg := map[string]float64{}
	for _, item := range mood.Indices {
		mkt := strings.ToUpper(stringFrom(item["market"]))
		if chg, ok := item["changePct"].(float64); ok && mkt != "" {
			indexChg[mkt] = chg
		}
	}
	heat := mood.Heat[marketName]
	var heatScore, sentRaw, idxChg *float64
	if heat != nil {
		if v, ok := heat["heatScore"].(float64); ok {
			heatScore = &v
		}
	}
	sentField := market.SentimentField[marketName]
	if v, ok := mood.Sentiment[sentField].(float64); ok {
		sentRaw = &v
	} else if v, ok := mood.Sentiment[sentField].(int); ok {
		f := float64(v)
		sentRaw = &f
	}
	opened := containsString(mood.OpenMarkets, marketName)
	if opened {
		if v, ok := indexChg[marketName]; ok {
			idxChg = &v
		}
	}
	symSent, err := s.loadSymbolSentiment(ctx, marketName, []string{symbol}, "")
	if err != nil {
		slog.Warn("loadSymbolSentiment", "market", marketName, "symbol", symbol, "err", err)
		symSent = nil
	}
	factorTotal := res.Score.Total
	sent100 := resolveSymbolSentiment100(symSent, pickSymbolKey(marketName, symbol))
	pickScore := market.CombinePickScore(&factorTotal, &sent100, opened)
	exp := market.ExposureScale(heatScore, idxChg, opened)
	reco, stance := market.RecoFromSignalThreshold(decision.Signal, pickScore, market.BuyThresholdForExposure(exp))
	if pm.ScoringRule == "legacy" {
		sent100 = market.NormalizeSentiment(sentRaw)
		pickScore = market.CombinePickScoreLegacy(&factorTotal, sentRaw, heatScore, idxChg, opened)
		reco, stance = market.RecoFromSignal(decision.Signal, pickScore)
	}
	tags := res.Score.Tags
	if len(tags) > 6 {
		tags = tags[:6]
	}
	if opened {
		tags = append(tags, "盘中含指数")
	} else {
		tags = append(tags, "休市无指数")
	}
	metrics := map[string]interface{}{
		"rsi14": res.Metrics.Get("rsi14", 0), "macdHist": res.Metrics.Get("macdHist", 0),
		"ma20": res.Metrics.Get("ma20", 0), "volumeRatio20": res.Metrics.Get("volumeRatio20", 0),
		"return20": res.Metrics.Get("return20", 0), "sentimentScore": sent100, "exposureScale": exp,
	}
	return map[string]interface{}{
		"symbol": symbol, "name": name, "market": marketName,
		"price": res.Metrics.Get("latestClose", 0), "changePct": res.Metrics.Get("dayChangePercent", 0),
		"factorScore": factorTotal, "pickScore": pickScore, "signal": decision.Signal,
		"recommendation": reco, "stance": stance, "confidence": decision.Confidence,
		"reason": decision.Reason, "summary": decision.Reason,
		"indicatorReview": strings.Join(tags, "、"), "sentimentReview": stringFrom(mood.Sentiment["summary"]),
		"operationAdvice": reco, "riskWarning": "无", "tags": tags, "source": "rule", "metrics": metrics,
		"klineCount": len(bars), "sentimentScore": sent100, "exposureScale": exp,
	}
}

func llmGatewayFailover(code int) bool {
	return llm.ShouldFailover(code)
}

// shouldFailoverLLM 在 429 以外的网关/服务端异常(500/504)或网络/解析/截断错误(code==0)时切换到下一个备选模型。
func shouldFailoverLLM(code int) bool {
	if code == 429 {
		return false
	}
	return code == 0 || code == 500 || code == 504 || shouldTryNextSentimentModel(code)
}

func (s *Service) listTop50(ctx context.Context, marketName, tradeDate string) ([]market.Candidate, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT symbol, name FROM market_top50_snapshot
WHERE market = ? AND trade_date = ? ORDER BY rank_no`, marketName, tradeDate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []market.Candidate{}
	for rows.Next() {
		var symbol, name sql.NullString
		if err := rows.Scan(&symbol, &name); err != nil {
			return nil, err
		}
		out = append(out, market.Candidate{
			Symbol: symbol.String, Name: name.String, Market: marketName, Category: "listed",
		})
	}
	return out, rows.Err()
}

func featuredForMarket(marketName string) []market.Candidate {
	out := []market.Candidate{}
	for _, inst := range factor.TargetUniverse {
		if inst.Market == marketName {
			out = append(out, market.Candidate{
				Symbol: inst.Symbol, Name: inst.Name, Market: inst.Market, Category: inst.Category,
			})
		}
	}
	return out
}

func nullFloat(v sql.NullFloat64) interface{} {
	if v.Valid {
		return v.Float64
	}
	return nil
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

func dumpJSON(v interface{}, limit int) string {
	if limit <= 0 {
		return "{}"
	}
	b, err := json.Marshal(v)
	if err != nil {
		b = []byte(`{}`)
	}
	if len(b) <= limit {
		return string(b)
	}
	for _, maxStr := range []int{2000, 500, 120} {
		if shrunk := shrinkJSONValue(v, maxStr, 16); shrunk != nil {
			if sb, err := json.Marshal(shrunk); err == nil && len(sb) <= limit {
				return string(sb)
			}
		}
	}
	if limit < 2 {
		return ""
	}
	best := "{}"
	if limit >= 19 {
		best = `{"_truncated":true}`
	}
	previewRunes := []rune(string(b))
	lo, hi := 0, len(previewRunes)
	if hi > limit {
		hi = limit
	}
	for lo <= hi {
		mid := (lo + hi) / 2
		cand, _ := json.Marshal(map[string]interface{}{
			"_truncated": true,
			"preview":    string(previewRunes[:mid]),
		})
		if len(cand) <= limit {
			best = string(cand)
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return best
}

func shrinkJSONValue(v interface{}, maxStrRunes, maxSlice int) interface{} {
	switch x := v.(type) {
	case string:
		return llm.TruncateRunes(x, maxStrRunes)
	case map[string]interface{}:
		out := make(map[string]interface{}, len(x))
		for k, val := range x {
			out[k] = shrinkJSONValue(val, maxStrRunes, maxSlice)
		}
		return out
	case []interface{}:
		n := len(x)
		if n > maxSlice {
			n = maxSlice
		}
		out := make([]interface{}, n)
		for i := 0; i < n; i++ {
			out[i] = shrinkJSONValue(x[i], maxStrRunes, maxSlice)
		}
		return out
	case []map[string]interface{}:
		n := len(x)
		if n > maxSlice {
			n = maxSlice
		}
		out := make([]map[string]interface{}, n)
		for i := 0; i < n; i++ {
			if m, ok := shrinkJSONValue(x[i], maxStrRunes, maxSlice).(map[string]interface{}); ok {
				out[i] = m
			}
		}
		return out
	default:
		return v
	}
}

func normalizeMarketReviewResult(parsed map[string]interface{}, fallback map[string]interface{}) map[string]interface{} {
	out := map[string]interface{}{}
	for k, v := range fallback {
		out[k] = v
	}
	if parsed == nil {
		return out
	}
	keys := []string{"title", "stance", "score", "summary", "index_review", "news_review", "sentiment_review", "outlook", "risk_warning", "key_points"}
	for _, key := range keys {
		if v := parsed[key]; v != nil && v != "" {
			out[key] = v
		}
	}
	stance := fmt.Sprint(out["stance"])
	if stance != "偏多" && stance != "偏空" && stance != "中性" {
		out["stance"] = fallback["stance"]
	}
	score := intFrom(out["score"])
	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}
	out["score"] = score
	return out
}

func quoteFromBars(bars []influx.KlineBar) map[string]interface{} {
	q := buildQuoteFromKlines(bars)
	if q == nil {
		return map[string]interface{}{}
	}
	change, _ := q["changePct"].(float64)
	text := fmt.Sprintf("%+.2f%%", change)
	q["changeRate"] = change
	q["changeText"] = text
	return q
}
