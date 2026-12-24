package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	mwcfg "github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/config"
	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
)

type clusterTestConnector struct {
	execQueries []string
	nextCID     int64
	claim       string
}

func (c *clusterTestConnector) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *clusterTestConnector) Driver() driver.Driver                        { return nil }
func (c *clusterTestConnector) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (c *clusterTestConnector) Close() error                                 { return nil }
func (c *clusterTestConnector) Begin() (driver.Tx, error)                    { return clusterTestTx{}, nil }
func (c *clusterTestConnector) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "SELECT IFNULL(absa_version,0), absa_claimed_by") {
		return &clusterValueRows{cols: []string{"version", "claim"}, values: [][]driver.Value{{int64(0), c.claim}}}, nil
	}
	if strings.Contains(q, "FROM market_instrument") {
		return &clusterValueRows{cols: []string{"symbol", "market"}, values: [][]driver.Value{{"NVDA", "US"}, {"0700", "HK"}}}, nil
	}
	if strings.Contains(q, "IFNULL(c.absa_attempts") {
		if c.nextCID > 0 {
			return &clusterValueRows{cols: []string{"cluster_id", "rep_source", "rep_title", "rep_url", "first_seen_at", "last_seen_at", "source_count", "news_count", "sources_json", "attempts", "input_hash", "version"}, values: [][]driver.Value{{c.nextCID, "hkex", "[HKEX 0700.HK 腾讯控股] 盈利预警公告：预计利润不及预期", "", time.Now().Add(-time.Minute), time.Now(), int64(1), int64(1), "[]", int64(0), "", int64(0)}}}, nil
		}
		return &clusterEmptyRows{cols: []string{"cluster_id", "rep_source", "rep_title", "rep_url", "first_seen_at", "last_seen_at", "source_count", "news_count", "sources_json", "attempts", "input_hash", "version"}}, nil
	}
	if strings.Contains(q, "FROM sentiment_news n JOIN sentiment_event_cluster") {
		return &clusterValueRows{cols: []string{"content"}, values: [][]driver.Value{{"涉嫌监管风险公告内容"}}}, nil
	}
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

type clusterValueRows struct {
	cols   []string
	values [][]driver.Value
	idx    int
}

func (r *clusterValueRows) Columns() []string { return r.cols }
func (r *clusterValueRows) Close() error      { return nil }
func (r *clusterValueRows) Next(dst []driver.Value) error {
	if r.idx >= len(r.values) {
		return io.EOF
	}
	copy(dst, r.values[r.idx])
	r.idx++
	return nil
}
func (c *clusterTestConnector) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	c.execQueries = append(c.execQueries, q)
	if strings.Contains(q, "absa_claimed_by=?") && len(args) > 0 {
		c.claim, _ = args[0].Value.(string)
	}
	if strings.Contains(q, "INSERT INTO sentiment_event_cluster") {
		c.nextCID++
		return clusterInsertResult{id: c.nextCID, rows: 1}, nil
	}
	return clusterInsertResult{id: c.nextCID, rows: 1}, nil
}

type clusterTestTx struct{}

func (clusterTestTx) Commit() error   { return nil }
func (clusterTestTx) Rollback() error { return nil }

type clusterInsertResult struct {
	id   int64
	rows int64
}

func (r clusterInsertResult) LastInsertId() (int64, error) { return r.id, nil }
func (r clusterInsertResult) RowsAffected() (int64, error) { return r.rows, nil }

type clusterEmptyRows struct {
	cols []string
}

func (r *clusterEmptyRows) Columns() []string         { return r.cols }
func (r *clusterEmptyRows) Close() error              { return nil }
func (r *clusterEmptyRows) Next([]driver.Value) error { return io.EOF }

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

func TestEntityCatalogFailsClosedAndCanonicalizesMarkets(t *testing.T) {
	catalog := &entityCatalog{
		instruments: map[string]catalogSecurity{
			"HK|0700":   {Symbol: "0700", Market: "HK"},
			"CN|600519": {Symbol: "600519", Market: "CN"},
			"US|BABA":   {Symbol: "BABA", Market: "US"},
			"HK|BABA":   {Symbol: "BABA", Market: "HK"},
		},
		aliases: map[string]map[string]catalogSecurity{
			"ADR-X":  {"US|BABA": {Symbol: "BABA", Market: "US"}, "HK|BABA": {Symbol: "BABA", Market: "HK"}},
			"ADR-US": {"US|BABA": {Symbol: "BABA", Market: "US"}},
		},
	}
	for _, tc := range []struct{ symbol, market, wantSymbol, wantMarket, wantErr string }{
		{"00700.HK", "", "0700", "HK", ""},
		{"600519.SH", "CN", "600519", "CN", ""},
		{"BABA.US", "US", "BABA", "US", ""},
		{"BABA.HK", "US", "", "", "market_mismatch"},
		{"ADR-X", "", "", "", "ambiguous_symbol"},
		{"MISSING", "US", "", "", "unknown_symbol"},
		{"ADR-US", "US", "BABA", "US", ""},
	} {
		got, reason := catalog.resolve(tc.symbol, tc.market)
		if reason != tc.wantErr || got.Symbol != tc.wantSymbol || got.Market != tc.wantMarket {
			t.Errorf("resolve(%q,%q) = %+v,%q; want symbol=%q market=%q reason=%q", tc.symbol, tc.market, got, reason, tc.wantSymbol, tc.wantMarket, tc.wantErr)
		}
	}
}

