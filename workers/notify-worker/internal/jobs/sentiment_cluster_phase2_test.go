package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	mwcfg "github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/config"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
)

type phase2ClusterConnector struct{ db *phase2ClusterDB }

func (c *phase2ClusterConnector) Connect(context.Context) (driver.Conn, error) {
	return &phase2ClusterConn{statefulClusterDB: c.db.statefulClusterDB, phase2ClusterDB: c.db}, nil
}
func (c *phase2ClusterConnector) Driver() driver.Driver { return nil }

type phase2StoredFields struct{ anchors, summary string }
type phase2ClusterDB struct {
	*statefulClusterDB
	mu             sync.Mutex
	fields         map[int64]phase2StoredFields
	missingColumns bool
}

func (d *phase2ClusterDB) Connect(ctx context.Context) (driver.Conn, error) {
	return (&phase2ClusterConnector{db: d}).Connect(ctx)
}
func (d *phase2ClusterDB) Driver() driver.Driver { return nil }
func (d *phase2ClusterDB) phase2Field(id int64) phase2StoredFields {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fields[id]
}
func (d *phase2ClusterDB) setPhase2Field(id int64, value phase2StoredFields) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.fields == nil {
		d.fields = map[int64]phase2StoredFields{}
	}
	d.fields[id] = value
}

type phase2ClusterConn struct {
	*statefulClusterDB
	phase2ClusterDB *phase2ClusterDB
}

func (c *phase2ClusterConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "SELECT IFNULL(entity_anchors_json,''), IFNULL(multi_source_summary,'')") {
		if c.phase2ClusterDB.missingColumns {
			return nil, errors.New("Error 1054: Unknown column 'entity_anchors_json'")
		}
		fields := c.phase2ClusterDB.phase2Field(toInt64Arg(args[0].Value))
		return &clusterValueRows{cols: []string{"anchors", "summary"}, values: [][]driver.Value{{fields.anchors, fields.summary}}}, nil
	}
	return c.statefulClusterDB.QueryContext(ctx, query, args)
}
func (c *phase2ClusterConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if strings.Contains(query, "UPDATE sentiment_event_cluster SET entity_anchors_json=") {
		if c.phase2ClusterDB.missingColumns {
			return nil, errors.New("Error 1054: Unknown column 'entity_anchors_json'")
		}
		c.phase2ClusterDB.setPhase2Field(toInt64Arg(args[2].Value), phase2StoredFields{anchors: toStrArg(args[0].Value), summary: toStrArg(args[1].Value)})
		return clusterInsertResult{rows: 1}, nil
	}
	return c.statefulClusterDB.ExecContext(ctx, query, args)
}

