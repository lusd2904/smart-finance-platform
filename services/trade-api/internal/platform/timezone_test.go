package platform

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"testing"
	"time"
)

func TestPlatformTimeFormattingUTCToAsiaShanghai(t *testing.T) {
	utcTime := time.Date(2026, 12, 24, 14, 2, 30, 0, time.UTC)
	wantCST := "2026-12-24 22:02:30"

	if got := formatTime(sql.NullTime{Time: utcTime, Valid: true}); got != wantCST {
		t.Fatalf("formatTime(UTC) = %q, want %q", got, wantCST)
	}
	if got := formatTime(sql.NullTime{}); got != "" {
		t.Fatalf("formatTime(null) = %q, want empty", got)
	}
	if got := formatNullableTime(sql.NullTime{Time: utcTime, Valid: true}); got != wantCST {
		t.Fatalf("formatNullableTime(UTC) = %q, want %q", got, wantCST)
	}
	if got := formatSQLTime(sql.NullTime{Time: utcTime, Valid: true}); got != wantCST {
		t.Fatalf("formatSQLTime(UTC) = %v, want %q", got, wantCST)
	}
	if got := formatSQLTime(sql.NullTime{}); got != nil {
		t.Fatalf("formatSQLTime(null) = %v, want nil", got)
	}

	// Verify ListNotifications, ListBacktests, ListStrategyProfiles, and ListRiskEvents all output CST.
	db := sql.OpenDB(&phase3HRGuardConn{
		fn: func(query string, _ []driver.Value) (driver.Rows, error) {
			switch {
			case strings.Contains(query, "FROM plat_notification"):
				return &hrGuardRows{
					cols: []string{"notice_id", "title", "content", "level", "category", "is_read", "create_time"},
					vals: [][]driver.Value{{int64(1), "测试通知", "内容", "info", "system", "0", utcTime}},
				}, nil
			case strings.Contains(query, "FROM plat_backtest_run"):
				return &hrGuardRows{
					cols: []string{"run_id", "symbol", "market", "days", "strategy", "trades", "return_pct", "final_equity", "max_drawdown", "win_rate", "message", "run_type", "symbols_json", "create_time"},
					vals: [][]driver.Value{{int64(1), "AAPL", "US", int64(120), "factor", int64(4), 5.0, 105000.0, 2.0, 60.0, "ok", "single", "", utcTime}},
				}, nil
			case strings.Contains(query, "FROM plat_strategy_profile_user"):
				return &hrGuardRows{cols: []string{"profile_code", "profile_name", "config_json", "update_time"}}, nil
			case strings.Contains(query, "FROM plat_strategy_profile"):
				if strings.Contains(query, "SELECT profile_id") {
					return &hrGuardRows{cols: []string{"profile_id"}, vals: [][]driver.Value{{int64(1)}}}, nil
				}
				return &hrGuardRows{
					cols: []string{"profile_code", "profile_name", "config_json", "update_time"},
					vals: [][]driver.Value{{"balanced", "均衡", `{"buyThreshold":62}`, utcTime}},
				}, nil
			case strings.Contains(query, "FROM plat_risk_rule"):
				return &hrGuardRows{cols: []string{"cnt"}, vals: [][]driver.Value{{int64(1)}}}, nil
			case strings.Contains(query, "FROM plat_user_strategy_bind"):
				return &hrGuardRows{cols: []string{"profile_code"}, vals: [][]driver.Value{{"balanced"}}}, nil
			case strings.Contains(query, "FROM plat_risk_event"):
				return &hrGuardRows{
					cols: []string{"event_id", "rule_id", "event_level", "title", "content", "symbol", "handled", "review_status", "handle_remark", "handled_by", "handle_time", "create_time"},
					vals: [][]driver.Value{{int64(9), int64(1), "warn", "仓位超限", "说明", "AAPL", "0", "pending_review", nil, nil, utcTime, utcTime}},
				}, nil
			case strings.Contains(query, "SELECT COUNT(*) FROM plat_bark_push_log"):
				return &hrGuardRows{cols: []string{"cnt"}, vals: [][]driver.Value{{int64(1)}}}, nil
			case strings.Contains(query, "FROM plat_bark_push_log"):
				return &hrGuardRows{
					cols: []string{"id", "user_id", "market", "slot", "trade_date", "title", "subtitle", "body", "level", "status", "error_msg", "create_time"},
					vals: [][]driver.Value{{int64(1), int64(1), "US", "premarket", "2026-12-24", "美股盘前战报", "摘要", "正文", "active", "sent", "", utcTime}},
				}, nil
			default:
				return &hrGuardRows{}, nil
			}
		},
	})
	defer func() { _ = db.Close() }()

	svc := &Service{Repo: &Repo{DB: db}}
	ctx := context.Background()

	notices, err := svc.ListNotifications(ctx, 1, 10)
	if err != nil || len(notices) != 1 || notices[0]["createTime"] != wantCST {
		t.Fatalf("ListNotifications createTime=%v want %q err=%v", notices, wantCST, err)
	}
	bts, err := svc.ListBacktests(ctx, 1)
	if err != nil || len(bts) != 1 || bts[0].CreateTime != wantCST {
		t.Fatalf("ListBacktests createTime=%+v want %q err=%v", bts, wantCST, err)
	}
	profiles, err := svc.ListStrategyProfiles(ctx, 1)
	if err != nil || len(profiles) != 1 || profiles[0].UpdateTime != wantCST {
		t.Fatalf("ListStrategyProfiles updateTime=%+v want %q err=%v", profiles, wantCST, err)
	}
	events, err := svc.ListRiskEvents(ctx, 1, 10, "")
	if err != nil || len(events) != 1 || events[0]["createTime"] != wantCST || events[0]["handleTime"] != wantCST {
		t.Fatalf("ListRiskEvents times=%+v want %q err=%v", events, wantCST, err)
	}
	barkPage, err := svc.ListBarkLogs(ctx, 1, 1, 30, "", "", "")
	if err != nil || len(barkPage.Items) != 1 || barkPage.Items[0].CreateTime != wantCST {
		t.Fatalf("ListBarkLogs createTime=%+v want %q err=%v", barkPage, wantCST, err)
	}
}
