package jobs

// 2026-10-30 舆情补分析 lane：
//   实时轮（sentiment_collect, 每 10 分钟）只分析最近 30 分钟采集、24 小时内发布的资讯；
//   更早的未分析资讯（晚到 / 历史失败轮次 / 10-12~10-20 停摆期）由本 lane 在进程内按「新→旧」消化。
//   - 独立 goroutine，不占 Redis llm 队列，不挡热度/选股/详情研判/财报重分析。
//   - 并发 SFP_SENTIMENT_BACKFILL_CONCURRENCY（默认 2，0=关闭），
//     只处理 pub_time 在 SFP_SENTIMENT_BACKFILL_MAX_AGE_DAYS（默认 30）天内的资讯，更旧的暂不处理（待用户决定）。
//   - 每批最多 SFP_SENTIMENT_BACKFILL_BATCH 条（默认 50 = max_news_per_round），同一批跨度 ≤ SPAN_HOURS（默认 6h），
//     批内同标题只发一次给模型。结果写 sentiment_analysis，create_time = 该批最晚 pub_time（不会顶掉「最新研判」），
//     title = "补分析 MM-DD HH:mm~MM-DD HH:mm"。
//   - 失败不入库；同一条资讯失败 3 次后本进程内不再尝试。429/网关错误全体暂停 60 秒。
//   - sentiment_ai_config.auto_analyze != '1' 时暂停。

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/ctxutil"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/store"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/timeutil"
)

var sentimentFailCount atomic.Int64

