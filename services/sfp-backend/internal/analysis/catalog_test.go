package analysis

import "testing"

func TestBarkPushCatalogRegistration(t *testing.T) {
	bark, ok := ByID[169]
	if !ok {
		t.Fatal("expected jobId=169 (bark_push) registered in analysis Catalog")
	}
	feishu, ok := ByID[117]
	if !ok {
		t.Fatal("expected jobId=117 (feishu_push) registered in analysis Catalog")
	}
	if bark.Code != "bark_push" || bark.QueueType != "bark_push" || bark.InvokeTarget != "bark_push" {
		t.Fatalf("unexpected bark_push spec: %+v", bark)
	}
	if bark.Category != "trade" || bark.Category != feishu.Category {
		t.Fatalf("expected bark_push category=trade aligned with feishu_push, got %q vs %q", bark.Category, feishu.Category)
	}
	if bark.DefaultCron != feishu.DefaultCron || bark.Heavy != feishu.Heavy || bark.DefaultStatus != feishu.DefaultStatus {
		t.Fatalf("expected bark_push cadence/heavy/status aligned with feishu_push: bark=%+v feishu=%+v", bark, feishu)
	}
}

func TestJob124BoardWarmupAndMarketReviewCatalog(t *testing.T) {
	j124, ok := ByID[124]
	if !ok {
		t.Fatal("expected jobId=124 registered in analysis Catalog")
	}
	if j124.Code != "board_warmup" || j124.InvokeTarget != "board_warmup" || j124.QueueType != "board_warmup" {
		t.Fatalf("unexpected jobId=124 spec: %+v", j124)
	}
	if j124.Category != "market" || j124.Title != "看板行情缓存预热" || j124.DefaultCron != "0 0/10 * * * ?" {
		t.Fatalf("unexpected jobId=124 metadata: %+v", j124)
	}
	if j110, ok := ByID[110]; !ok || j110.Title != "亚太收盘市场分析" || j110.InvokeTarget != "market_review" {
		t.Fatalf("unexpected jobId=110 spec: ok=%v %+v", ok, j110)
	}
	if j111, ok := ByID[111]; !ok || j111.Title != "美股收盘市场分析" || j111.InvokeTarget != "market_review" {
		t.Fatalf("unexpected jobId=111 spec: ok=%v %+v", ok, j111)
	}
}

func TestHumanizeCronQuartzAndBeijingTime(t *testing.T) {
	cases := []struct {
		expr string
		want string
	}{
		{"", "--"},
		{"0 0/10 * * * ?", "每 10 分钟"},
		{"0 */5 * * * ?", "每 5 分钟"},
		{"0 15 * * * ?", "每小时第 15 分钟"},
		{"0 30 5 * * ?", "每天 13:30 北京时间"},
		{"0 0 22 * * ?", "每天 06:00 北京时间"},
		{"0 50 7,8,21 * * ?", "每天 15:50 / 16:50 / 05:50 北京时间"},
		{"0 0 1 ? * 7", "每周六 09:00 北京时间"},
		{"0 0 1 ? * SAT", "每周六 09:00 北京时间"},
		{"0 0 1 ? * SUN", "每周日 09:00 北京时间"},
		// UTC Saturday 22:00 crosses midnight into Beijing Sunday 06:00
		{"0 0 22 ? * 7", "每周日 06:00 北京时间"},
		// UTC Sunday 20:00 crosses midnight into Beijing Monday 04:00
		{"0 0 20 ? * SUN", "每周一 04:00 北京时间"},
		// UTC Mon-Fri 07:30 -> Beijing Mon-Fri 15:30
		{"0 30 7 ? * 2-6", "周一至周五 15:30 北京时间"},
		{"0 30 7 ? * MON-FRI", "周一至周五 15:30 北京时间"},
		// UTC Mon-Fri 21:15 crosses midnight into Beijing Tue-Sat 05:15
		{"0 15 21 ? * 2-6", "周二至周六 05:15 北京时间"},
		// UTC Sun-Thu 18:00 crosses midnight into Beijing Mon-Fri 02:00
		{"0 0 18 ? * 1-5", "周一至周五 02:00 北京时间"},
		// Split-day hour list with weekday constraint
		{"0 50 7,21 ? * 2-6", "周一至周五 15:50；周二至周六 05:50 北京时间"},
		// All 7 days -> 每天
		{"0 0 1 ? * 1-7", "每天 09:00 北京时间"},
		// Weekend list & wrap-around range
		{"0 0 1 ? * 1,7", "每周六、周日 09:00 北京时间"},
		{"0 0 1 ? * SAT-SUN", "每周六、周日 09:00 北京时间"},
		// Hour range + minute step
		{"0 0/30 9-16 * * ?", "每天 17:00-次日00:59 每 30 分钟（北京时间）"},
		{"0 0/15 * ? * 2-6", "周一至周五 每 15 分钟"},
	}
	for _, tc := range cases {
		if got := HumanizeCron(tc.expr); got != tc.want {
			t.Fatalf("HumanizeCron(%q) = %q, want %q", tc.expr, got, tc.want)
		}
	}
}
