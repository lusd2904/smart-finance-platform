// Package jobspec is the single source of truth for Redis job queue names and
// job-type-to-queue routing shared by sfp-scheduler, API gateways, and workers.
package jobspec

import (
	"errors"
	"sort"
)

type permanentError struct {
	err error
}

func (e *permanentError) Error() string {
	return e.err.Error()
}

func (e *permanentError) Unwrap() error {
	return e.err
}

// Permanent marks err as non-retryable so queue consumers dead-letter/fail fast
// instead of burning retry budgets on permanent configuration or input errors.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &permanentError{err: err}
}

// IsPermanent reports whether err (or any wrapped error in its chain) was
// marked non-retryable via Permanent.
func IsPermanent(err error) bool {
	var p *permanentError
	return errors.As(err, &p)
}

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
	"sector_backfill":        QueueMarket,
	"microstructure_compute": QueueMarket,
	"smart_money_sync":       QueueMarket,
	"macro_calendar_sync":    QueueMarket,

	// quant-worker queue
	"factor_scan":              QueueQuant,
	"factor_qc":                QueueQuant,
	"indicator_refresh":        QueueQuant,
	"strategy_run":             QueueQuant,
	"position_monitor":         QueueQuant,
	"daily_list_scan":          QueueQuant,
	"daily_list_open":          QueueQuant,
	"auto_trade_scan":          QueueQuant,
	"reconcile_unknown_orders": QueueQuant,

	// notify-worker (llm) queue
	"sentiment_collect":   QueueLLM,
	"sentiment_analyze":   QueueLLM,
	"watchlist_analyze":   QueueLLM,
	"daily_review":        QueueLLM,
	"req_send":            QueueLLM,
	"req_summarize":       QueueLLM,
	"feishu_push":         QueueLLM,
	"stock_pick_run":      QueueLLM,
	"market_review":       QueueLLM,
	"ai_analyze":          QueueLLM,
	"ai_batch":            QueueLLM,
	"user_notice":         QueueLLM,
	"learner_run":         QueueLLM,
	"research_reanalyze":  QueueLLM,
	"symbol_ai_digest":    QueueLLM,
	"falsification_watch": QueueLLM,
}

func QueueKey(q QueueName) string {
	return queueKeys[q]
}

// ActiveIndexKey returns the Redis Hash key tracking queued/running jobIds for q (P5).
func ActiveIndexKey(q QueueName) string {
	if q == "" {
		return ""
	}
	return "sfp:job:active_idx:" + string(q)
}

// SlowIndexKey returns the Redis Hash key indexing slow-lane jobs for q (P5).
func SlowIndexKey(q QueueName) string {
	if q == "" {
		return ""
	}
	return "sfp:job:slow_idx:" + string(q)
}

// SlowLLMJobTypes identifies slow jobs eligible for fast-lane bypass promotion.
var SlowLLMJobTypes = map[string]bool{
	"stock_pick_run":     true,
	"learner_run":        true,
	"research_reanalyze": true,
	"ai_batch":           true,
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