func TestABSAExponentialRetrySchedule(t *testing.T) {
	for attempt, want := range map[int]time.Duration{1: 2 * time.Minute, 2: 10 * time.Minute, 3: 30 * time.Minute} {
		if got := retryDelay(attempt); got != want {
			t.Errorf("retryDelay(%d)=%s want %s", attempt, got, want)
		}
	}
	if !transientABSA(llm.ABSAResponse{Code: 429}) || transientABSA(llm.ABSAResponse{Code: 422, Error: "parse"}) {
		t.Fatal("transient error classification is incorrect")
	}
}

type mockClusterRow struct {
	id              int64
	fingerprint     string
	repNewsID       int64
	repSource       string
	repTitle        string
	repContent      string
	repURL          string
	sourcesJSON     string
	firstSeen       time.Time
	lastSeen        time.Time
	newsCount       int
	sourceCount     int
	status          string
	attempts        int
	nextRetryAt     *time.Time
	inputHash       string
	version         int
	claimedBy       string
	sentiment       float64
	lastReanalyzeAt *time.Time
	reanalyzeCount  int
}

type mockImpactRow struct {
	clusterID       int64
	symbol          string
	market          string
	role            string
	eventType       string
	sentiment       float64
	surprise        float64
	novelty         float64
	horizonHours    float64
	highRisk        int
	summary         string
	eventTime       time.Time
	analysisVersion int
	revoked         int
}

type mockHistoryRow struct {
	clusterID int64
	version   int
	action    string
	symbol    string
	market    string
	role      string
	highRisk  int
}

type mockRejectedRow struct {
	clusterID int64
	version   int
	rawSymbol string
	rawMarket string
	reason    string
}

type statefulClusterDB struct {
	mu             sync.Mutex
	queryCount     int
	activeRows     int
	queryWhileRows int
	nextCID        int64
	clusters       map[int64]*mockClusterRow
	impacts        map[string]*mockImpactRow
	history        []mockHistoryRow
	rejected       []mockRejectedRow
	instruments    [][2]string
	claimConflict  bool
}

func newStatefulClusterDB(instruments [][2]string) *statefulClusterDB {
	return &statefulClusterDB{
		clusters:    map[int64]*mockClusterRow{},
		impacts:     map[string]*mockImpactRow{},
		instruments: instruments,
	}
}

func (db *statefulClusterDB) Connect(context.Context) (driver.Conn, error) { return db, nil }
func (db *statefulClusterDB) Driver() driver.Driver                        { return nil }
func (db *statefulClusterDB) Prepare(string) (driver.Stmt, error)          { return nil, errors.New("unused") }
func (db *statefulClusterDB) Close() error                                 { return nil }
func (db *statefulClusterDB) Begin() (driver.Tx, error)                    { return clusterTestTx{}, nil }

func toInt64Arg(v driver.Value) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	default:
		return 0
	}
}

