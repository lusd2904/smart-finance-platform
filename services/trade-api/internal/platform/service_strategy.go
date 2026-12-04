package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/trade-exec"
)

func (s *Service) ListStrategyProfiles(ctx context.Context, userID int) ([]StrategyProfileView, error) {
	_ = s.Repo.EnsureSeedProfiles(ctx)
	rows, err := s.Repo.ListStrategyProfiles(ctx)
	if err != nil {
		return nil, err
	}
	overlays := map[string]StrategyProfile{}
	if userID > 0 {
		userRows, _ := s.Repo.ListUserStrategyProfiles(ctx, userID)
		for _, u := range userRows {
			overlays[u.Code] = u
		}
	}
	active := ""
	if userID > 0 {
		active = s.Repo.GetBoundProfile(ctx, userID)
	}
	out := make([]StrategyProfileView, 0, len(rows))
	for _, r := range rows {
		src := r
		accountOwned := false
		if o, ok := overlays[r.Code]; ok {
			src = o
			accountOwned = true
		}
		out = append(out, StrategyProfileView{
			ProfileCode: r.Code, ProfileName: src.Name,
			Config:       parseJSONMap(src.ConfigJSON),
			UpdateTime:   formatNullableTime(src.UpdateTime),
			AccountOwned: accountOwned,
			Active:       userID > 0 && r.Code == active,
		})
	}
	return out, nil
}

func (s *Service) SaveStrategyProfile(ctx context.Context, userID int, code, name string, config map[string]interface{}) error {
	code = strings.ToLower(strings.TrimSpace(code))
	if code != "conservative" && code != "balanced" && code != "aggressive" {
		return fmt.Errorf("策略档位无效，请选择 conservative / balanced / aggressive")
	}
	_ = s.Repo.EnsureSeedProfiles(ctx)
	raw, _ := json.Marshal(config)
	if userID > 0 {
		return s.Repo.UpsertUserStrategyProfile(ctx, userID, code, name, string(raw))
	}
	return s.Repo.UpsertGlobalStrategyProfile(ctx, code, name, string(raw))
}

func (s *Service) BindStrategy(ctx context.Context, userID int, code string) (string, error) {
	code = strings.ToLower(strings.TrimSpace(code))
	if code != "conservative" && code != "balanced" && code != "aggressive" {
		return "", fmt.Errorf("策略档位无效，请选择 conservative / balanced / aggressive")
	}
	if err := s.Repo.BindUserStrategy(ctx, userID, code); err != nil {
		return "", err
	}
	return code, nil
}

func (s *Service) ResolveProfile(ctx context.Context, userID int, override string) string {
	return s.Repo.BoundProfile(ctx, userID, override)
}

func (s *Service) ListRiskRules(ctx context.Context, userID int, isAdmin bool) ([]RiskRuleView, error) {
	_ = s.Repo.EnsureSeedProfiles(ctx)
	rows, err := s.Repo.ListRiskRulesForUser(ctx, userID, isAdmin)
	if err != nil {
		return nil, err
	}
	out := make([]RiskRuleView, 0, len(rows))
	for _, r := range rows {
		out = append(out, RiskRuleView{
			RuleID: r.ID, UserID: r.UserID, RuleName: r.Name, RuleType: r.Type, Symbol: r.Symbol,
			Threshold: r.Threshold, Enabled: r.Enabled, Remark: r.Remark, CreateTime: r.CreateTime,
		})
	}
	return out, nil
}

func (s *Service) SaveRiskRule(ctx context.Context, userID int, isAdmin bool, payload map[string]interface{}) (int64, error) {
	_ = s.Repo.EnsureSeedProfiles(ctx)
	name := str(payload["ruleName"])
	if name == "" {
		name = "规则"
	}
	typ := strOr(payload["ruleType"], "position")
	symbol := str(payload["symbol"])
	thr := num(payload["threshold"])
	enabled := strOr(payload["enabled"], "1")
	remark := str(payload["remark"])
	if id := intNum(payload["ruleId"]); id > 0 {
		if err := s.Repo.UpdateRiskRule(ctx, id, userID, isAdmin, name, typ, symbol, thr, enabled, remark); err != nil {
			return 0, err
		}
		return int64(id), nil
	}
	ownerID := userID
	if isAdmin {
		ownerID = 0
	}
	return s.Repo.AddRiskRule(ctx, ownerID, name, typ, symbol, thr, enabled, remark)
}

