package jobs

import (
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/workers/notify-worker/internal/llm"
)

func TestPhase4HeaderAndDirectionAwareDedup(t *testing.T) {
	companyTitle := "【苹果公司】发布季度业绩"
	if got := stripTitleHeaders(companyTitle); got != companyTitle {
		t.Fatalf("company name header was removed: %q", got)
	}
	d := newTitleDeduper()
	if d.SeenOrAdd("【财联社】某公司营收增长20%") {
		t.Fatal("first headline matched")
	}
	if d.SeenOrAdd("某公司营收下滑20%") {
		t.Fatal("opposite direction was deduplicated")
	}
	if d.SeenOrAdd("某公司营收增长30%") {
		t.Fatal("different key number was deduplicated")
	}
}

func TestPhase4ClusterFeatureSymmetry(t *testing.T) {
	title, content := "公司发布财报", "营收增长超预期"
	if clusterP4FeatureText(title, content) != title+" "+title+" "+content {
		t.Fatal("feature text should weight the title twice with the same content on every load path")
	}
}

func TestPhase4RumorStatesAndSocialHighRiskGate(t *testing.T) {
	row := unanalyzedNews{Source: "wallstreetcn", Title: "公司传闻不实，官方澄清"}
	c := &activeEventCluster{NewsCount: 3, SourceCount: 2, FirstSeen: time.Now().Add(-time.Hour), LastSeen: time.Now()}
	verification, stage, burst := sentP4States(c, row)
	if verification != "refuted" || stage != "fermenting" || burst <= 0 {
		t.Fatalf("unexpected state tuple %s/%s/%v", verification, stage, burst)
	}
	impact := llm.ABSAEntityImpact{Salience: "primary", Sentiment: -0.9}
	q := queuedABSA{Source: "x_monitor", SourceCount: 1}
	if sentP4HighRiskAllowed(q, impact, "regulatory_probe", -1.5) {
		t.Fatal("single source social post must not trigger high risk")
	}
}