func envInt(name string, def int) int {
	if v := strings.TrimSpace(os.Getenv(name)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return def
}

// analyzeSentimentNews tries the configured models in order; a parse failure or a transient
// gateway error on a model gets one retry on the same model before moving on.
func (s *Service) analyzeSentimentNews(ctx context.Context, candidates []aiModelRow, news []llm.NewsItem) (llm.AnalyzeResponse, string) {
	var aiResult llm.AnalyzeResponse
	usedModel := ""
	for _, model := range candidates {
		if model.BaseURL == "" || model.APIKey == "" || model.ModelCode == "" {
			continue
		}
		temp := model.Temperature
		if temp <= 0 {
			temp = 0.2
		}
		usedModel = model.ModelCode
		for attempt := 0; attempt < 2; attempt++ {
			aiResult = s.llm.Analyze(ctx, model.BaseURL, model.APIKey, model.ModelCode, news, temp)
			if aiResult.OK || aiResult.Code == 429 || ctx.Err() != nil {
				break
			}
			retryable := aiResult.Code == 0 || aiResult.Code == 502 || aiResult.Code == 503 || aiResult.Code == 524
			if !retryable {
				break
			}
			slog.Warn("sentiment analyze retry", "model", usedModel, "code", aiResult.Code, "error", truncateStr(aiResult.Error, 200))
			_ = ctxutil.Sleep(ctx, 3*time.Second)
		}
		if aiResult.OK {
			break
		}
		if aiResult.Code == 429 {
			slog.Warn("sentiment analyze rate limited", "model", usedModel, "retryAfter", aiResult.RetryAfter)
			break
		}
		if !shouldFailoverLLM(aiResult.Code) {
			slog.Warn("sentiment analyze stopped", "model", usedModel, "code", aiResult.Code, "error", truncateStr(aiResult.Error, 200))
			break
		}
		slog.Warn("sentiment analyze failover", "model", usedModel, "code", aiResult.Code, "error", truncateStr(aiResult.Error, 200))
	}
	return aiResult, usedModel
}

type backfillNews struct {
	ID            int64
	Source        string
	Title         string
	Content       string
	URL           string
	PubAt         time.Time
	CreateAt      time.Time
	EffectiveTime time.Time
	TimeSource    string
}

type backfillBatch struct {
	IDs         []int64
	News        []llm.NewsItem
	ClusterRows []unanalyzedNews
	MinAt       time.Time
	MaxAt       time.Time
}

type sentimentBackfill struct {
	s          *Service
	logger     *slog.Logger
	conc       int
	maxAgeDays int
	batchSize  int
	span       time.Duration

	mu           sync.Mutex
	inflight     map[int64]bool
	fails        map[int64]int
	listModelsFn func(context.Context) ([]aiModelRow, error)
	analyzeFn    func(context.Context, []aiModelRow, []llm.NewsItem) (llm.AnalyzeResponse, string)
	persistFn    func(context.Context, []int64, string, llm.AnalyzeResponse, time.Time, string) (int64, error)
	clusterFn    func(context.Context, []unanalyzedNews, []aiModelRow) (clusterRunStats, error)

	pauseUntil atomic.Int64
	doneBatch  atomic.Int64
	doneNews   atomic.Int64
	failBatch  atomic.Int64
	totalMs    atomic.Int64
}

// StartSentimentBackfillLane runs until ctx is done.
func (s *Service) StartSentimentBackfillLane(ctx context.Context, logger *slog.Logger) {
	b := &sentimentBackfill{
		s: s, logger: logger,
		conc:       envInt("SFP_SENTIMENT_BACKFILL_CONCURRENCY", 2),
		maxAgeDays: envInt("SFP_SENTIMENT_BACKFILL_MAX_AGE_DAYS", 3),
		batchSize:  envInt("SFP_SENTIMENT_BACKFILL_BATCH", 50),
		span:       time.Duration(envInt("SFP_SENTIMENT_BACKFILL_SPAN_HOURS", 6)) * time.Hour,
		inflight:   map[int64]bool{},
		fails:      map[int64]int{},
	}
	if b.conc == 0 {
		logger.Info("sentiment backfill lane disabled (SFP_SENTIMENT_BACKFILL_CONCURRENCY=0)")
		return
	}
	if b.batchSize <= 0 || b.batchSize > 80 {
		b.batchSize = 50
	}
	if b.span <= 0 {
		b.span = 6 * time.Hour
	}
	logger.Info("sentiment backfill lane started", "concurrency", b.conc, "maxAgeDays", b.maxAgeDays, "batch", b.batchSize, "span", b.span.String())
	ch := make(chan backfillBatch)
	var wg sync.WaitGroup
	defer wg.Wait()
	for i := 0; i < b.conc; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-ctx.Done():
					return
				case bt := <-ch:
					b.run(ctx, bt)
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		b.statsLoop(ctx)
	}()
	// small delay so a fresh deploy does not stampede together with queued jobs
	_ = ctxutil.Sleep(ctx, 20*time.Second)
	for ctx.Err() == nil {
		if until := b.pauseUntil.Load(); until > time.Now().UnixNano() {
			_ = ctxutil.Sleep(ctx, time.Duration(until-time.Now().UnixNano()))
			continue
		}
		if auto, err := s.sentimentAutoAnalyze(ctx); err != nil || auto != "1" {
			_ = ctxutil.Sleep(ctx, 2*time.Minute)
			continue
		}
		b.dropStale(ctx)
		batches, err := b.plan(ctx)
		if err != nil {
			logger.Warn("sentiment backfill plan failed", "err", err)
			_ = ctxutil.Sleep(ctx, time.Minute)
			continue
		}
		if len(batches) == 0 {
			if b.drainABSAQueue(ctx) {
				_ = ctxutil.Sleep(ctx, 15*time.Second)
			} else {
				_ = ctxutil.Sleep(ctx, 3*time.Minute)
			}
			continue
		}
		for _, bt := range batches {
			if until := b.pauseUntil.Load(); until > time.Now().UnixNano() {
				b.release(bt.IDs)
				continue
			}
			select {
			case <-ctx.Done():
				return
			case ch <- bt:
			}
		}
	}
}

func (b *sentimentBackfill) drainABSAQueue(ctx context.Context) bool {
	listModels := b.s.listSentimentModels
	if b.listModelsFn != nil {
		listModels = b.listModelsFn
	}
	candidates, err := listModels(ctx)
	if err != nil || len(candidates) == 0 {
		return false
	}
	clusterCtx, clusterCancel := context.WithTimeout(ctx, 2*time.Minute)
	cluster := b.s.ClusterAndAnalyzeEvents
	if b.clusterFn != nil {
		cluster = b.clusterFn
	}
	clusterStats, clusterErr := cluster(clusterCtx, nil, candidates)
	clusterCancel()
	if clusterErr != nil {
		b.pauseUntil.Store(time.Now().Add(60 * time.Second).UnixNano())
		b.logger.Warn("sentiment backfill ABSA drain failed", "err", clusterErr)
		return false
	}
	if clusterStats.HighRiskCount > 0 && b.s != nil && b.s.db != nil {
		alertCtx, alertCancel := context.WithTimeout(ctx, 5*time.Second)
		if pushed, alertErr := store.PushHighRiskEventAlerts(alertCtx, b.s.db, b.s.rdb); alertErr != nil {
			b.logger.Warn("sentiment backfill ABSA drain high-risk alert push failed", "err", alertErr)
		} else if pushed > 0 {
			b.logger.Info("sentiment backfill ABSA drain high-risk alerts pushed", "count", pushed)
		}
		alertCancel()
	}
	if clusterStats.RetryCount > 0 && clusterStats.ImpactsWritten == 0 {
		b.pauseUntil.Store(time.Now().Add(60 * time.Second).UnixNano())
		b.logger.Warn("sentiment backfill ABSA drain backing off after retries", "retryCount", clusterStats.RetryCount, "queueLen", clusterStats.QueueLength)
		return false
	}
	if clusterStats.QueueLength > maxABSAClustersPerRound {
		b.logger.Info("sentiment backfill ABSA drain progress", "queueLen", clusterStats.QueueLength, "impactsWritten", clusterStats.ImpactsWritten, "highRiskCount", clusterStats.HighRiskCount, "fallbackCount", clusterStats.FallbackCount)
		return true
	}
	return false
}