func toStrArg(v driver.Value) string {
	if v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func toFloatArg(v driver.Value) float64 {
	f, _ := v.(float64)
	return f
}

func (db *statefulClusterDB) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	db.queryCount++
	if db.activeRows > 0 {
		db.queryWhileRows++
	}
	now := time.Now().UTC()
	switch {
	case strings.Contains(q, "FROM ai_models"):
		return &clusterEmptyRows{cols: []string{"model_id", "base_url", "api_key", "model_code", "temperature", "scope"}}, nil
	case strings.Contains(q, "FROM market_instrument"):
		vals := make([][]driver.Value, 0, len(db.instruments))
		for _, inst := range db.instruments {
			if strings.Contains(q, "SELECT market, symbol, name") {
				vals = append(vals, []driver.Value{inst[1], inst[0], inst[0]})
			} else {
				vals = append(vals, []driver.Value{inst[0], inst[1]})
			}
		}
		if strings.Contains(q, "SELECT market, symbol, name") {
			return &clusterValueRows{cols: []string{"market", "symbol", "name"}, values: vals}, nil
		}
		return &clusterValueRows{cols: []string{"symbol", "market"}, values: vals}, nil
	case strings.Contains(q, "FROM market_symbol_alias"):
		return nil, errors.New("Error 1146: Table 'market_symbol_alias' doesn't exist")
	case strings.Contains(q, "SELECT COUNT(*), MIN(create_time) FROM sentiment_event_cluster"):
		var cnt int64
		var oldest driver.Value
		for _, c := range db.clusters {
			if c.status == "pending" || c.status == "retry" || c.status == "processing" {
				cnt++
				if oldest == nil || c.firstSeen.Before(oldest.(time.Time)) {
					oldest = c.firstSeen
				}
			}
		}
		return &clusterValueRows{cols: []string{"cnt", "oldest"}, values: [][]driver.Value{{cnt, oldest}}}, nil
	case strings.Contains(q, "IFNULL(c.absa_attempts,0)"):
		limit := int(toInt64Arg(args[len(args)-1].Value))
		var ids []int64
		for id, c := range db.clusters {
			if c.status == "pending" || (c.status == "retry" && (c.nextRetryAt == nil || !c.nextRetryAt.After(now))) {
				ids = append(ids, id)
			}
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		if limit > 0 && len(ids) > limit {
			ids = ids[:limit]
		}
		vals := make([][]driver.Value, 0, len(ids))
		for _, id := range ids {
			c := db.clusters[id]
			vals = append(vals, []driver.Value{
				c.id, c.repSource, c.repTitle, c.repURL, c.firstSeen, c.lastSeen,
				int64(c.sourceCount), int64(c.newsCount), c.sourcesJSON,
				int64(c.attempts), c.inputHash, int64(c.version),
			})
		}
		return &clusterValueRows{
			cols:   []string{"cluster_id", "rep_source", "rep_title", "rep_url", "first_seen_at", "last_seen_at", "source_count", "news_count", "sources_json", "attempts", "input_hash", "version"},
			values: vals,
		}, nil
	case strings.Contains(q, "FROM sentiment_news n JOIN sentiment_event_cluster"):
		cid := toInt64Arg(args[0].Value)
		if c := db.clusters[cid]; c != nil {
			return &clusterValueRows{cols: []string{"content"}, values: [][]driver.Value{{c.repContent}}}, nil
		}
		return &clusterEmptyRows{cols: []string{"content"}}, nil
	case strings.Contains(q, "FROM sentiment_news WHERE news_id IN"):
		var vals [][]driver.Value
		for _, arg := range args {
			nid := toInt64Arg(arg.Value)
			for _, c := range db.clusters {
				if c.repNewsID == nid {
					vals = append(vals, []driver.Value{nid, c.repContent})
					break
				}
			}
		}
		return &clusterValueRows{cols: []string{"news_id", "content"}, values: vals}, nil
	case strings.Contains(q, "FROM sentiment_news WHERE news_id=?"):
		nid := toInt64Arg(args[0].Value)
		for _, c := range db.clusters {
			if c.repNewsID == nid {
				return &clusterValueRows{cols: []string{"content"}, values: [][]driver.Value{{c.repContent}}}, nil
			}
		}
		return &clusterEmptyRows{cols: []string{"content"}}, nil
	case strings.Contains(q, "SELECT cluster_id, IFNULL(entity_anchors_json,''), IFNULL(multi_source_summary,'')"):
		return &clusterEmptyRows{cols: []string{"cluster_id", "anchors", "summary"}}, nil
	case strings.Contains(q, "SELECT IFNULL(absa_input_hash,''), absa_status"):
		cid := toInt64Arg(args[0].Value)
		if c := db.clusters[cid]; c != nil {
			var last driver.Value
			if c.lastReanalyzeAt != nil {
				last = *c.lastReanalyzeAt
			}
			return &clusterValueRows{cols: []string{"hash", "status", "sentiment", "last"}, values: [][]driver.Value{{c.inputHash, c.status, c.sentiment, last}}}, nil
		}
		return &clusterEmptyRows{cols: []string{"hash", "status", "sentiment", "last"}}, nil
	case strings.Contains(q, "SELECT COUNT(*) FROM sentiment_entity_impact_history"):
		cid := toInt64Arg(args[0].Value)
		var cnt int64
		for _, h := range db.history {
			if h.clusterID == cid && h.action == "reanalyze" {
				cnt++
			}
		}
		return &clusterValueRows{cols: []string{"cnt"}, values: [][]driver.Value{{cnt}}}, nil
	case strings.Contains(q, "SELECT IFNULL(absa_version,0), absa_claimed_by"):
		cid := toInt64Arg(args[0].Value)
		if c := db.clusters[cid]; c != nil {
			var claim driver.Value
			if c.claimedBy != "" {
				claim = c.claimedBy
			}
			return &clusterValueRows{cols: []string{"version", "claim"}, values: [][]driver.Value{{int64(c.version), claim}}}, nil
		}
		return &clusterEmptyRows{cols: []string{"version", "claim"}}, nil
	case strings.Contains(q, "FROM sentiment_entity_impact WHERE cluster_id=?"):
		cid := toInt64Arg(args[0].Value)
		var vals [][]driver.Value
		for _, imp := range db.impacts {
			if imp.clusterID == cid && imp.revoked == 0 {
				vals = append(vals, []driver.Value{
					imp.symbol, imp.market, imp.role, imp.eventType, imp.sentiment, imp.surprise,
					imp.novelty, imp.horizonHours, int64(imp.highRisk), imp.summary, imp.eventTime,
				})
			}
		}
		return &clusterValueRows{
			cols:   []string{"symbol", "market", "role", "event_type", "sentiment", "surprise", "novelty", "horizon_hours", "high_risk", "summary", "event_time"},
			values: vals,
		}, nil
	case strings.Contains(q, "SELECT cluster_id, IFNULL(entity_anchors_json,''), IFNULL(multi_source_summary,'')"):
		return &clusterEmptyRows{cols: []string{"cluster_id", "anchors", "summary"}}, nil
	case strings.Contains(q, "FROM sentiment_event_cluster"):
		var ids []int64
		for id := range db.clusters {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		vals := make([][]driver.Value, 0, len(ids))
		for _, id := range ids {
			c := db.clusters[id]
			vals = append(vals, []driver.Value{
				c.id, c.fingerprint, c.repNewsID, c.repSource, c.repTitle, c.repURL,
				"", c.sourcesJSON, c.firstSeen, c.lastSeen, int64(c.newsCount), int64(c.sourceCount),
			})
		}
		db.activeRows++
		return &trackedClusterRows{Rows: &clusterValueRows{
			cols:   []string{"cluster_id", "fingerprint", "rep_news_id", "rep_source", "rep_title", "rep_url", "embedding_json", "sources_json", "first_seen_at", "last_seen_at", "news_count", "source_count"},
			values: vals,
		}, db: db}, nil
	default:
		return &clusterEmptyRows{}, nil
	}
}

type trackedClusterRows struct {
	driver.Rows
	db     *statefulClusterDB
	closed bool
}

func (r *trackedClusterRows) Close() error {
	if !r.closed {
		r.closed = true
		r.db.mu.Lock()
		r.db.activeRows--
		r.db.mu.Unlock()
	}
	return r.Rows.Close()
}

func (db *statefulClusterDB) ExecContext(_ context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	switch {
	case strings.Contains(q, "INSERT INTO sentiment_event_cluster"):
		db.nextCID++
		c := &mockClusterRow{
			id:          db.nextCID,
			fingerprint: toStrArg(args[0].Value),
			repNewsID:   toInt64Arg(args[1].Value),
			repSource:   toStrArg(args[2].Value),
			repTitle:    toStrArg(args[3].Value),
			repURL:      toStrArg(args[4].Value),
			firstSeen:   args[6].Value.(time.Time),
			lastSeen:    args[7].Value.(time.Time),
			newsCount:   1,
			sourceCount: int(toInt64Arg(args[8].Value)),
			sourcesJSON: toStrArg(args[9].Value),
			status:      "pending",
			inputHash:   toStrArg(args[10].Value),
		}
		db.clusters[c.id] = c
		return clusterInsertResult{id: c.id, rows: 1}, nil
	case strings.Contains(q, "SET first_seen_at=?,last_seen_at=?,news_count=?"):
		if c := db.clusters[toInt64Arg(args[6].Value)]; c != nil {
			c.firstSeen = args[0].Value.(time.Time)
			c.lastSeen = args[1].Value.(time.Time)
			c.newsCount = int(toInt64Arg(args[2].Value))
			c.sourceCount = int(toInt64Arg(args[3].Value))
			c.sourcesJSON = toStrArg(args[4].Value)
		}
		return clusterInsertResult{rows: 1}, nil
	case strings.Contains(q, "SET last_seen_at = ?, news_count = ?"):
		cid := toInt64Arg(args[5].Value)
		if c := db.clusters[cid]; c != nil {
			if t, ok := args[0].Value.(time.Time); ok {
				c.lastSeen = t
			}
			c.newsCount = int(toInt64Arg(args[1].Value))
			c.sourceCount = int(toInt64Arg(args[2].Value))
			c.sourcesJSON = toStrArg(args[3].Value)
		}
		return clusterInsertResult{rows: 1}, nil
	case strings.Contains(q, "SET absa_status='processing', absa_claimed_by=?"):
		if db.claimConflict {
			return clusterInsertResult{rows: 0}, nil
		}
		claim := toStrArg(args[0].Value)
		cid := toInt64Arg(args[1].Value)
		c := db.clusters[cid]
		if c == nil || (c.status != "pending" && c.status != "retry") {
			return clusterInsertResult{rows: 0}, nil
		}
		c.status = "processing"
		c.claimedBy = claim
		return clusterInsertResult{rows: 1}, nil
	case strings.Contains(q, "SET absa_status='retry'"):
		nextRetry := args[0].Value.(time.Time)
		cid := toInt64Arg(args[2].Value)
		if c := db.clusters[cid]; c != nil {
			c.status = "retry"
			c.attempts++
			c.nextRetryAt = &nextRetry
			c.claimedBy = ""
		}
		return clusterInsertResult{rows: 1}, nil
	case strings.Contains(q, "SET absa_status='pending', absa_input_hash=?"):
		cid := toInt64Arg(args[len(args)-1].Value)
		if c := db.clusters[cid]; c != nil {
			now := time.Now().UTC()
			c.status = "pending"
			c.inputHash = toStrArg(args[0].Value)
			c.repNewsID = toInt64Arg(args[1].Value)
			c.repSource = toStrArg(args[2].Value)
			c.repTitle = toStrArg(args[3].Value)
			c.repURL = toStrArg(args[4].Value)
			c.attempts = 0
			c.nextRetryAt = nil
			c.reanalyzeCount = int(toInt64Arg(args[len(args)-2].Value))
			c.lastReanalyzeAt = &now
		}
		return clusterInsertResult{rows: 1}, nil
	case strings.Contains(q, "SET event_type=?,novelty=?"):
		cid := toInt64Arg(args[12].Value)
		if c := db.clusters[cid]; c != nil {
			c.sentiment = toFloatArg(args[3].Value)
			c.status = toStrArg(args[5].Value)
			c.version = int(toInt64Arg(args[8].Value))
			c.inputHash = toStrArg(args[10].Value)
			c.claimedBy = ""
		}
		return clusterInsertResult{rows: 1}, nil
	case strings.Contains(q, "INSERT INTO sentiment_entity_impact ("):
		cid := toInt64Arg(args[0].Value)
		sym := toStrArg(args[1].Value)
		mkt := toStrArg(args[2].Value)
		role := toStrArg(args[3].Value)
		key := fmt.Sprintf("%d|%s|%s|%s", cid, mkt, sym, role)
		db.impacts[key] = &mockImpactRow{
			clusterID:       cid,
			symbol:          sym,
			market:          mkt,
			role:            role,
			eventType:       toStrArg(args[4].Value),
			sentiment:       toFloatArg(args[5].Value),
			surprise:        toFloatArg(args[6].Value),
			novelty:         toFloatArg(args[7].Value),
			horizonHours:    toFloatArg(args[8].Value),
			highRisk:        int(toInt64Arg(args[9].Value)),
			summary:         toStrArg(args[10].Value),
			eventTime:       args[11].Value.(time.Time),
			analysisVersion: int(toInt64Arg(args[12].Value)),
			revoked:         0,
		}
		return clusterInsertResult{rows: 1}, nil
	case strings.Contains(q, "UPDATE sentiment_entity_impact SET revoked=1"):
		ver := int(toInt64Arg(args[0].Value))
		cid := toInt64Arg(args[1].Value)
		mkt := toStrArg(args[2].Value)
		sym := toStrArg(args[3].Value)
		role := toStrArg(args[4].Value)
		key := fmt.Sprintf("%d|%s|%s|%s", cid, mkt, sym, role)
		if imp := db.impacts[key]; imp != nil {
			imp.revoked = 1
			imp.highRisk = 0
			imp.analysisVersion = ver
		}
		return clusterInsertResult{rows: 1}, nil
	case strings.Contains(q, "INSERT INTO sentiment_entity_impact_history"):
		if strings.Contains(q, "'reanalyze'") {
			db.history = append(db.history, mockHistoryRow{
				clusterID: toInt64Arg(args[0].Value),
				action:    "reanalyze",
			})
		} else {
			db.history = append(db.history, mockHistoryRow{
				clusterID: toInt64Arg(args[0].Value),
				version:   int(toInt64Arg(args[1].Value)),
				action:    toStrArg(args[2].Value),
				symbol:    toStrArg(args[3].Value),
				market:    toStrArg(args[4].Value),
				role:      toStrArg(args[5].Value),
				highRisk:  int(toInt64Arg(args[11].Value)),
			})
		}
		return clusterInsertResult{rows: 1}, nil
	case strings.Contains(q, "INSERT INTO sentiment_entity_rejected"):
		db.rejected = append(db.rejected, mockRejectedRow{
			clusterID: toInt64Arg(args[0].Value),
			version:   int(toInt64Arg(args[1].Value)),
			rawSymbol: toStrArg(args[2].Value),
			rawMarket: toStrArg(args[3].Value),
			reason:    toStrArg(args[5].Value),
		})
		return clusterInsertResult{rows: 1}, nil
	default:
		return clusterInsertResult{rows: 1}, nil
	}
}

func TestClusterPersistentQueueDrains15ClustersAcrossRounds(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{{
				"finish_reason": "stop",
				"message": map[string]string{
					"content": `{"event_type":"earnings_beat","novelty":0.9,"surprise":1.2,"sentiment":0.7,"summary":"业绩超预期","entity_impacts":[{"symbol":"NVDA","market":"US","role":"direct","sentiment":0.7,"summary":"正面"}]}`,
				},
			}},
		})
	}))
	defer srv.Close()

	mockDB := newStatefulClusterDB([][2]string{{"NVDA", "US"}})
	db := sql.OpenDB(mockDB)
	defer db.Close()
	svc := NewServiceWithDB(db, mwcfg.Config{})
	svc.llm = llm.NewClientWithHTTP(srv.Client())
	cands := []aiModelRow{{ModelID: 1, BaseURL: srv.URL, APIKey: "sk-test", ModelCode: "grok-4.7"}}

	now := time.Now().UTC()
	events := [][2]string{
		{"SolarEdge inverter fire recall", "European solar distributor halts residential shipments"},
		{"Pfizer oncology trial primary endpoint", "Phase three clinical study improves survival rates"},
		{"Boeing 787 fuselage inspection delay", "Aviation regulator mandates composite wing checks"},
		{"Exxon offshore Guyana drilling rig", "Deepwater oil block reaches record barrel output"},
		{"Starlink maritime broadband contract", "Cruise fleet upgrades low earth orbit antennas"},
		{"CATL sodium ion battery factory", "Automaker signs multi year cell supply agreement"},
		{"Vertiv liquid cooling data center", "Hyperscaler orders direct chip thermal racks"},
		{"Figure humanoid warehouse robot", "Logistics hub deploys bipedal parcel handlers"},
		{"Cameco uranium enrichment quota", "Nuclear utility locks ten year fuel delivery"},
		{"IBM quantum cryptography chip", "Post quantum lattice algorithm passes NIST audit"},
		{"Alstom high speed rail signaling", "European corridor installs automated braking network"},
		{"Orsted offshore wind turbine blade", "North Sea electricity auction sets strike price"},
		{"Ginkgo synthetic enzyme fermentation", "Biomanufacturing lab cuts industrial reagent cost"},
		{"ASML extreme ultraviolet lithography", "Foundry installs high aperture wafer scanner"},
		{"Corning specialty ceramic substrate", "Optical glass plant expands semiconductor wafer line"},
	}
	var rows []unanalyzedNews
	for i, ev := range events {
		rows = append(rows, unanalyzedNews{
			NewsID:  int64(200 + i),
			Source:  "reuters",
			Title:   ev[0],
			Content: ev[1],
			PubAt:   now.Add(-time.Duration(i) * time.Minute),
		})
	}

	s1, err := svc.ClusterAndAnalyzeEvents(context.Background(), rows, cands)
	if err != nil {
		t.Fatalf("round 1 failed: %v", err)
	}
	if s1.NewClusters != 15 || calls != 12 || s1.QueueLength != 15 {
		t.Fatalf("round 1 unexpected: stats=%+v calls=%d", s1, calls)
	}

	// 第 2 轮无新新闻，继续从持久队列排空剩余 3 个 pending 簇
	s2, err := svc.ClusterAndAnalyzeEvents(context.Background(), nil, cands)
	if err != nil {
		t.Fatalf("round 2 drain failed: %v", err)
	}
	if s2.QueueLength != 3 || calls != 15 {
		t.Fatalf("round 2 unexpected: stats=%+v calls=%d", s2, calls)
	}
	for id, c := range mockDB.clusters {
		if c.status != "done" || c.version != 1 {
			t.Fatalf("cluster %d not finished cleanly: %+v", id, c)
		}
	}
	// 第 3 轮队列为空，不再重复调用 LLM
	s3, err := svc.ClusterAndAnalyzeEvents(context.Background(), nil, cands)
	if err != nil || s3.QueueLength != 0 || calls != 15 {
		t.Fatalf("round 3 expected idle queue, got stats=%+v calls=%d err=%v", s3, calls, err)
	}
}

