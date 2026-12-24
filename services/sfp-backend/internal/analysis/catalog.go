package analysis

import (
	"fmt"
	"strings"
)

type JobSpec struct {
	JobID         int
	Code          string
	Category      string
	Title         string
	Description   string
	InvokeTarget  string
	DefaultCron   string
	ScheduleLabel string
	Heavy         bool
	QueueType     string
	DefaultStatus string
}

var CategoryLabels = map[string]string{
	"market": "行情", "quant": "量化", "sentiment": "舆情", "trade": "交易",
}

var Catalog = []JobSpec{
	{100, "sentiment_collect", "sentiment", "舆情采集与AI分析", "采集财经资讯并调用模型给出美/港/A 影响研判。", "module_task.sentiment_task.collect_and_analyze_job", "0 0/10 * * * ?", "每 10 分钟", true, "sentiment_collect", "0"},
	{101, "market_sync", "market", "行情数据每日同步", "收盘后增量同步目标标的近十年行情到 MySQL 日K线表。", "module_task.market_task.sync_market_job", "0 30 5 * * ?", "每天 13:30 北京时间", true, "market_sync", "0"},
	{102, "quant_strategy", "quant", "量化策略每日运行", "对自选池按策略档位扫描并生成买卖信号。", "module_task.quant_task.run_strategy_job", "0 0 22 * * ?", "每天 06:00 北京时间", true, "strategy_run", "1"},
	{103, "finance_briefings", "market", "财经资讯简报刷新", "聚合内部简报与外部新闻，写入财经资讯流。", "module_task.market_task.refresh_finance_briefings_job", "0 15 * * * ?", "每小时第 15 分钟", false, "finance_briefings", "0"},
	{104, "symbol_content", "market", "标的内容缓存刷新", "刷新热门标的公告、资讯与讨论缓存，需长桥凭证。", "module_task.market_task.refresh_symbol_content_job", "0 0/30 * * * ?", "每 30 分钟", false, "symbol_content", "1"},
	{105, "factor_scan", "quant", "全市场因子日扫", "收盘后计算 Alpha101/158 与八大因子族，写入读模型快照。", "module_task.quant_task.run_daily_factor_scan_job", "0 10 22 * * ?", "每天 06:10 北京时间", true, "factor_scan", "1"},
	{106, "position_monitor", "quant", "持仓止损监控", "检查持仓浮亏，超阈值写入风控事件。", "module_task.quant_task.run_position_monitor_job", "0 0/10 * * * ?", "每 10 分钟", false, "position_monitor", "0"},
	{107, "indicator_refresh", "quant", "行情指标快照刷新", "刷新目标池最新价与涨跌快照，供看板首屏读取。", "module_task.quant_task.run_indicator_refresh_job", "0 0/15 * * * ?", "每 15 分钟", true, "indicator_refresh", "0"},
	{108, "factor_qc", "quant", "因子质检 IC/IR", "对股票池做截面 IC/IR 与五分位收益质检。", "module_task.quant_task.run_factor_qc_job", "0 40 22 * * ?", "每天 06:40 北京时间", true, "factor_qc", "1"},
	{109, "watchlist_analyze", "market", "自选清单小时分析", "综合技术指标、长桥资讯与舆情，对行情自选给出建议。", "module_task.market_task.analyze_watchlist_job", "0 20 * * * ?", "每小时第 20 分钟", true, "watchlist_analyze", "0"},
	{110, "market_review_apac", "market", "亚太收盘市场分析", "A股/港股 16:00 收盘后生成当日复盘。", "market_review", "0 35 8 * * ?", "每天 16:35 北京时间", true, "market_review", "0"},
	{111, "market_review_us", "market", "美股收盘市场分析", "美股 16:00 ET 收盘后（北京时间约 05:15）生成当日复盘。", "market_review", "0 15 21 * * ?", "每天 05:15 北京时间", true, "market_review", "0"},
	{112, "auto_trade_scan", "trade", "自动交易扫描", "全局调度：扫描美/港热度 Top50（叠加各账户美/港自选）。", "module_task.trade_task.run_auto_trade_scan_job", "0 0/15 * * * ?", "每 15 分钟", true, "auto_trade_scan", "1"},
	{113, "market_heat_cn", "market", "A股收盘热度采集", "A股收盘后拉取指数/成交额/A-D 并生成 Top50 快照。", "module_task.market_task.collect_market_heat_cn_job", "0 5 7 * * ?", "每天 15:05 北京时间", true, "market_heat_collect", "0"},
	{114, "market_heat_hk", "market", "港股收盘热度采集", "港股收盘后拉取指数/成交额/A-D 并生成 Top50 快照。", "module_task.market_task.collect_market_heat_hk_job", "0 5 8 * * ?", "每天 16:05 北京时间", true, "market_heat_collect", "0"},
	{115, "market_heat_us", "market", "美股收盘热度采集", "美股收盘后拉取指数/成交额/A-D 并生成 Top50 快照。", "module_task.market_task.collect_market_heat_us_job", "0 5 21 * * ?", "每天 05:05 北京时间", true, "market_heat_collect", "0"},
	{116, "daily_list_scan", "quant", "收盘后扫描次日策略清单", "A股收盘后扫描策略结果，生成下一交易日清单。", "module_task.quant_task.run_daily_list_scan_job", "0 20 7 * * ?", "每天 15:20 北京时间", true, "daily_list_scan", "0"},
	{117, "feishu_push", "trade", "飞书策略摘要推送", "按用户时区与交易日历推送次日策略摘要到飞书。", "module_task.trade_task.run_feishu_push_job", "0 0/5 * * * ?", "每 5 分钟", false, "feishu_push", "0"},
	{118, "daily_list_open", "trade", "开盘执行排队模拟单", "A股开盘后把排队的长桥模拟开仓送到券商。", "module_task.quant_task.run_daily_list_open_job", "0 31 1 * * ?", "每天 09:31 北京时间", true, "daily_list_open", "0"},
	{119, "stock_pick_run", "market", "全市场智能选股", "结合指标、舆情与开盘指数生成选股单。", "module_task.market_task.run_stock_pick_job", "0 50 7,8,21 * * ?", "每天 15:50 / 16:50 / 05:50 北京时间", true, "stock_pick_run", "0"},
	{121, "eod_kline_cn", "market", "A股收盘拉日K与分时", "15:00 收盘后增量日K与分时写入 MySQL。", "module_task.market_task.eod_kline_sync_cn_job", "0 25 7 * * ?", "每天 15:25 北京时间", true, "eod_kline_sync", "0"},
	{122, "eod_kline_hk", "market", "港股收盘拉日K与分时", "16:00 收盘后增量日K与分时写入 MySQL。", "module_task.market_task.eod_kline_sync_hk_job", "0 25 8 * * ?", "每天 16:25 北京时间", true, "eod_kline_sync", "0"},
	{123, "eod_kline_us", "market", "美股收盘拉日K与分时", "美股收盘后增量日K与分时写入 MySQL。", "module_task.market_task.eod_kline_sync_us_job", "0 25 21 * * ?", "每天 05:25 北京时间", true, "eod_kline_sync", "0"},
	{124, "board_warmup", "market", "看板行情缓存预热", "每 10 分钟预热全市场看板行情缓存，降低首屏查询延迟。", "board_warmup", "0 0/10 * * * ?", "每 10 分钟", false, "board_warmup", "0"},
	{169, "bark_push", "trade", "Bark智能推送", "按三地交易日历推送盘前战报、收盘复盘及P0高危/运维告警到Bark。", "bark_push", "0 0/5 * * * ?", "每 5 分钟", false, "bark_push", "0"},
}

