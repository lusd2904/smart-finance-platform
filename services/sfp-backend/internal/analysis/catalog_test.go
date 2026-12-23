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
