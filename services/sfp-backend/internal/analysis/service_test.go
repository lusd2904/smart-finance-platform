package analysis

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/scheduler"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/store"
)

type stubAnalysisConnector struct {
	queryFn func(ctx context.Context, query string, args []driver.NamedValue) (*stubAnalysisRows, error)
}

func (c *stubAnalysisConnector) Connect(context.Context) (driver.Conn, error) {
	return &stubAnalysisConn{c: c}, nil
}
func (c *stubAnalysisConnector) Driver() driver.Driver { return nil }

type stubAnalysisConn struct{ c *stubAnalysisConnector }

func (s *stubAnalysisConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (s *stubAnalysisConn) Close() error                        { return nil }
func (s *stubAnalysisConn) Begin() (driver.Tx, error)           { return nil, nil }
func (s *stubAnalysisConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if s.c.queryFn == nil {
		return &stubAnalysisRows{}, nil
	}
	return s.c.queryFn(ctx, query, args)
}

type stubAnalysisRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *stubAnalysisRows) Columns() []string { return r.cols }
func (r *stubAnalysisRows) Close() error      { return nil }
func (r *stubAnalysisRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestBuildJobRowTrustsDBWhenInvokeTargetMismatches(t *testing.T) {
	spec := JobSpec{
		JobID:        124,
		Code:         "reconcile_unknown_orders",
		Category:     "trade",
		Title:        "异常/超时委托自动对账",
		Description:  "旧描述",
		InvokeTarget: "module_task.quant_task.run_reconcile_unknown_orders_job",
		DefaultCron:  "0 0/5 * * * ?",
		QueueType:    "reconcile_unknown_orders",
	}
	dbJob := store.SysJobRow{
		JobID:          124,
		JobName:        "看板行情缓存预热",
		InvokeTarget:   "board_warmup",
		CronExpression: "0 0/10 * * * ?",
		Status:         "0",
		Remark:         sql.NullString{String: "每 10 分钟预热全市场看板行情缓存", Valid: true},
	}
	row := buildJobRow(spec, dbJob, "0", dbJob.CronExpression, store.JobLogRow{
		CreateTime: "2026-12-25 01:10:01",
		Status:     "0",
	}, map[string]interface{}{"124": "2026-12-25 01:20:00"})

	if row["title"] != "看板行情缓存预热" {
		t.Fatalf("expected DB title on target mismatch, got %v", row["title"])
	}
	if row["invokeTarget"] != "board_warmup" {
		t.Fatalf("expected DB invokeTarget on mismatch, got %v", row["invokeTarget"])
	}
	if row["description"] != "每 10 分钟预热全市场看板行情缓存" || row["remark"] != "每 10 分钟预热全市场看板行情缓存" {
		t.Fatalf("expected DB remark trusted on mismatch, got desc=%v remark=%v", row["description"], row["remark"])
	}
	if row["category"] != "market" || row["categoryLabel"] != "行情" {
		t.Fatalf("expected market category derived from board_warmup, got %v/%v", row["category"], row["categoryLabel"])
	}

	// Matching Go alias (sentiment_collect for jobId=100) is NOT treated as a mismatch.
	spec100 := ByID[100]
	row100 := buildJobRow(spec100, store.SysJobRow{
		JobID:        100,
		JobName:      "舆情采集与AI分析",
		InvokeTarget: "sentiment_collect",
		Status:       "0",
	}, "0", "0 0/10 * * * ?", store.JobLogRow{}, map[string]interface{}{})
	if row100["code"] != "sentiment_collect" || row100["title"] != spec100.Title {
		t.Fatalf("matching Go alias should preserve spec metadata, got %+v", row100)
	}
}

func TestOverviewConvertsTimestampsToBeijingAndMatchesBothLogNames(t *testing.T) {
	mr, err := miniredis.Run()
	if err != nil {
		t.Fatal(err)
	}
	defer mr.Close()
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer func() { _ = rdb.Close() }()

	// Heartbeat emitted by sfp-scheduler in UTC.
	hb := map[string]interface{}{
		"alive": true, "workerId": "sched-1", "hostname": "host-1", "pid": 1,
		"queueDepth": 0, "running": []interface{}{},
		"ts": "2026-12-24 17:19:10",
		"jobs": []map[string]interface{}{
			{"jobId": "100", "name": "舆情采集与AI分析", "nextRunTime": "2026-12-24 17:20:00"},
			{"jobId": "110", "name": "亚太收盘复盘(改名)", "nextRunTime": "2026-12-25 08:35:00"},
			{"jobId": "111", "name": "美股收盘市场分析", "nextRunTime": "2026-12-24 21:15:00"},
		},
	}
	hbRaw, _ := json.Marshal(hb)
	_ = mr.Set(scheduler.HeartbeatKey, string(hbRaw))

	var queriedLogNames []string
	logTimeUTC := time.Date(2026, 12, 24, 17, 10, 1, 0, time.UTC)

	sqlDB := sql.OpenDB(&stubAnalysisConnector{
		queryFn: func(_ context.Context, query string, args []driver.NamedValue) (*stubAnalysisRows, error) {
			switch {
			case strings.Contains(query, "ROW_NUMBER() OVER"):
				for _, a := range args {
					if s, ok := a.Value.(string); ok {
						queriedLogNames = append(queriedLogNames, s)
					}
				}
				return &stubAnalysisRows{
					cols: []string{"job_name", "create_time", "status", "job_msg", "exc_info"},
					rows: [][]driver.Value{
						{"舆情采集与AI分析", logTimeUTC, "0", "ok", ""},
						// 110 logged under spec.Title ("亚太收盘市场分析") while DB renamed to "亚太收盘复盘(改名)"
						{"亚太收盘市场分析", logTimeUTC, "0", "apac review ok", ""},
						// 111 logged under dbJob.JobName ("美股收盘市场分析")
						{"美股收盘市场分析", logTimeUTC, "0", "us review ok", ""},
					},
				}, nil
			case strings.Contains(query, "FROM sys_job_log"):
				return &stubAnalysisRows{
					cols: []string{"ok_cnt", "fail_cnt"},
					rows: [][]driver.Value{{int64(3), int64(0)}},
				}, nil
			case strings.Contains(query, "FROM sys_job WHERE job_id IN"):
				return &stubAnalysisRows{
					cols: []string{"job_id", "job_name", "invoke_target", "cron_expression", "status", "remark"},
					rows: [][]driver.Value{
						{int64(100), "舆情采集与AI分析", "sentiment_collect", "0 0/10 * * * ?", "0", nil},
						{int64(110), "亚太收盘复盘(改名)", "market_review", "0 35 8 * * ?", "0", "亚太复盘"},
						{int64(111), "美股收盘市场分析", "market_review", "0 15 21 * * ?", "0", "美股复盘"},
					},
				}, nil
			case strings.Contains(query, "FROM sys_job"):
				return &stubAnalysisRows{
					cols: []string{"job_id", "job_name", "invoke_target", "cron_expression", "status", "remark"},
					rows: [][]driver.Value{},
				}, nil
			default:
				return &stubAnalysisRows{}, nil
			}
		},
	})
	defer func() { _ = sqlDB.Close() }()

	svc := New(&store.DB{DB: sqlDB}, scheduler.New(rdb), scheduler.NewCommander(rdb), "api")
	ov, err := svc.Overview(context.Background())
	if err != nil {
		t.Fatalf("Overview failed: %v", err)
	}
	if ov["heartbeatAt"] != "2026-12-25 01:19:10" {
		t.Fatalf("expected heartbeatAt converted to Beijing 2026-12-25 01:19:10, got %v", ov["heartbeatAt"])
	}

	// Verify both renamed dbJob.JobName and spec.Title were queried for jobId=110.
	hasDBName, hasSpecTitle := false, false
	for _, n := range queriedLogNames {
		if n == "亚太收盘复盘(改名)" {
			hasDBName = true
		}
		if n == "亚太收盘市场分析" {
			hasSpecTitle = true
		}
	}
	if !hasDBName || !hasSpecTitle {
		t.Fatalf("expected both dbJob.JobName and spec.Title in log query, got %v", queriedLogNames)
	}

	jobsList := ov["jobs"].([]map[string]interface{})
	byID := map[int]map[string]interface{}{}
	for _, j := range jobsList {
		byID[j["jobId"].(int)] = j
	}
	if byID[100]["nextRunTime"] != "2026-12-25 01:20:00" || byID[100]["lastRunTime"] != "2026-12-25 01:10:01" {
		t.Fatalf("job 100 times not Beijing: next=%v last=%v", byID[100]["nextRunTime"], byID[100]["lastRunTime"])
	}
	if byID[110]["lastRunTime"] != "2026-12-25 01:10:01" || byID[110]["nextRunTime"] != "2026-12-25 16:35:00" {
		t.Fatalf("job 110 log/next mismatch: next=%v last=%v", byID[110]["nextRunTime"], byID[110]["lastRunTime"])
	}
	if byID[111]["lastRunTime"] != "2026-12-25 01:10:01" || byID[111]["nextRunTime"] != "2026-12-25 05:15:00" {
		t.Fatalf("job 111 log/next mismatch: next=%v last=%v", byID[111]["nextRunTime"], byID[111]["lastRunTime"])
	}

	// Verify Logs() candidate names include both dbJob.JobName and spec.Title.
	cand := jobLogCandidateNames(ByID[110], &store.SysJobRow{
		JobID: 110, JobName: "亚太收盘复盘(改名)", InvokeTarget: "market_review",
	})
	if len(cand) != 2 || cand[0] != "亚太收盘复盘(改名)" || cand[1] != "亚太收盘市场分析" {
		t.Fatalf("unexpected candidate names for job 110 Logs: %v", cand)
	}
}
