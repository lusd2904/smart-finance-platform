package llm

import (
	"reflect"
	"testing"
)

func hasString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestExtractEntityAnchorsBilingualAndMarketSymbols(t *testing.T) {
	english := ExtractEntityAnchors("SEC 8-K $NVDA NVIDIA Q4 earnings")
	chinese := ExtractEntityAnchors("英伟达 Q4 财报业绩超预期 ($NVDA)")
	if !hasString(english, "US:NVDA") || !hasString(chinese, "US:NVDA") {
		t.Fatalf("NVDA anchor missing: english=%v chinese=%v", english, chinese)
	}
	if got := ExtractEntityAnchors("腾讯控股 0700.HK"); !hasString(got, "HK:0700") {
		t.Fatalf("HK anchor missing: %v", got)
	}
	if got := ExtractEntityAnchors("贵州茅台 600519.SH"); !hasString(got, "CN:600519") {
		t.Fatalf("CN anchor missing: %v", got)
	}
	if got := ExtractEntityAnchors("NVIDIA NVIDIA $NVDA"); !reflect.DeepEqual(got, []string{"US:NVDA"}) {
		t.Fatalf("expected sorted unique anchors, got %v", got)
	}
	if got := ExtractEntityAnchors("SEC 8-K Q4 earnings report for the market"); len(got) != 0 {
		t.Fatalf("ordinary english words must not become anchors, got %v", got)
	}
}

func TestEntityAnchorDirectoryNormalizesAndMatchesBilingualNames(t *testing.T) {
	dir := NewEntityAnchorDirectory([]DirectoryInstrument{
		{Market: "CN", Symbol: "600036.SH", Name: "招商银行股份有限公司"},
		{Market: "CN", Symbol: "600036.SH", Name: "China Merchants Bank"},
		{Market: "US", Symbol: "JD", Name: "JD.com, Inc."},
		{Market: "US", Symbol: "JD", Name: "京东"},
		{Market: "HK", Symbol: "00700", Name: "腾讯控股"},
		{Market: "HK", Symbol: "12345", Name: "Example Holdings Ltd."},
		{Market: "CN", Symbol: "000001", Name: "中国科技集团"},
	})
	for text, want := range map[string]string{
		"招商银行公布年度报告":                            "CN:600036",
		"China Merchants Bank reports earnings": "CN:600036",
		"JD.com announced results":              "US:JD",
		"京东 announced results":                  "US:JD",
		"腾讯控股公告":                                "HK:0700",
		"Example Holdings Ltd.":                 "HK:12345",
	} {
		if got := ExtractEntityAnchorsWithDir(text, dir); !hasString(got, want) {
			t.Errorf("%q anchors=%v; want %s", text, got, want)
		}
	}
	if got := ExtractEntityAnchorsWithDir("banking technology group", dir); len(got) != 0 {
		t.Fatalf("generic aliases must not match: %v", got)
	}
	if got := ExtractEntityAnchorsWithDir("NOTJD.companion", dir); hasString(got, "US:JD") {
		t.Fatalf("ASCII aliases require word boundaries: %v", got)
	}
	if got := ExtractEntityAnchorsWithDir("JD", dir); hasString(got, "US:JD") {
		t.Fatalf("short ASCII aliases must be ignored: %v", got)
	}
}

func TestExtractEventTopicTagsAlignsEnglishAndChinese(t *testing.T) {
	english := ExtractEventTopicTags("NVIDIA earnings beat; guidance raised")
	chinese := ExtractEventTopicTags("英伟达 Q4 财报业绩超预期，上调指引")
	for _, topic := range []string{"earnings_beat", "guidance_up"} {
		if !hasString(english, topic) || !hasString(chinese, topic) {
			t.Fatalf("topic %q not aligned: english=%v chinese=%v", topic, english, chinese)
		}
	}
}

func TestAdditionalEventTopicTagsAlignEnglishAndChinese(t *testing.T) {
	for _, tc := range []struct{ tag, english, chinese string }{
		{"insider_buy", "insider buying reported on Form 4", "高管增持"},
		{"insider_sell", "insider selling reported on Form 4", "高管减持"},
		{"rating_upgrade", "analyst upgrade and price target raised", "上调评级并上调目标价"},
		{"rating_downgrade", "analyst downgrade and price target cut", "下调评级并下调目标价"},
		{"guidance_down", "company cut guidance and lowered outlook", "公司下调指引并下调展望"},
		{"capital_raise", "company launches a private placement", "公司定向增发"},
		{"management_change", "CEO appointed after predecessor resigns", "新任董事长任命"},
		{"clinical_approval", "FDA approval after phase 3 clinical trial", "新药临床试验获批"},
		{"contract_order", "company wins a major order", "公司中标重大合同"},
	} {
		if !hasString(ExtractEventTopicTags(tc.english), tc.tag) || !hasString(ExtractEventTopicTags(tc.chinese), tc.tag) {
			t.Errorf("topic %s not aligned: EN=%v CN=%v", tc.tag, ExtractEventTopicTags(tc.english), ExtractEventTopicTags(tc.chinese))
		}
	}
}

func TestOpposingEventTopicTagsDoNotMerge(t *testing.T) {
	anchors := ExtractEntityAnchors("NVIDIA $NVDA")
	pairs := [][2]string{
		{"NVIDIA raised guidance for Q4", "NVIDIA cut guidance for Q4"},
		{"英伟达上调业绩指引", "英伟达下调业绩指引"},
		{"Analyst upgrade on NVDA with price target raised", "Analyst downgrade on NVDA with price target cut"},
		{"高管增持公司股份", "高管减持公司股份"},
		{"NVIDIA earnings beat expectations", "NVIDIA earnings miss expectations"},
	}
	for _, p := range pairs {
		ta := ExtractEventTopicTags(p[0])
		tb := ExtractEventTopicTags(p[1])
		if !HasOpposingTopicTags(ta, tb) {
			t.Fatalf("expected opposing topics for %q (%v) vs %q (%v)", p[0], ta, p[1], tb)
		}
		if score := CrossLingualClusterScore(anchors, ta, anchors, tb, 1); score != 0 {
			t.Fatalf("opposing topics must score 0, got %.2f for %v vs %v", score, ta, tb)
		}
	}
}

func TestCrossLingualClusterScoreRequiresSameEntityTopicAndWindow(t *testing.T) {
	englishAnchors := ExtractEntityAnchors("SEC 8-K $NVDA NVIDIA")
	englishTopics := ExtractEventTopicTags("NVIDIA earnings beat guidance raised")
	chineseAnchors := ExtractEntityAnchors("英伟达 Q4 财报业绩超预期上调指引 ($NVDA)")
	chineseTopics := ExtractEventTopicTags("英伟达 Q4 财报业绩超预期上调指引")
	if score := CrossLingualClusterScore(englishAnchors, englishTopics, chineseAnchors, chineseTopics, 2); score < 0.78 {
		t.Fatalf("same event score %.2f < 0.78", score)
	}
	regulatory := ExtractEventTopicTags("antitrust investigation into NVIDIA")
	if score := CrossLingualClusterScore(englishAnchors, englishTopics, chineseAnchors, regulatory, 1); score != 0 {
		t.Fatalf("different event topics must not match, got %.2f", score)
	}
	if score := CrossLingualClusterScore(englishAnchors, englishTopics, chineseAnchors, chineseTopics, 24.1); score != 0 {
		t.Fatalf("events outside 24h must not match, got %.2f", score)
	}
}