func TestClusterConcurrentCASClaimSkipsLLM(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	mockDB := newStatefulClusterDB([][2]string{{"NVDA", "US"}})
	mockDB.claimConflict = true
	db := sql.OpenDB(mockDB)
	defer db.Close()
	svc := NewServiceWithDB(db, mwcfg.Config{})
	svc.llm = llm.NewClientWithHTTP(srv.Client())
	cands := []aiModelRow{{ModelID: 1, BaseURL: srv.URL, APIKey: "sk-test", ModelCode: "grok-4.7"}}

	_, err := svc.ClusterAndAnalyzeEvents(context.Background(), []unanalyzedNews{
		{NewsID: 301, Source: "sec_edgar", Title: "NVIDIA files 8-K update", Content: "details", PubAt: time.Now().UTC()},
	}, cands)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 0 {
		t.Fatalf("expected 0 LLM calls when CAS claim loses race, got %d", calls)
	}
}

func TestClusterRetryBackoffAndTerminalFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate_limited"}`))
	}))
	defer srv.Close()

	mockDB := newStatefulClusterDB([][2]string{{"0700", "HK"}})
	db := sql.OpenDB(mockDB)
	defer db.Close()
	svc := NewServiceWithDB(db, mwcfg.Config{})
	svc.llm = llm.NewClientWithHTTP(srv.Client())
	cands := []aiModelRow{{ModelID: 1, BaseURL: srv.URL, APIKey: "sk-test", ModelCode: "grok-4.7"}}

	s1, err := svc.ClusterAndAnalyzeEvents(context.Background(), []unanalyzedNews{
		{NewsID: 401, Source: "hkex", Title: "[HKEX 0700.HK 腾讯控股] 盈利预警公告：预计利润不及预期", Content: "利润不及预期", PubAt: time.Now().UTC()},
	}, cands)
	if err != nil {
		t.Fatalf("round 1 failed: %v", err)
	}
	if s1.RetryCount != 1 || mockDB.clusters[1].status != "retry" || mockDB.clusters[1].attempts != 1 {
		t.Fatalf("expected retry with attempts=1, got stats=%+v cluster=%+v", s1, mockDB.clusters[1])
	}

	// 模拟已经重试 3 次到达上限，下一轮到期应直接规则降级为 fallback
	past := time.Now().UTC().Add(-time.Minute)
	mockDB.clusters[1].attempts = 3
	mockDB.clusters[1].nextRetryAt = &past
	s2, err := svc.ClusterAndAnalyzeEvents(context.Background(), nil, cands)
	if err != nil {
		t.Fatalf("round 2 fallback failed: %v", err)
	}
	if s2.FallbackCount != 1 || mockDB.clusters[1].status != "fallback" {
		t.Fatalf("expected fallback terminal state after max retries, got stats=%+v cluster=%+v", s2, mockDB.clusters[1])
	}
}

