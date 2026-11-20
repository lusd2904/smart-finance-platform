// Package jobspec is the single source of truth for Redis job queue names and
// job-type-to-queue routing shared by sfp-scheduler, API gateways, and workers.
package jobspec

import "sort"

type QueueName string

const (
	QueueMarket QueueName = "market"
	QueueQuant  QueueName = "quant"
	QueueLLM    QueueName = "llm"
)

var queueKeys = map[QueueName]string{
	QueueMarket: "sfp:job:queue:market",
	QueueQuant:  "sfp:job:queue:quant",
	QueueLLM:    "sfp:job:queue:llm",
}

// JobGroups maps every supported native Go job type to its Redis worker queue.
// Keeping this map in one shared module prevents scheduler/API/worker drift.
var JobGroups = map[string]QueueName{
	// market-worker queue
	"market_sync":            QueueMarket,
	"finance_briefings":      QueueMarket,
	"board_warmup":           QueueMarket,
	"symbol_content":         QueueMarket,
	"market_heat_collect":    QueueMarket,
	"market_heat_snapshot":   QueueMarket,
	"eod_kline_sync":         QueueMarket,
	"listings_sync":          QueueMarket,
	"klines_slow":            QueueMarket,
	"earnings_calendar_sync": QueueMarket,
	"symbol_detail_snapshot": QueueMarket,
	"split_adjust":           QueueMarket,
	"mysql_to_influx":        QueueMarket,

	// quant-worker queue
	"factor_scan":       QueueQuant,
	"factor_qc":         QueueQuant,
	"indicator_refresh": QueueQuant,
	"strategy_run":      QueueQuant,
	"position_monitor":  QueueQuant,
	"daily_list_scan":   QueueQuant,
	"daily_list_open":   QueueQuant,
	"auto_trade_scan":   QueueQuant,

	// notify-worker (llm) queue
	"sentiment_collect":  QueueLLM,
	"sentiment_analyze":  QueueLLM,
	"watchlist_analyze":  QueueLLM,
	"daily_review":       QueueLLM,
	"req_send":           QueueLLM,
	"req_summarize":      QueueLLM,
	"feishu_push":        QueueLLM,
	"stock_pick_run":     QueueLLM,
	"market_review":      QueueLLM,
	"ai_analyze":         QueueLLM,
	"ai_batch":           QueueLLM,
	"user_notice":        QueueLLM,
	"learner_run":        QueueLLM,
	"research_reanalyze": QueueLLM,
	"symbol_ai_digest":   QueueLLM,
}

func QueueKey(q QueueName) string {
	return queueKeys[q]
}

func GroupFor(jobType string) QueueName {
	if q, ok := JobGroups[jobType]; ok {
		return q
	}
	return QueueMarket
}

func KnownType(jobType string) bool {
	_, ok := JobGroups[jobType]
	return ok
}

func AllTypes() []string {
	out := make([]string, 0, len(JobGroups))
	for k := range JobGroups {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func CopyGroups() map[string]QueueName {
	out := make(map[string]QueueName, len(JobGroups))
	for k, v := range JobGroups {
		out[k] = v
	}
	return out
}
