// Package jobspec is the single source of truth for Redis job queue names and
// job-type-to-queue routing shared by sfp-scheduler, API gateways, and workers.
package jobspec

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Job represents the canonical Redis job envelope shared across API gateways,
// scheduler, and workers.
type Job struct {
	Type       string         `json:"type"`
	Payload    map[string]any `json:"payload"`
	JobID      string         `json:"jobId"`
	Queue      string         `json:"queue"`
	EnqueuedAt string         `json:"enqueuedAt"`
	Retries    int            `json:"retries,omitempty"`
	NotBefore  int64          `json:"notBefore,omitempty"`
}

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
	"bark_push":           QueueLLM,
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

// SlowMarketJobTypes is the single source of truth for long-running market-queue
// jobs that run in the slow lane / extended timeout so backfills and heavy computes
// cannot starve short market jobs (such as 5-minute heat snapshots).
var SlowMarketJobTypes = map[string]bool{
	"market_sync":            true,
	"eod_kline_sync":         true,
	"klines_slow":            true,
	"listings_sync":          true,
	"symbol_detail_snapshot": true,
	"split_adjust":           true,
	"sector_backfill":        true,
	"microstructure_compute": true,
	"earnings_calendar_sync": true,
}

// SlowLLMJobTypes identifies slow LLM jobs eligible for fast-lane bypass promotion
// and slow-lane execution.
var SlowLLMJobTypes = map[string]bool{
	"stock_pick_run":     true,
	"learner_run":        true,
	"research_reanalyze": true,
	"ai_batch":           true,
}

// IsSlowMarketJob reports whether jobType belongs to the market slow lane.
func IsSlowMarketJob(jobType string) bool {
	return SlowMarketJobTypes[jobType]
}

// IsSlowLLMJob reports whether jobType belongs to the LLM slow lane.
func IsSlowLLMJob(jobType string) bool {
	return SlowLLMJobTypes[jobType]
}

// IsSlowJob reports whether jobType is classified as a slow job on any queue.
func IsSlowJob(jobType string) bool {
	return SlowMarketJobTypes[jobType] || SlowLLMJobTypes[jobType]
}

// BuildTicketPayload builds a Redis job ticket map while preserving non-empty
// task ownership ("userId") from existingUserID, job.Payload["userId"], or
// job.Payload["ownerUserId"] so worker status updates never erase ownership
// and introduce IDOR exposure (D4-03).
//
// Positive integer user IDs are emitted as int64 (matching numeric JSON owner
// checks in API gateways); non-numeric non-empty identifiers are preserved as string.
func BuildTicketPayload(job *Job, status, errText string, result any, existingUserID string) map[string]any {
	if job == nil {
		return nil
	}
	queueName := strings.TrimSpace(job.Queue)
	if queueName == "" && job.Type != "" {
		queueName = string(GroupFor(job.Type))
	}
	ticket := map[string]any{
		"accepted": true,
		"jobId":    job.JobID,
		"type":     job.Type,
		"queue":    queueName,
		"status":   status,
		"retries":  job.Retries,
	}
	if job.EnqueuedAt != "" {
		ticket["enqueuedAt"] = job.EnqueuedAt
	}
	if job.NotBefore > 0 {
		ticket["notBefore"] = job.NotBefore
	}
	if result != nil {
		ticket["resultPreview"] = truncateTicketRunes(fmt.Sprint(result), 240)
	}
	if errText != "" {
		ticket["error"] = truncateTicketRunes(errText, 500)
	}
	if uid, ok := resolveTicketUserID(existingUserID, job.Payload); ok {
		ticket["userId"] = uid
	}
	return ticket
}

// ExtractTicketUserID extracts a non-empty userId (numeric or string) from a raw
// JSON ticket payload previously stored in Redis, returning "" when absent or invalid.
func ExtractTicketUserID(rawTicketJSON string) string {
	trimmed := strings.TrimSpace(rawTicketJSON)
	if trimmed == "" {
		return ""
	}
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return ""
	}
	if v, ok := normalizeOwnerValue(m["userId"]); ok {
		return fmt.Sprint(v)
	}
	return ""
}

func resolveTicketUserID(existingUserID string, payload map[string]any) (any, bool) {
	if v, ok := normalizeOwnerValue(existingUserID); ok {
		return v, true
	}
	if payload != nil {
		for _, key := range []string{"userId", "ownerUserId"} {
			if v, ok := normalizeOwnerValue(payload[key]); ok {
				return v, true
			}
		}
	}
	return nil, false
}

func normalizeOwnerValue(v any) (any, bool) {
	switch x := v.(type) {
	case nil:
		return nil, false
	case int:
		if x > 0 {
			return int64(x), true
		}
		return nil, false
	case int32:
		if x > 0 {
			return int64(x), true
		}
		return nil, false
	case int64:
		if x > 0 {
			return x, true
		}
		return nil, false
	case uint:
		if x > 0 {
			return int64(x), true
		}
		return nil, false
	case uint32:
		if x > 0 {
			return int64(x), true
		}
		return nil, false
	case uint64:
		if x > 0 && x <= 1<<63-1 {
			return int64(x), true
		}
		return nil, false
	case float64:
		if x > 0 && x == float64(int64(x)) {
			return int64(x), true
		}
		return nil, false
	case float32:
		if x > 0 && x == float32(int64(x)) {
			return int64(x), true
		}
		return nil, false
	case json.Number:
		if n, err := x.Int64(); err == nil {
			if n > 0 {
				return n, true
			}
			return nil, false
		}
		if f, err := x.Float64(); err == nil && f > 0 && f == float64(int64(f)) {
			return int64(f), true
		}
		return nil, false
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return nil, false
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			if n > 0 {
				return n, true
			}
			return nil, false
		}
		return s, true
	default:
		return nil, false
	}
}

func truncateTicketRunes(s string, max int) string {
	if max <= 0 || s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	count := 0
	for i := range s {
		if count == max {
			return s[:i]
		}
		count++
	}
	return s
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