func TestClusterVersionedReanalysisRevokesOldEntityAndLogsRejects(t *testing.T) {
	callNo := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callNo++
		w.Header().Set("Content-Type", "application/json")
		content := `{"event_type":"regulatory_probe","novelty":0.9,"surprise":-1.8,"sentiment":-0.85,"summary":"遭调查","entity_impacts":[{"symbol":"NVDA","market":"US","role":"direct","sentiment":-0.85,"summary":"受监管调查"},{"symbol":"FAKE999","market":"US","role":"direct","sentiment":-0.7,"summary":"无效代码"}]}`
		if callNo >= 2 {
			// v2 澄清撤销 NVDA 高危，改为正面关联 AMD
			content = `{"event_type":"general","novelty":1.0,"surprise":0.8,"sentiment":0.5,"summary":"官方公告澄清调查不实","entity_impacts":[{"symbol":"AMD","market":"US","role":"competitor","sentiment":0.3,"summary":"行业情绪修复"}]}`
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{{
				"finish_reason": "stop",
				"message":       map[string]string{"content": content},
			}},
		})
	}))
	defer srv.Close()

	mockDB := newStatefulClusterDB([][2]string{{"NVDA", "US"}, {"AMD", "US"}})
	db := sql.OpenDB(mockDB)
	defer db.Close()
	svc := NewServiceWithDB(db, mwcfg.Config{})
	svc.llm = llm.NewClientWithHTTP(srv.Client())
	cands := []aiModelRow{{ModelID: 1, BaseURL: srv.URL, APIKey: "sk-test", ModelCode: "grok-4.7"}}
	now := time.Now().UTC()

	// v1 首次分析：NVDA 写入高危，FAKE999 进拒绝审计表
	s1, err := svc.ClusterAndAnalyzeEvents(context.Background(), []unanalyzedNews{
		{NewsID: 501, Source: "eastmoney", Title: "英伟达因反垄断问题遭到市场监管部门正式立案调查 ($NVDA)", Content: "传闻监管部门启动反垄断立案调查。", PubAt: now.Add(-2 * time.Hour)},
	}, cands)
	if err != nil {
		t.Fatalf("v1 failed: %v", err)
	}
	if s1.ImpactsWritten != 1 || s1.HighRiskCount != 1 || s1.RejectedEntities != 1 || len(mockDB.rejected) != 1 {
		t.Fatalf("v1 unexpected: stats=%+v rejected=%+v", s1, mockDB.rejected)
	}
	if mockDB.rejected[0].rawSymbol != "FAKE999" || mockDB.rejected[0].reason != "unknown_symbol" {
		t.Fatalf("unexpected rejected record: %+v", mockDB.rejected[0])
	}

	// 同内容哈希转载：不得触发重分析
	_, err = svc.ClusterAndAnalyzeEvents(context.Background(), []unanalyzedNews{
		{NewsID: 502, Source: "sina", Title: "英伟达因反垄断问题遭到市场监管部门正式立案调查 ($NVDA)", Content: "传闻监管部门启动反垄断立案调查。", PubAt: now.Add(-time.Hour)},
	}, cands)
	if err != nil || callNo != 1 {
		t.Fatalf("duplicate reprint should not trigger reanalysis, callNo=%d err=%v", callNo, err)
	}

	// 官方公告澄清反转方向：触发 v2 重分析，撤销旧 NVDA 高危实体并写历史表
	_, err = svc.ClusterAndAnalyzeEvents(context.Background(), []unanalyzedNews{
		{NewsID: 503, Source: "sec_edgar", Title: "英伟达因反垄断问题遭到市场监管部门正式立案调查澄清公告 ($NVDA)", Content: "官方正式澄清立案调查传闻不实并撤销相关风险提示。", PubAt: now},
	}, cands)
	if err != nil {
		t.Fatalf("v2 reanalysis failed: %v", err)
	}
	if callNo != 2 || mockDB.clusters[1].version != 2 {
		t.Fatalf("expected v2 reanalysis call, callNo=%d cluster=%+v", callNo, mockDB.clusters[1])
	}
	nvda := mockDB.impacts["1|US|NVDA|direct"]
	if nvda == nil || nvda.revoked != 1 || nvda.highRisk != 0 || nvda.analysisVersion != 2 {
		t.Fatalf("expected NVDA revoked with high_risk=0 at v2, got %+v", nvda)
	}
	amd := mockDB.impacts["1|US|AMD|competitor"]
	if amd == nil || amd.revoked != 0 || amd.analysisVersion != 2 {
		t.Fatalf("expected AMD active at v2, got %+v", amd)
	}
	hasRevokeHistory := false
	for _, h := range mockDB.history {
		if h.action == "revoke" && h.symbol == "NVDA" && h.version == 2 && h.highRisk == 0 {
			hasRevokeHistory = true
		}
	}
	if !hasRevokeHistory {
		t.Fatalf("expected revoke audit record in history, got %+v", mockDB.history)
	}
}