var ByID = map[int]JobSpec{}

func init() {
	for _, spec := range Catalog {
		ByID[spec.JobID] = spec
	}
}

func CategoryLabel(category string) string {
	if label, ok := CategoryLabels[category]; ok {
		return label
	}
	return category
}

var (
	cronDowNameToQuartz = map[string]int{
		"SUN": 1, "MON": 2, "TUE": 3, "WED": 4, "THU": 5, "FRI": 6, "SAT": 7,
	}
	quartzDowCN = [8]string{
		"", "周日", "周一", "周二", "周三", "周四", "周五", "周六",
	}
	cnWeekDisplayOrder = []int{2, 3, 4, 5, 6, 7, 1}
)

// HumanizeCron translates a UTC Quartz 6/7-field cron expression into a human-readable
// Beijing time (UTC+8) schedule description, including day-of-week fields and cross-day
// weekday shifts (e.g. UTC Sat 22:00 -> Beijing Sun 06:00).
func HumanizeCron(expr string) string {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return "--"
	}
	parts := strings.Fields(trimmed)
	if len(parts) < 6 {
		return trimmed
	}
	minute, hour, dom, month, dow := parts[1], parts[2], parts[3], parts[4], parts[5]
	if month != "*" {
		return trimmed
	}
	dowDays, dowRestricted, ok := parseCronDow(dow)
	if !ok {
		return trimmed
	}
	domAny := dom == "*" || dom == "?"

	// 1. 分钟步长表达式（如 0 0/10 * * * ? 或 0 0/30 9-16 * * ?）
	if idx := strings.IndexByte(minute, '/'); idx >= 0 {
		step := atoi(minute[idx+1:])
		if step > 0 && domAny {
			if hour == "*" {
				if !dowRestricted {
					return fmt.Sprintf("每 %d 分钟", step)
				}
				return fmt.Sprintf("%s 每 %d 分钟", formatQuartzDowLabel(dowDays), step)
			}
			if startH, endH, isRange := parseCronHourRange(hour); isRange {
				bjStart, startShift := (startH+8)%24, (startH+8)/24
				bjEnd, endShift := (endH+8)%24, (endH+8)/24
				prefix := "每天"
				if dowRestricted {
					prefix = formatQuartzDowLabel(shiftQuartzDows(dowDays, startShift))
				}
				endStr := fmt.Sprintf("%02d:59", bjEnd)
				if endShift > startShift {
					endStr = fmt.Sprintf("次日%02d:59", bjEnd)
				}
				return fmt.Sprintf("%s %02d:00-%s 每 %d 分钟（北京时间）", prefix, bjStart, endStr, step)
			}
		}
		return trimmed
	}

	// 2. 每小时固定分钟（如 0 15 * * * ?）
	if hour == "*" && domAny {
		if m := atoi(minute); m >= 0 && m <= 59 {
			if !dowRestricted {
				return fmt.Sprintf("每小时第 %d 分钟", m)
			}
			return fmt.Sprintf("%s 每小时第 %d 分钟", formatQuartzDowLabel(dowDays), m)
		}
		return trimmed
	}

	// 3. 固定小时（支持逗号多小时列表与范围）+ 固定分钟（支持逗号列表）
	hours, hOK := parseCronIntList(hour, 0, 23)
	minutes, mOK := parseCronIntList(minute, 0, 59)
	if !hOK || !mOK || len(hours) == 0 || len(minutes) == 0 {
		return trimmed
	}

	if domAny {
		if !dowRestricted {
			times := formatBeijingClockList(hours, minutes)
			return fmt.Sprintf("每天 %s 北京时间", strings.Join(times, " / "))
		}
		var sameDayHours, nextDayHours []int
		for _, h := range hours {
			if h+8 >= 24 {
				nextDayHours = append(nextDayHours, h)
			} else {
				sameDayHours = append(sameDayHours, h)
			}
		}
		var segments []string
		if len(sameDayHours) > 0 {
			times := formatBeijingClockList(sameDayHours, minutes)
			segments = append(segments, fmt.Sprintf("%s %s", formatQuartzDowLabel(dowDays), strings.Join(times, " / ")))
		}
		if len(nextDayHours) > 0 {
			times := formatBeijingClockList(nextDayHours, minutes)
			shifted := shiftQuartzDows(dowDays, 1)
			segments = append(segments, fmt.Sprintf("%s %s", formatQuartzDowLabel(shifted), strings.Join(times, " / ")))
		}
		if len(segments) > 0 {
			return strings.Join(segments, "；") + " 北京时间"
		}
		return trimmed
	}

	// 4. 每月固定日（无跨日偏移时直接展示北京时间）
	if !dowRestricted {
		if domDay := atoi(dom); domDay >= 1 && domDay <= 31 {
			allSameDay := true
			for _, h := range hours {
				if h+8 >= 24 {
					allSameDay = false
					break
				}
			}
			if allSameDay {
				times := formatBeijingClockList(hours, minutes)
				return fmt.Sprintf("每月 %d 日 %s 北京时间", domDay, strings.Join(times, " / "))
			}
		}
	}

	return trimmed
}