func (s *Service) DeleteRiskRule(ctx context.Context, id, userID int, isAdmin bool) error {
	return s.Repo.DeleteRiskRule(ctx, id, userID, isAdmin)
}

func (s *Service) ListRiskEvents(ctx context.Context, userID, limit int, status string) ([]map[string]interface{}, error) {
	if userID <= 0 {
		return []map[string]interface{}{}, nil
	}
	_, _ = s.Repo.ExpireOverdueRiskEvents(ctx, userID, 24)
	rows, err := s.Repo.ListRiskEvents(ctx, userID, limit, status)
	if err != nil {
		return []map[string]interface{}{}, nil //nolint:nilerr // 列表降级返回空切片，保持接口 200 契约
	}
	now := time.Now().UTC()
	out := make([]map[string]interface{}, 0, len(rows))
	for _, e := range rows {
		st := effectiveStatus(e.ReviewStatus, e.Handled, e.CreateTime, now)
		out = append(out, map[string]interface{}{
			"eventId": e.ID, "ruleId": nullableInt64(e.RuleID), "eventLevel": e.Level,
			"title": e.Title, "content": e.Content, "symbol": e.Symbol,
			"handled": handledFlag(st), "reviewStatus": st, "reviewStatusLabel": statusLabel(st),
			"handleRemark": nullableString(e.HandleRemark), "handledBy": nullableString(e.HandledBy),
			"handleTime": formatSQLTime(e.HandleTime), "createTime": e.CreateTime.Format("2006-01-02 15:04:05"),
		})
	}
	return out, nil
}

func (s *Service) EvaluateRisk(ctx context.Context, userID int) (*EvaluateRiskResult, error) {
	if userID <= 0 {
		return &EvaluateRiskResult{Message: "无法识别当前用户"}, nil
	}
	rules, err := s.ListRiskRules(ctx, userID, false)
	if err != nil {
		return nil, err
	}
	enabled := filterEnabledRules(rules)
	if len(enabled) == 0 {
		return &EvaluateRiskResult{}, nil
	}

	var account tradeexec.Account
	var positions []tradeexec.Position
	var quotes []tradeexec.Quote
	fx := tradeexec.NewFxRates()
	if s.Broker != nil {
		if creds, cerr := s.Repo.LoadCreds(ctx, userID, s.CredentialKey, s.JWTSecret, s.AppEnv); cerr == nil && creds.Configured() {
			if acc, aerr := s.Broker.AccountBalance(ctx, creds); aerr == nil {
				account = acc
			}
			if pos, perr := s.Broker.Positions(ctx, creds); perr == nil {
				positions = pos
			}
			quotes, fx = s.fetchPositionQuotesAndFx(ctx, creds, positions)
		}
	}

	var portDrawdown *float64
	if hasRuleType(enabled, "drawdown") && len(positions) > 0 && s.Influx != nil {
		if dd := s.computePortfolioDrawdown(ctx, positions, quotes, fx, 60); dd != nil {
			portDrawdown = dd
		}
	}

	signals, _ := s.Repo.ListRecentStrategySignals(ctx, userID, 30)
	hits := evaluateRiskRules(enabled, account, positions, quotes, fx, portDrawdown, signals)
	created := 0
	for _, hit := range hits {
		var ruleID *int
		if hit.RuleID > 0 {
			rid := hit.RuleID
			ruleID = &rid
		}
		if err := s.Repo.AddRiskEvent(ctx, userID, ruleID, hit.Level, hit.Title, hit.Content, hit.Symbol, "pending_review", "0"); err == nil {
			created++
		}
	}
	if created > 0 {
		_ = s.Repo.AddNotification(ctx, userID, fmt.Sprintf("风控扫描产生 %d 条事件", created), "请查看风控事件列表", "warning", "risk")
	}
	return &EvaluateRiskResult{
		Created:          created,
		Rules:            len(enabled),
		PositionsChecked: len(positions),
		SignalsChecked:   len(signals),
	}, nil
}