func TestMergeABSAQueueDualPriority70Fresh30Backlog(t *testing.T) {
	fresh := make([]queuedABSA, 0, 12)
	for i := 1; i <= 12; i++ {
		fresh = append(fresh, queuedABSA{ID: int64(100 + i)})
	}
	backlog := make([]queuedABSA, 0, 12)
	for i := 1; i <= 12; i++ {
		backlog = append(backlog, queuedABSA{ID: int64(i)})
	}
	merged := mergeABSAQueue(fresh, backlog, 12)
	if len(merged) != 12 {
		t.Fatalf("expected 12 merged items, got %d", len(merged))
	}
	freshCount, backlogCount := 0, 0
	for _, it := range merged {
		if it.ID > 100 {
			freshCount++
		} else {
			backlogCount++
		}
	}
	if freshCount != 8 || backlogCount != 4 {
		t.Fatalf("expected 8 fresh + 4 backlog (70/30), got fresh=%d backlog=%d", freshCount, backlogCount)
	}
	if allFresh := mergeABSAQueue(fresh, nil, 12); len(allFresh) != 12 {
		t.Fatalf("expected fresh spillover to fill 12 slots, got %d", len(allFresh))
	}
	if fewFresh := mergeABSAQueue(fresh[:3], backlog, 12); len(fewFresh) != 12 {
		t.Fatalf("expected backlog spillover to fill 12 slots, got %d", len(fewFresh))
	}
}