func formatBeijingClockList(utcHours, minutes []int) []string {
	out := make([]string, 0, len(utcHours)*len(minutes))
	for _, h := range utcHours {
		bjH := (h + 8) % 24
		for _, m := range minutes {
			out = append(out, fmt.Sprintf("%02d:%02d", bjH, m))
		}
	}
	return out
}

func parseCronHourRange(raw string) (int, int, bool) {
	idx := strings.IndexByte(raw, '-')
	if idx <= 0 || idx >= len(raw)-1 {
		return 0, 0, false
	}
	a := atoi(raw[:idx])
	b := atoi(raw[idx+1:])
	if a < 0 || a > 23 || b < 0 || b > 23 || a > b {
		return 0, 0, false
	}
	return a, b, true
}

func parseCronIntList(raw string, minV, maxV int) ([]int, bool) {
	if raw == "" || raw == "*" || raw == "?" {
		return nil, false
	}
	var out []int
	seen := map[int]bool{}
	for _, seg := range strings.Split(raw, ",") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			return nil, false
		}
		if idx := strings.IndexByte(seg, '-'); idx >= 0 {
			a := atoi(seg[:idx])
			b := atoi(seg[idx+1:])
			if a < minV || b > maxV || a > b {
				return nil, false
			}
			for v := a; v <= b; v++ {
				if !seen[v] {
					seen[v] = true
					out = append(out, v)
				}
			}
		} else {
			v := atoi(seg)
			if v < minV || v > maxV {
				return nil, false
			}
			if !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	return out, len(out) > 0
}