func (s *Service) UpdateRiskEventStatus(ctx context.Context, userID, eventID int, payload map[string]interface{}, operator string) (map[string]interface{}, error) {
	_, _ = s.Repo.ExpireOverdueRiskEvents(ctx, userID, 24)
	event, err := s.Repo.GetRiskEvent(ctx, userID, eventID)
	if err != nil {
		return nil, err
	}
	if event == nil {
		return nil, fmt.Errorf("风控事件不存在")
	}
	now := time.Now().UTC()
	current := effectiveStatus(event.ReviewStatus, event.Handled, event.CreateTime, now)
	target := str(payload["reviewStatus"])
	if target == "" {
		target = str(payload["status"])
	}
	if target == "" {
		if str(payload["handled"]) == "1" {
			target = "confirmed"
		} else if str(payload["handled"]) == "0" {
			target = "need_review"
		}
	}
	remark := str(payload["handleRemark"])
	if remark == "" {
		remark = str(payload["remark"])
	}
	change, err := applyStatusChange(current, target, remark, operator, now)
	if err != nil {
		return nil, err
	}
	ok, err := s.Repo.UpdateRiskEventStatus(ctx, userID, eventID, event.ReviewStatus, change.Handled, change.ReviewStatus,
		change.HandleRemark, change.HandledBy, change.HandleTime)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("风控事件状态已变更，请刷新后重试")
	}
	_ = s.Repo.AddNotification(ctx, userID, fmt.Sprintf("风控事件已%s", statusLabel(change.ReviewStatus)),
		fmt.Sprintf("事件 #%d %s · %s", eventID, event.Symbol, change.HandleRemark), "warning", "risk")
	return map[string]interface{}{
		"eventId": eventID, "reviewStatus": change.ReviewStatus,
		"reviewStatusLabel": statusLabel(change.ReviewStatus), "handled": change.Handled,
		"handleRemark": change.HandleRemark, "handledBy": change.HandledBy,
	}, nil
}

type riskHit struct {
	RuleID  int
	Level   string
	Title   string
	Content string
	Symbol  string
}

func (s *Service) fetchPositionQuotesAndFx(ctx context.Context, creds tradeexec.Creds, positions []tradeexec.Position) ([]tradeexec.Quote, tradeexec.FxRates) {
	fx := tradeexec.NewFxRates()
	if s.Broker == nil || !creds.Configured() {
		return nil, fx
	}
	if fxQuotes, err := s.Broker.RealtimeQuotes(ctx, creds, []string{"USDHKD", "USDCNH"}, "US"); err == nil {
		fx.USDHKD, fx.Sources["USDHKD"] = tradeexec.PickRateFromQuotes(fxQuotes, "USDHKD", tradeexec.FallbackUSDHKD)
		fx.USDCNY, fx.Sources["USDCNH"] = tradeexec.PickRateFromQuotes(fxQuotes, "USDCNH", tradeexec.FallbackUSDCNY)
	}
	byMarket := map[string][]string{}
	seen := map[string]struct{}{}
	for _, pos := range positions {
		if pos.Symbol == "" {
			continue
		}
		code, mkt := tradeexec.ParseSymbolMarket(pos.Symbol, "US")
		lb := tradeexec.ToLongbridgeSymbol(code, mkt)
		key := mkt + "|" + lb
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		byMarket[mkt] = append(byMarket[mkt], lb)
	}
	var allQuotes []tradeexec.Quote
	for mkt, syms := range byMarket {
		if q, err := s.Broker.RealtimeQuotes(ctx, creds, syms, mkt); err == nil {
			allQuotes = append(allQuotes, q...)
		}
	}
	return allQuotes, fx
}

func (s *Service) computePortfolioDrawdown(ctx context.Context, positions []tradeexec.Position, quotes []tradeexec.Quote, fx tradeexec.FxRates, window int) *float64 {
	weights := map[string]float64{}
	markets := map[string]string{}
	symByKey := map[string]string{}
	for i, pos := range positions {
		if i >= maxPositionsTearsheet {
			break
		}
		code, mkt := tradeexec.ParseSymbolMarket(pos.Symbol, "US")
		last := pos.LastPrice
		if last <= 0 {
			last = tradeexec.QuoteLastForSymbol(quotes, code, mkt, len(positions))
		}
		mvUSD := tradeexec.ExistingPositionMarketValue(&pos, last, &fx)
		if mvUSD <= 0 {
			continue
		}
		key := mkt + "|" + code
		weights[key] += mvUSD
		markets[key] = mkt
		symByKey[key] = code
	}
	series := map[string]map[string]float64{}
	for key, mkt := range markets {
		bars, err := s.Influx.QueryKlines(ctx, mkt, symByKey[key], fmt.Sprintf("-%dd", window+45), "now()", nil)
		if err != nil || len(bars) == 0 {
			continue
		}
		if dm := dailyReturnsByDate(bars); len(dm) >= minReturns {
			series[key] = dm
		}
	}
	port := weightedReturns(series, weights)
	if len(port) < minReturns {
		return nil
	}
	dd := maxDrawdown(port)
	return &dd
}