func (b *sentimentBackfill) release(ids []int64) {
	b.mu.Lock()
	for _, id := range ids {
		delete(b.inflight, id)
	}
	b.mu.Unlock()
}

// plan reads the newest pending rows outside the live window and cuts them into batches.
func (b *sentimentBackfill) plan(ctx context.Context) ([]backfillBatch, error) {
	rows, err := b.s.db.QueryContext(ctx, `
SELECT news_id, source, title, COALESCE(content,''), COALESCE(url,''), pub_time, create_time
FROM sentiment_news
WHERE skip_analysis = 0 AND analyzed = '0'
  AND (
    (create_time >= DATE_SUB(NOW(), INTERVAL ? DAY) AND (
      create_time < DATE_SUB(NOW(), INTERVAL 30 MINUTE)
      OR (pub_time IS NOT NULL AND pub_time < DATE_SUB(NOW(), INTERVAL ? HOUR))
    ))
    OR (pub_time IS NULL AND create_time IS NULL)
  )
ORDER BY COALESCE(pub_time, create_time) DESC LIMIT ?`, b.maxAgeDays, liveMaxPubAgeHours, b.batchSize*b.conc*3)
	if err != nil {
		return nil, err
	}
	var list []backfillNews
	for rows.Next() {
		var n backfillNews
		var pub, created sql.NullTime
		columns, colsErr := rows.Columns()
		if colsErr != nil {
			_ = rows.Close()
			return nil, colsErr
		}
		var scanErr error
		if len(columns) == 7 {
			scanErr = rows.Scan(&n.ID, &n.Source, &n.Title, &n.Content, &n.URL, &pub, &created)
		} else {
			// Keep compatibility with existing six-column database test doubles.
			scanErr = rows.Scan(&n.ID, &n.Source, &n.Title, &n.Content, &pub, &created)
		}
		if scanErr != nil {
			if n.ID != 0 {
				if qerr := b.s.quarantineMissingTimeNews(ctx, n.ID); qerr != nil {
					b.logger.Warn("quarantine malformed sentiment time failed", "newsID", n.ID, "err", qerr)
				}
			}
			continue
		}
		effective, source, ok := resolveNewsEffectiveTime(pub, created)
		if !ok {
			if qerr := b.s.quarantineMissingTimeNews(ctx, n.ID); qerr != nil {
				b.logger.Warn("quarantine sentiment news without effective time failed", "newsID", n.ID, "err", qerr)
			}
			continue
		}
		n.EffectiveTime, n.TimeSource = effective, source
		n.PubAt = effective
		if pub.Valid {
			n.PubAt = pub.Time.UTC()
		}
		if created.Valid {
			n.CreateAt = created.Time.UTC()
		}
		b.logger.Debug("sentiment backfill time resolved", "newsID", n.ID, "timeSource", n.TimeSource, "effectiveTime", n.EffectiveTime)
		list = append(list, n)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []backfillBatch
	var cur *backfillBatch
	dedup := newTitleDeduper()
	flush := func() {
		if cur != nil && len(cur.News) > 0 {
			out = append(out, *cur)
		}
		cur = nil
		dedup = newTitleDeduper()
	}
	for _, n := range list {
		if b.inflight[n.ID] || b.fails[n.ID] >= 3 {
			continue
		}
		if cur != nil && (len(cur.News) >= b.batchSize || cur.MaxAt.Sub(n.EffectiveTime) > b.span) {
			flush()
		}
		if cur == nil {
			cur = &backfillBatch{MaxAt: n.EffectiveTime, MinAt: n.EffectiveTime}
		}
		b.inflight[n.ID] = true
		cur.IDs = append(cur.IDs, n.ID)
		cur.MinAt = n.EffectiveTime
		cur.ClusterRows = append(cur.ClusterRows, unanalyzedNews{
			NewsID: n.ID, Source: n.Source, Title: n.Title, Content: llm.TruncateRunes(n.Content, 800),
			URL: n.URL, PubAt: n.PubAt, EffectiveTime: n.EffectiveTime, TimeSource: n.TimeSource,
			CreateAt: n.CreateAt, PubTime: formatBeijing(n.EffectiveTime),
		})
		if key := newsDedupKey(n.Title); key != "" {
			if dedup.SeenOrAdd(n.Title) {
				continue // 批内重复/近重复标题：只记 ID，不重复发给模型
			}
		}
		cur.News = append(cur.News, llm.NewsItem{Source: n.Source, Title: n.Title, Content: llm.TruncateRunes(n.Content, 800), PubTime: formatBeijing(n.EffectiveTime)})
	}
	flush()
	// the last batch is usually partial because of the LIMIT; keep it only when it is the only one
	if len(out) > 1 && len(out[len(out)-1].News) < b.batchSize/2 {
		last := out[len(out)-1]
		for _, id := range last.IDs {
			delete(b.inflight, id)
		}
		out = out[:len(out)-1]
	}
	return out, nil
}

func (b *sentimentBackfill) run(ctx context.Context, bt backfillBatch) {
	defer b.release(bt.IDs)
	listModels := b.s.listSentimentModels
	if b.listModelsFn != nil {
		listModels = b.listModelsFn
	}
	candidates, err := listModels(ctx)
	if err != nil || len(candidates) == 0 {
		b.pauseUntil.Store(time.Now().Add(5 * time.Minute).UnixNano())
		return
	}
	start := time.Now()
	tctx, cancel := context.WithTimeout(ctx, 8*time.Minute)
	analyze := b.s.analyzeSentimentNews
	if b.analyzeFn != nil {
		analyze = b.analyzeFn
	}
	res, model := analyze(tctx, candidates, bt.News)
	cancel()
	dur := time.Since(start)
	if !res.OK {
		b.failBatch.Add(1)
		sentimentFailCount.Add(1)
		b.mu.Lock()
		for _, id := range bt.IDs {
			b.fails[id]++
		}
		b.mu.Unlock()
		if res.Code == 429 || llm.ShouldFailover(res.Code) || strings.Contains(res.Error, "deadline") || strings.Contains(res.Error, "connection") {
			b.pauseUntil.Store(time.Now().Add(60 * time.Second).UnixNano())
		}
		b.logger.Warn("sentiment backfill batch failed (not persisted)", "news", len(bt.IDs), "model", model, "code", res.Code, "ms", dur.Milliseconds(), "error", truncateStr(res.Error, 200))
		return
	}
	bj := func(t time.Time) string { return t.In(timeutil.Shanghai).Format("01-02 15:04") }
	title := fmt.Sprintf("补分析 %s~%s", bj(bt.MinAt), bj(bt.MaxAt))
	persist := b.s.persistAnalysis
	if b.persistFn != nil {
		persist = b.persistFn
	}
	id, err := persist(ctx, bt.IDs, model, res, bt.MaxAt, title)
	if err != nil {
		b.logger.Warn("sentiment backfill persist failed", "err", err)
		return
	}
	b.doneBatch.Add(1)
	b.doneNews.Add(int64(len(bt.IDs)))
	b.totalMs.Add(dur.Milliseconds())
	clusterStats := clusterRunStats{}
	clusterCtx, clusterCancel := context.WithTimeout(ctx, 2*time.Minute)
	cluster := b.s.ClusterAndAnalyzeEvents
	if b.clusterFn != nil {
		cluster = b.clusterFn
	}
	clusterStats, clusterErr := cluster(clusterCtx, bt.ClusterRows, candidates)
	clusterCancel()
	if clusterErr != nil {
		b.logger.Warn("sentiment backfill cluster failed after persistence", "analysisId", id, "err", clusterErr)
	} else if clusterStats.HighRiskCount > 0 {
		alertCtx, alertCancel := context.WithTimeout(ctx, 5*time.Second)
		if pushed, alertErr := store.PushHighRiskEventAlerts(alertCtx, b.s.db, b.s.rdb); alertErr != nil {
			b.logger.Warn("sentiment backfill high-risk alert push failed", "err", alertErr)
		} else if pushed > 0 {
			b.logger.Info("sentiment backfill high-risk alerts pushed", "count", pushed)
		}
		alertCancel()
	}
	b.logger.Info("sentiment backfill batch done", "analysisId", id, "news", len(bt.IDs), "sent", len(bt.News), "model", model, "ms", dur.Milliseconds(), "range", title,
		"clustersNew", clusterStats.NewClusters, "clustersHit", clusterStats.MatchedClusters, "absaImpacts", clusterStats.ImpactsWritten, "highRiskCount", clusterStats.HighRiskCount)
}

func (b *sentimentBackfill) statsLoop(ctx context.Context) {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		var remaining, older int64
		_ = b.s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sentiment_news WHERE skip_analysis = 0 AND analyzed='0' AND create_time >= DATE_SUB(NOW(), INTERVAL ? DAY)`, b.maxAgeDays).Scan(&remaining)
		_ = b.s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sentiment_news WHERE skip_analysis = 0 AND analyzed='0' AND create_time < DATE_SUB(NOW(), INTERVAL ? DAY)`, b.maxAgeDays).Scan(&older)
		done := b.doneBatch.Load()
		avg := int64(0)
		if done > 0 {
			avg = b.totalMs.Load() / done
		}
		b.logger.Info("sentiment backfill stats", "batchesDone", done, "newsDone", b.doneNews.Load(), "batchesFailed", b.failBatch.Load(),
			"avgMs", avg, "remainingInWindow", remaining, "olderThanWindowHeld", older)
	}
}