// parseCronDow parses Quartz day-of-week field (1=SUN..7=SAT, 0 also accepted as SUN,
// plus SUN..SAT names, ranges including circular SAT-SUN, and comma lists).
func parseCronDow(raw string) ([]int, bool, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "*" || raw == "?" {
		return nil, false, true
	}
	var present [8]bool
	for _, seg := range strings.Split(raw, ",") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			return nil, false, false
		}
		if idx := strings.IndexByte(seg, '-'); idx >= 0 {
			a, ok1 := parseCronDowAtom(seg[:idx])
			b, ok2 := parseCronDowAtom(seg[idx+1:])
			if !ok1 || !ok2 {
				return nil, false, false
			}
			if a <= b {
				for v := a; v <= b; v++ {
					present[v] = true
				}
			} else {
				// 跨周循环范围（如 SAT-SUN / 7-1）
				for v := a; v <= 7; v++ {
					present[v] = true
				}
				for v := 1; v <= b; v++ {
					present[v] = true
				}
			}
		} else {
			v, ok := parseCronDowAtom(seg)
			if !ok {
				return nil, false, false
			}
			present[v] = true
		}
	}
	days := make([]int, 0, 7)
	for d := 1; d <= 7; d++ {
		if present[d] {
			days = append(days, d)
		}
	}
	if len(days) == 0 {
		return nil, false, false
	}
	if len(days) == 7 {
		return nil, false, true
	}
	return days, true, true
}

func parseCronDowAtom(raw string) (int, bool) {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if v, ok := cronDowNameToQuartz[s]; ok {
		return v, true
	}
	n := atoi(s)
	if n == 0 {
		return 1, true // 兼容 0 表示周日
	}
	if n >= 1 && n <= 7 {
		return n, true
	}
	return 0, false
}

func shiftQuartzDow(d, delta int) int {
	return ((d-1+delta)%7+7)%7 + 1
}

func shiftQuartzDows(days []int, delta int) []int {
	if delta == 0 || len(days) == 0 {
		return days
	}
	out := make([]int, len(days))
	for i, d := range days {
		out[i] = shiftQuartzDow(d, delta)
	}
	return out
}

func formatQuartzDowLabel(days []int) string {
	var present [8]bool
	count := 0
	for _, d := range days {
		if d >= 1 && d <= 7 && !present[d] {
			present[d] = true
			count++
		}
	}
	if count == 0 || count == 7 {
		return "每天"
	}
	if count == 1 {
		for d := 1; d <= 7; d++ {
			if present[d] {
				return "每" + quartzDowCN[d]
			}
		}
	}
	if count >= 3 {
		// 检测循环周上是否为单一连续区间（如 2-6 周一至周五、3-7 周二至周六、1-5 周日至周四）
		starts := 0
		startDay := 0
		for d := 1; d <= 7; d++ {
			prev := shiftQuartzDow(d, -1)
			if present[d] && !present[prev] {
				starts++
				startDay = d
			}
		}
		if starts == 1 {
			endDay := shiftQuartzDow(startDay, count-1)
			return quartzDowCN[startDay] + "至" + quartzDowCN[endDay]
		}
	}
	names := make([]string, 0, count)
	for _, d := range cnWeekDisplayOrder {
		if present[d] {
			names = append(names, quartzDowCN[d])
		}
	}
	return "每" + strings.Join(names, "、")
}

func atoi(s string) int {
	if s == "" {
		return -1
	}
	n := 0
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return -1
		}
		n = n*10 + int(ch-'0')
	}
	return n
}