func hasRuleType(rules []RiskRuleView, target string) bool {
	for _, r := range rules {
		if normalizeRiskRuleType(r.RuleType) == target {
			return true
		}
	}
	return false
}

func normalizeRiskRuleType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "position", "max_position":
		return "max_position"
	case "concentration":
		return "concentration"
	case "loss", "daily_loss":
		return "daily_loss"
	case "drawdown", "max_drawdown":
		return "drawdown"
	case "factor", "score", "signal":
		return "factor"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func evaluateRiskRules(
	rules []RiskRuleView,
	account tradeexec.Account,
	positions []tradeexec.Position,
	quotes []tradeexec.Quote,
	fx tradeexec.FxRates,
	portDrawdown *float64,
	signals []StrategySignal,
) []riskHit {
	type posMetric struct {
		code        string
		market      string
		qty         float64
		cost        float64
		last        float64
		prevClose   float64
		mvUSD       float64
		dailyPnlUSD float64
	}
	if fx.USDHKD <= 0 || fx.USDCNY <= 0 {
		fx = tradeexec.NewFxRates()
	}
	posMetrics := make([]posMetric, 0, len(positions))
	totalMV := 0.0
	totalDailyPnlUSD := 0.0
	for _, pos := range positions {
		code, mkt := tradeexec.ParseSymbolMarket(pos.Symbol, "US")
		last := pos.LastPrice
		prevClose := 0.0
		for _, q := range quotes {
			if tradeexec.QuoteLastForSymbol([]tradeexec.Quote{q}, code, mkt, 1) > 0 &&
				len(tradeexec.SymbolMatchKeys(q.Symbol)) > 0 &&
				keysIntersect(tradeexec.SymbolMatchKeys(pos.Symbol), tradeexec.SymbolMatchKeys(q.Symbol)) {
				if last <= 0 {
					last = q.LastDone
					if last <= 0 {
						last = q.Last
					}
				}
				prevClose = q.PrevClose
				break
			}
		}
		if last <= 0 {
			last = pos.CostPrice
		}
		mvUSD := tradeexec.ExistingPositionMarketValue(&pos, last, &fx)
		qty := tradeexec.PositionQuantity(&pos)
		dailyPnl := 0.0
		if prevClose > 0 && last > 0 && qty > 0 {
			dailyPnl = fx.ToUSD((last-prevClose)*qty, fx.OrderCurrency(mkt))
		}
		totalMV += mvUSD
		totalDailyPnlUSD += dailyPnl
		posMetrics = append(posMetrics, posMetric{
			code: code, market: mkt, qty: qty, cost: pos.CostPrice, last: last,
			prevClose: prevClose, mvUSD: mvUSD, dailyPnlUSD: dailyPnl,
		})
	}
	netAssets := tradeexec.PickNetAssets(account, fx)
	if netAssets <= 0 {
		netAssets = totalMV
	}

	var hits []riskHit
	for _, rule := range rules {
		thr := rule.Threshold
		if thr <= 0 {
			continue
		}
		ruleID := rule.RuleID
		ruleName := strOr(rule.RuleName, "风控规则")
		ruleSym := strings.ToUpper(strings.TrimSpace(rule.Symbol))
		typ := normalizeRiskRuleType(rule.RuleType)

		switch typ {
		case "max_position":
			if netAssets <= 0 {
				continue
			}
			for _, pm := range posMetrics {
				if ruleSym != "" && pm.code != ruleSym {
					continue
				}
				pct := pm.mvUSD / netAssets * 100
				if pct > thr {
					lvl := "warn"
					if pct > thr*1.5 {
						lvl = "danger"
					}
					hits = append(hits, riskHit{
						RuleID: ruleID, Level: lvl, Symbol: pm.code,
						Title:   fmt.Sprintf("%s · %s", ruleName, pm.code),
						Content: fmt.Sprintf("标的 %s 持仓占比 %.2f%% 超过单票上限 %.2f%%（市值 $%.2f / 净资产 $%.2f）", pm.code, pct, thr, pm.mvUSD, netAssets),
					})
				}
			}
		case "concentration":
			denom := netAssets
			if denom <= 0 {
				denom = totalMV
			}
			if denom <= 0 {
				continue
			}
			for _, pm := range posMetrics {
				if ruleSym != "" && pm.code != ruleSym {
					continue
				}
				pct := pm.mvUSD / denom * 100
				if pct > thr {
					hits = append(hits, riskHit{
						RuleID: ruleID, Level: "warn", Symbol: pm.code,
						Title:   fmt.Sprintf("%s · %s", ruleName, pm.code),
						Content: fmt.Sprintf("标的 %s 集中度 %.2f%% 超过警戒线 %.2f%%（市值 $%.2f）", pm.code, pct, thr, pm.mvUSD),
					})
				}
			}
		case "daily_loss":
			triggered := false
			if ruleSym == "" && netAssets > 0 && totalDailyPnlUSD < 0 {
				portLossPct := (-totalDailyPnlUSD / netAssets) * 100
				if portLossPct >= thr {
					triggered = true
					hits = append(hits, riskHit{
						RuleID: ruleID, Level: "danger", Symbol: "PORTFOLIO",
						Title:   fmt.Sprintf("%s · 组合", ruleName),
						Content: fmt.Sprintf("组合当日亏损 %.2f%%（-$%.2f）触发 %.2f%% 亏损熔断阈值", portLossPct, -totalDailyPnlUSD, thr),
					})
				}
			}
			if !triggered {
				for _, pm := range posMetrics {
					if ruleSym != "" && pm.code != ruleSym {
						continue
					}
					lossPct := 0.0
					basis := "当日跌幅"
					if pm.prevClose > 0 && pm.last > 0 {
						lossPct = (pm.prevClose - pm.last) / pm.prevClose * 100
					} else if pm.cost > 0 && pm.last > 0 {
						basis = "持仓浮亏"
						lossPct = (pm.cost - pm.last) / pm.cost * 100
					}
					if lossPct >= thr {
						hits = append(hits, riskHit{
							RuleID: ruleID, Level: "danger", Symbol: pm.code,
							Title:   fmt.Sprintf("%s · %s", ruleName, pm.code),
							Content: fmt.Sprintf("标的 %s %s %.2f%% 触发 %.2f%% 亏损阈值", pm.code, basis, lossPct, thr),
						})
					}
				}
			}
		case "drawdown":
			if ruleSym == "" && portDrawdown != nil {
				ddPct := -(*portDrawdown) * 100
				if ddPct >= thr {
					hits = append(hits, riskHit{
						RuleID: ruleID, Level: "danger", Symbol: "PORTFOLIO",
						Title:   fmt.Sprintf("%s · 组合", ruleName),
						Content: fmt.Sprintf("组合最大回撤 %.2f%% 超过 %.2f%% 回撤阈值", ddPct, thr),
					})
				}
			}
			for _, pm := range posMetrics {
				if ruleSym != "" && pm.code != ruleSym {
					continue
				}
				if pm.cost > 0 && pm.last > 0 {
					ddPct := (pm.cost - pm.last) / pm.cost * 100
					if ddPct >= thr {
						hits = append(hits, riskHit{
							RuleID: ruleID, Level: "warn", Symbol: pm.code,
							Title:   fmt.Sprintf("%s · %s", ruleName, pm.code),
							Content: fmt.Sprintf("标的 %s 相对成本回撤 %.2f%% 超过 %.2f%% 阈值", pm.code, ddPct, thr),
						})
					}
				}
			}
		case "factor":
			for i, sig := range signals {
				if i >= 20 {
					break
				}
				if ruleSym != "" && strings.ToUpper(sig.Symbol) != ruleSym {
					continue
				}
				if sig.Score > 0 && sig.Score < thr {
					hits = append(hits, riskHit{
						RuleID: ruleID, Level: "warn", Symbol: sig.Symbol,
						Title:   fmt.Sprintf("%s · %s", ruleName, sig.Symbol),
						Content: fmt.Sprintf("标的 %s 综合分 %.2f 低于因子阈值 %.0f（signal=%s）", sig.Symbol, sig.Score, thr, sig.Signal),
					})
				}
			}
		}
	}
	return hits
}

func keysIntersect(a, b map[string]struct{}) bool {
	for k := range a {
		if _, ok := b[k]; ok {
			return true
		}
	}
	return false
}

func filterEnabledRules(rules []RiskRuleView) []RiskRuleView {
	out := make([]RiskRuleView, 0, len(rules))
	for _, r := range rules {
		if r.Enabled == "1" {
			out = append(out, r)
		}
	}
	return out
}

func normalizeProfile(code string) string {
	c := strings.ToLower(strings.TrimSpace(code))
	if c == "conservative" || c == "balanced" || c == "aggressive" {
		return c
	}
	return "balanced"
}
