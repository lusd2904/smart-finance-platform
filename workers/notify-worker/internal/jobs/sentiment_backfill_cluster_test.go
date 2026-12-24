package jobs

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
)

func TestSentimentBackfillRunClustersAfterPersistence(t *testing.T) {
	var got []unanalyzedNews
	b := &sentimentBackfill{
		s:        &Service{},
		logger:   slog.Default(),
		inflight: map[int64]bool{42: true},
		fails:    map[int64]int{},
		listModelsFn: func(context.Context) ([]aiModelRow, error) {
			return []aiModelRow{{ModelCode: "test-model"}}, nil
		},
		analyzeFn: func(context.Context, []aiModelRow, []llm.NewsItem) (llm.AnalyzeResponse, string) {
			return llm.AnalyzeResponse{OK: true, Result: &llm.AnalysisResult{}}, "test-model"
		},
		persistFn: func(context.Context, []int64, string, llm.AnalyzeResponse, time.Time, string) (int64, error) {
			return 99, nil
		},
		clusterFn: func(_ context.Context, rows []unanalyzedNews, _ []aiModelRow) (clusterRunStats, error) {
			got = append(got, rows...)
			return clusterRunStats{NewClusters: 1, ImpactsWritten: 1}, nil
		},
	}
	row := unanalyzedNews{NewsID: 42, Source: "official", Title: "公告", Content: "内容", URL: "https://example.test/42", PubAt: time.Now().UTC()}
	b.run(context.Background(), backfillBatch{
		IDs: []int64{42}, News: []llm.NewsItem{{Title: row.Title}}, ClusterRows: []unanalyzedNews{row},
		MinAt: row.PubAt, MaxAt: row.PubAt,
	})
	if b.doneBatch.Load() != 1 {
		t.Fatalf("doneBatch=%d, want 1", b.doneBatch.Load())
	}
	if len(got) != 1 || got[0].NewsID != row.NewsID || got[0].URL != row.URL {
		t.Fatalf("cluster rows=%+v, want the persisted batch row", got)
	}
}

func TestSentimentBackfillClusterFailureDoesNotUndoPersistence(t *testing.T) {
	b := &sentimentBackfill{
		s:        &Service{},
		logger:   slog.Default(),
		inflight: map[int64]bool{7: true},
		fails:    map[int64]int{},
		listModelsFn: func(context.Context) ([]aiModelRow, error) {
			return []aiModelRow{{ModelCode: "test-model"}}, nil
		},
		analyzeFn: func(context.Context, []aiModelRow, []llm.NewsItem) (llm.AnalyzeResponse, string) {
			return llm.AnalyzeResponse{OK: true, Result: &llm.AnalysisResult{}}, "test-model"
		},
		persistFn: func(context.Context, []int64, string, llm.AnalyzeResponse, time.Time, string) (int64, error) {
			return 100, nil
		},
		clusterFn: func(context.Context, []unanalyzedNews, []aiModelRow) (clusterRunStats, error) {
			return clusterRunStats{}, context.DeadlineExceeded
		},
	}
	b.run(context.Background(), backfillBatch{
		IDs: []int64{7}, News: []llm.NewsItem{{Title: "公告"}},
		MinAt: time.Now().UTC(), MaxAt: time.Now().UTC(),
	})
	if b.doneBatch.Load() != 1 {
		t.Fatalf("doneBatch=%d, want 1 after cluster failure", b.doneBatch.Load())
	}
	if b.failBatch.Load() != 0 {
		t.Fatalf("failBatch=%d, want 0 after cluster failure", b.failBatch.Load())
	}
}

func TestSentimentBackfillDrainABSAQueue(t *testing.T) {
	newBackfill := func(fn func(context.Context, []unanalyzedNews, []aiModelRow) (clusterRunStats, error)) *sentimentBackfill {
		return &sentimentBackfill{
			s:        &Service{},
			logger:   slog.Default(),
			inflight: map[int64]bool{},
			fails:    map[int64]int{},
			listModelsFn: func(context.Context) ([]aiModelRow, error) {
				return []aiModelRow{{ModelCode: "test-model"}}, nil
			},
			clusterFn: fn,
		}
	}

	bMore := newBackfill(func(_ context.Context, rows []unanalyzedNews, _ []aiModelRow) (clusterRunStats, error) {
		if len(rows) != 0 {
			t.Fatalf("drain should pass nil/empty news rows, got %d", len(rows))
		}
		return clusterRunStats{QueueLength: maxABSAClustersPerRound + 5, ImpactsWritten: 3}, nil
	})
	if !bMore.drainABSAQueue(context.Background()) {
		t.Fatal("expected drainABSAQueue=true when backlog exceeds batch size")
	}

	bDone := newBackfill(func(context.Context, []unanalyzedNews, []aiModelRow) (clusterRunStats, error) {
		return clusterRunStats{QueueLength: maxABSAClustersPerRound, ImpactsWritten: 1}, nil
	})
	if bDone.drainABSAQueue(context.Background()) {
		t.Fatal("expected drainABSAQueue=false when backlog is drained")
	}

	bErr := newBackfill(func(context.Context, []unanalyzedNews, []aiModelRow) (clusterRunStats, error) {
		return clusterRunStats{}, context.DeadlineExceeded
	})
	if bErr.drainABSAQueue(context.Background()) || bErr.pauseUntil.Load() <= time.Now().UnixNano() {
		t.Fatal("expected drainABSAQueue=false with pauseUntil backoff on error")
	}

	bRetry := newBackfill(func(context.Context, []unanalyzedNews, []aiModelRow) (clusterRunStats, error) {
		return clusterRunStats{QueueLength: 100, RetryCount: 2, ImpactsWritten: 0}, nil
	})
	if bRetry.drainABSAQueue(context.Background()) || bRetry.pauseUntil.Load() <= time.Now().UnixNano() {
		t.Fatal("expected drainABSAQueue=false with pauseUntil backoff on retry-only round")
	}
}