func TestClusterAndAnalyzeEventsCrossLingualSummaryFeedsABSA(t *testing.T) {
	var prompt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body.Messages) > 1 {
			prompt = body.Messages[1].Content
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"choices": []map[string]interface{}{{"finish_reason": "stop", "message": map[string]string{"content": `{"event_type":"earnings_beat","novelty":0.9,"surprise":1.0,"sentiment":0.7,"summary":"earnings beat","entity_impacts":[]}`}}}})
	}))
	defer srv.Close()

	fixture := &phase2ClusterDB{statefulClusterDB: newStatefulClusterDB(nil), fields: map[int64]phase2StoredFields{}}
	db := sql.OpenDB(&phase2ClusterConnector{db: fixture})
	defer db.Close()
	svc := NewServiceWithDB(db, mwcfg.Config{})
	svc.llm = llm.NewClientWithHTTP(srv.Client())
	now := time.Now().UTC()
	chinese := unanalyzedNews{NewsID: 701, Source: "eastmoney", Title: "英伟达 Q4 财报业绩超预期上调指引 ($NVDA)", Content: "英伟达季度收入和利润超过预期，公司上调全年指引。", PubAt: now.Add(-time.Hour)}
	first, err := svc.ClusterAndAnalyzeEvents(context.Background(), []unanalyzedNews{chinese}, nil)
	if err != nil || first.NewClusters != 1 {
		t.Fatalf("seed Chinese event failed: stats=%+v err=%v", first, err)
	}
	english := unanalyzedNews{NewsID: 702, Source: "sec_edgar", Title: "SEC 8-K: NVIDIA Q4 earnings beat; guidance raised ($NVDA)", Content: "NVIDIA reported quarterly earnings above estimates and raised full-year guidance.", PubAt: now}
	second, err := svc.ClusterAndAnalyzeEvents(context.Background(), []unanalyzedNews{english}, []aiModelRow{{ModelID: 1, BaseURL: srv.URL, APIKey: "test", ModelCode: "test"}})
	if err != nil {
		t.Fatalf("cross-lingual cluster failed: %v", err)
	}
	if second.NewClusters != 0 || second.MatchedClusters != 1 {
		t.Fatalf("expected one cross-lingual cluster match: %+v", second)
	}
	if len(fixture.clusters) != 1 || fixture.clusters[1].newsCount != 2 {
		t.Fatalf("expected both sources in one cluster: %+v", fixture.clusters)
	}
	stored := fixture.phase2Field(1)
	if !strings.Contains(stored.summary, "sec_edgar") || !strings.Contains(stored.summary, "eastmoney") || !strings.Contains(stored.anchors, "US:NVDA") {
		t.Fatalf("phase2 fields not merged: %+v", stored)
	}
	if !strings.Contains(prompt, "eastmoney") || !strings.Contains(prompt, "sec_edgar") || !strings.Contains(prompt, "多源事件摘要") {
		t.Fatalf("ABSA prompt missing multi-source context: %s", prompt)
	}
}

func TestClusterOptionalPhase2ColumnsMissingDegradesGracefully(t *testing.T) {
	fixture := &phase2ClusterDB{statefulClusterDB: newStatefulClusterDB(nil), missingColumns: true}
	db := sql.OpenDB(&phase2ClusterConnector{db: fixture})
	defer db.Close()
	svc := NewServiceWithDB(db, mwcfg.Config{})
	stats, err := svc.ClusterAndAnalyzeEvents(context.Background(), []unanalyzedNews{{NewsID: 801, Source: "eastmoney", Title: "英伟达 Q4 财报超预期", Content: "英伟达业绩超过预期", PubAt: time.Now().UTC()}}, nil)
	if err != nil || stats.NewClusters != 1 {
		t.Fatalf("missing optional columns should degrade cleanly: stats=%+v err=%v", stats, err)
	}
}

func TestCrossLingualMatchDoesNotMergeDifferentTopics(t *testing.T) {
	base := time.Now().UTC()
	cluster := &activeEventCluster{LastSeen: base, EntityAnchors: llm.ExtractEntityAnchors("NVIDIA $NVDA"), TopicTags: llm.ExtractEventTopicTags("earnings beat guidance"), RepTitle: "NVIDIA earnings beat", SparseVec: llm.SparseNgramVector("NVIDIA earnings beat guidance"), SimHash: llm.ComputeSimHash64("NVIDIA earnings beat guidance")}
	news := "英伟达因反垄断问题遭立案调查 ($NVDA)"
	match, score := matchBestClusterWithAnchors([]*activeEventCluster{cluster}, nil, llm.SparseNgramVector(news), llm.ComputeSimHash64(news), llm.ExtractEntityAnchors(news), llm.ExtractEventTopicTags(news), base.Add(time.Hour))
	if match != nil || score != 0 {
		t.Fatalf("earnings and regulatory investigation must stay separate: match=%+v score=%.2f", match, score)
	}
}

var _ driver.Connector = (*phase2ClusterConnector)(nil)
var _ driver.Conn = (*phase2ClusterConn)(nil)
var _ driver.QueryerContext = (*phase2ClusterConn)(nil)
var _ driver.ExecerContext = (*phase2ClusterConn)(nil)
