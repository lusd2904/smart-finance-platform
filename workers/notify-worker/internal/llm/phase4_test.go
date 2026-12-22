package llm

import (
	"strings"
	"testing"
)

func TestPhase4AnchorAutomatonAndAmbiguity(t *testing.T) {
	dir := NewEntityAnchorDirectory([]DirectoryInstrument{{Market: "CN", Symbol: "600000.SH", Name: "苹果公司"}, {Market: "CN", Symbol: "600001.SH", Name: "小米集团"}, {Market: "US", Symbol: "AMD", Name: "Advanced Micro Devices, Inc."}})
	if got := ExtractEntityAnchorsWithDir("今天吃苹果很好", dir); strings.Contains(strings.Join(got, ","), "600000") {
		t.Fatalf("ambiguous everyday word matched a company: %v", got)
	}
	got := ExtractEntityAnchorsWithDir("苹果公司发布公告，AMD业绩超预期", dir)
	joined := strings.Join(got, ",")
	if !strings.Contains(joined, "CN:600000") || !strings.Contains(joined, "US:AMD") {
		t.Fatalf("expected directory and US ticker anchors, got %v", got)
	}
	if got := ExtractEntityAnchors("9988 broke"); strings.Contains(strings.Join(got, ","), "9988") {
		t.Fatalf("bare 9988 must not create an anchor: %v", got)
	}
}

func TestPhase4ABSAExplicitZeroNoveltyAndSeparateSummary(t *testing.T) {
	parsed, err := parseABSAJSON(`{"event_type":"general","novelty":0,"entity_impacts":[{"symbol":"AMD","market":"US","salience":"incidental","confidence":1.4}]}`)
	if err != nil || parsed.Novelty != 0 || parsed.EntityImpacts[0].Confidence != 1 || parsed.EntityImpacts[0].Salience != "incidental" {
		t.Fatalf("explicit zero or impact fields lost: %+v %v", parsed, err)
	}
	prompt := buildABSAUserPrompt(ABSAClusterInput{RepContent: strings.Repeat("正文", 600), MultiSourceSummary: strings.Repeat("摘要", 600)})
	if !strings.Contains(prompt, "多源摘要：") || !strings.Contains(prompt, "正文：") {
		t.Fatal("prompt must keep body and multisource summary in separate sections")
	}
}
