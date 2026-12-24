package guides

import (
	"strings"
	"testing"
)

func TestAllGuidesUpdatedAndClean(t *testing.T) {
	forbidden := []string{
		"docs/sentiment-widget-api.md",
		"全部股票",
		"AI配置",
		"系统监控",
		"niangao",
		"Grok 4.6",
		"grok-4.6",
	}
	requiredByMod := map[string][]string{
		"market":    {"deepseek-v4.1-flash", "146–153", "系统管理 → AI模型", "北京时间"},
		"trade":     {"/trade/exec/terminal", "交易执行", "账户与风控", "策略执行", "回测与通知", "量化研究"},
		"sentiment": {"SEC公告", "港交所披露易", "巨潮资讯", "财联社", "48h 语义事件簇", "突发个股热度", "舆情-大盘相关性验证", "近期评级变动"},
		"ai":        {"deepseek-v4.1-flash", "系统管理 → AI模型", "交易 → 回测与通知 → 飞书推送"},
		"analysis":  {"146–153", "北京时间", "看板行情缓存预热", "Bark"},
	}

	for mod, reqs := range requiredByMod {
		doc, err := Load(mod)
		if err != nil {
			t.Fatalf("Load(%q) failed: %v", mod, err)
		}
		md := doc["markdown"]
		for _, bad := range forbidden {
			if strings.Contains(md, bad) {
				t.Fatalf("guide %q still contains obsolete text %q", mod, bad)
			}
		}
		for _, want := range reqs {
			if !strings.Contains(md, want) {
				t.Fatalf("guide %q missing expected content %q", mod, want)
			}
		}
	}
}
