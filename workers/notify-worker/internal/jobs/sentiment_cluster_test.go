package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	mwcfg "github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/config"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
)

type clusterTestConnector struct {
	execQueries []string
	nextCID     int64
}

func (c *clusterTestConnector) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *clusterTestConnector) Driver() driver.Driver                        { return nil }
func (c *clusterTestConnector) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (c *clusterTestConnector) Close() error                                 { return nil }
func (c *clusterTestConnector) Begin() (driver.Tx, error)                    { return nil, errors.New("unused") }
func (c *clusterTestConnector) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "FROM sentiment_event_cluster") {
		return &clusterEmptyRows{cols: []string{
			"cluster_id", "fingerprint", "rep_news_id", "rep_source", "rep_title", "rep_url",
			"embedding_json", "sources_json", "first_seen_at", "last_seen_at", "news_count", "source_count",
		}}, nil
	}
	if strings.Contains(q, "FROM ai_models") {
		return &clusterEmptyRows{cols: []string{"model_id", "base_url", "api_key", "model_code", "temperature", "scope"}}, nil
	}
	return &clusterEmptyRows{}, nil
}
func (c *clusterTestConnector) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	c.execQueries = append(c.execQueries, q)
	if strings.Contains(q, "INSERT INTO sentiment_event_cluster") {
		c.nextCID++
		return clusterInsertResult{id: c.nextCID, rows: 1}, nil
	}
	return clusterInsertResult{id: c.nextCID, rows: 1}, nil
}

type clusterInsertResult struct {
	id   int64
	rows int64
}

func (r clusterInsertResult) LastInsertId() (int64, error) { return r.id, nil }
func (r clusterInsertResult) RowsAffected() (int64, error) { return r.rows, nil }

type clusterEmptyRows struct {
	cols []string
}

func (r *clusterEmptyRows) Columns() []string              { return r.cols }
func (r *clusterEmptyRows) Close() error                   { return nil }
func (r *clusterEmptyRows) Next([]driver.Value) error      { return io.EOF }

func TestClusterAndAnalyzeEventsSemanticDedupAndABSA(t *testing.T) {
	absaCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		absaCalls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{
				{
					"finish_reason": "stop",
					"message": map[string]string{
						"content": `{"event_type":"regulatory_probe","novelty":1.0,"surprise":-1.8,"sentiment":-0.85,"summary":"遭立案调查","entity_impacts":[{"symbol":"NVDA","market":"US","role":"direct","sentiment":-0.85,"summary":"监管风险"}]}`,
					},
				},
			},
		})
	}))
	defer srv.Close()

	conn := &clusterTestConnector{}
	db := sql.OpenDB(conn)
	defer db.Close()

	svc := NewServiceWithDB(db, mwcfg.Config{})
	svc.llm = llm.NewClientWithHTTP(srv.Client())
	now := time.Now().UTC()
	rows := []unanalyzedNews{
		{
			NewsID:  101,
			Source:  "eastmoney",
			Title:   "英伟达因反垄断问题遭到市场监管部门正式立案调查 ($NVDA)",
			Content: "市场监管部门今日发布通报称对英伟达发起反垄断立案调查。",
			PubAt:   now.Add(-10 * time.Minute),
		},
		{
			NewsID:  102,
			Source:  "sina",
			Title:   "市场监管部门今日对英伟达反垄断问题启动正式立案调查 ($NVDA)",
			Content: "据通报，英伟达因反垄断问题遭到正式立案调查。",
			PubAt:   now,
		},
	}

	candidates := []aiModelRow{{ModelID: 1, BaseURL: srv.URL, APIKey: "sk-test", ModelCode: "grok-4.7"}}
	stats, err := svc.ClusterAndAnalyzeEvents(context.Background(), rows, candidates)
	if err != nil {
		t.Fatalf("ClusterAndAnalyzeEvents failed: %v", err)
	}
	if stats.NewClusters != 1 || stats.MatchedClusters != 1 || absaCalls != 1 {
		t.Fatalf("expected 1 new cluster, 1 matched, 1 ABSA call; got stats=%+v absaCalls=%d", stats, absaCalls)
	}
	if stats.ImpactsWritten != 1 || stats.HighRiskCount != 1 {
		t.Fatalf("expected 1 high-risk entity impact, got %+v", stats)
	}

	// Verify offline fallback path with no LLM candidates still classifies & extracts symbols
	fbStats, err := svc.ClusterAndAnalyzeEvents(context.Background(), []unanalyzedNews{
		{NewsID: 103, Source: "hkex", Title: "[HKEX 0700.HK 腾讯控股] 盈利预警公告：预计利润不及预期", PubAt: now},
	}, nil)
	if err != nil || fbStats.NewClusters != 1 || fbStats.HighRiskCount != 1 {
		t.Fatalf("expected fallback ABSA high-risk detection, got %+v err=%v", fbStats, err)
	}
}