// dropStale (2026-11-01)：按「失败 → 重试 → 丢弃」规则清理补不上的资讯。
//   - 未分析且入库超过 maxAgeDays（默认 3 天 = 72h）的；
//   - 本进程内已失败 3 次的；
//
// 先整行复制到 sentiment_news_dropped（附原因），再从 sentiment_news 删除。
func (b *sentimentBackfill) dropStale(ctx context.Context) {
	if b.maxAgeDays <= 0 {
		return
	}
	res, err := b.s.db.ExecContext(ctx, `
INSERT IGNORE INTO sentiment_news_dropped (news_id, source, title, content, url, pub_time, uniq_hash, create_time, drop_reason, drop_time)
SELECT news_id, source, title, content, url, pub_time, uniq_hash, create_time, 'expired', NOW()
FROM sentiment_news WHERE skip_analysis = 0 AND analyzed='0' AND create_time < DATE_SUB(NOW(), INTERVAL ? DAY)`, b.maxAgeDays)
	if err != nil {
		b.logger.Warn("sentiment dropStale archive failed", "err", err)
		return
	}
	archived, _ := res.RowsAffected()
	del, err := b.s.db.ExecContext(ctx, `
DELETE n FROM sentiment_news n JOIN sentiment_news_dropped d ON d.news_id = n.news_id
WHERE n.skip_analysis = 0 AND n.analyzed='0' AND n.create_time < DATE_SUB(NOW(), INTERVAL ? DAY)`, b.maxAgeDays)
	var deleted int64
	if err == nil {
		deleted, _ = del.RowsAffected()
	}
	b.mu.Lock()
	var failed []int64
	for id, c := range b.fails {
		if c >= 3 && !b.inflight[id] {
			failed = append(failed, id)
		}
	}
	b.mu.Unlock()
	for _, id := range failed {
		if _, err := b.s.db.ExecContext(ctx, `
INSERT IGNORE INTO sentiment_news_dropped (news_id, source, title, content, url, pub_time, uniq_hash, create_time, drop_reason, drop_time)
SELECT news_id, source, title, content, url, pub_time, uniq_hash, create_time, 'failed_3x', NOW()
FROM sentiment_news WHERE news_id=? AND analyzed='0'`, id); err != nil {
			continue
		}
		if r, err := b.s.db.ExecContext(ctx, `DELETE n FROM sentiment_news n JOIN sentiment_news_dropped d ON d.news_id=n.news_id WHERE n.news_id=? AND n.analyzed='0'`, id); err == nil {
			k, _ := r.RowsAffected()
			deleted += k
		}
		b.mu.Lock()
		delete(b.fails, id)
		b.mu.Unlock()
	}
	if archived > 0 || deleted > 0 {
		b.logger.Info("sentiment dropStale", "archived", archived, "deleted", deleted, "failedDropped", len(failed))
	}
}
