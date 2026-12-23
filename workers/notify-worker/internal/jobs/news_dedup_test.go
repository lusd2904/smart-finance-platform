package jobs

import (
	"encoding/json"
	"math"
	"testing"
	"unicode/utf8"

	factor "github.com/lusd2904/smart-finance-platform/services/quantfactor"
)

func TestNewsDedupKey(t *testing.T) {
	a := newsDedupKey("【财联社】美联储宣布维持利率不变，符合市场预期")
	b := newsDedupKey("美联储宣布维持利率不变, 符合市场预期!")
	if a == "" || a != b {
		t.Fatalf("%q vs %q", a, b)
	}
	c := newsDedupKey("[快讯]【独家】财联社11月20日电，美联储宣布维持利率不变，符合市场预期")
	if c != a {
		t.Fatalf("multi-layer bracket & wire header failed: got %q want %q", c, a)
	}
	if newsDedupKey("短") != "" {
		t.Fatal("short title should not dedup")
	}
}

func TestNewsDedupKeyStripsWireShellsAndTrackingURLs(t *testing.T) {
	plain := "美联储宣布维持基准利率不变并称通胀继续回落"
	wrapped := "[Reuters]【快讯】【财联社10月2日电】" + plain + " （来源：财联社）"
	if got, want := newsDedupKey(wrapped), newsDedupKey(plain); got == "" || got != want {
		t.Fatalf("wire shell normalization failed: got %q want %q", got, want)
	}
	if got := newsDedupKey(plain + " (完)"); got != newsDedupKey(plain) {
		t.Fatalf("completion suffix was not stripped: %q", got)
	}
	trackedURL := "https://example.com/news/?utm_source=wire&spm=feed&from=app#top"
	if got, want := normalizeTitleURLs(trackedURL), normalizeTitleURLs("https://example.com/news/"); got != want {
		t.Fatalf("tracking URL normalization failed: got %q want %q", got, want)
	}
}

func TestTitleDeduperNearDuplicateAndShortTitles(t *testing.T) {
	d := newTitleDeduper()
	t1 := "【财联社】美联储宣布维持基准利率在当前水平不变符合市场预期"
	t2 := "华尔街见闻讯：美联储宣布维持基准利率在当前水平不变符合预期"
	t3 := "英伟达发布下一代人工智能算力芯片引发科技股全面上涨"
	if d.SeenOrAdd(t1) {
		t.Fatal("first title should not be marked seen")
	}
	if !d.SeenOrAdd(t2) {
		t.Fatal("near-duplicate title (2-gram Jaccard >= 0.72) should be deduplicated")
	}
	if d.SeenOrAdd(t3) {
		t.Fatal("unrelated title should not be deduplicated")
	}
	// Short titles (newsDedupKey == "") must never be dropped even if repeated
	if d.SeenOrAdd("快讯") || d.SeenOrAdd("短评") || d.SeenOrAdd("快讯") {
		t.Fatal("short titles must never be dropped by deduper")
	}
	// Opposing directional headlines must never deduplicate each other
	if d.SeenOrAdd("高盛宣布上调苹果公司目标价并维持买入评级") {
		t.Fatal("first upgrade headline must not be seen")
	}
	if d.SeenOrAdd("高盛宣布下调苹果公司目标价并下调至卖出评级") {
		t.Fatal("opposing downgrade headline must not be deduplicated against upgrade headline")
	}
}

func TestPickTiering(t *testing.T) {
	var rows []map[string]interface{}
	for i := 0; i < 10; i++ {
		rows = append(rows, map[string]interface{}{"pickScore": float64(58 + i), "recommendation": "关注", "source": "rule"})
	}
	rows[3]["recommendation"] = "回避"
	applyPickTiering(rows, 62.0)
	if rows[9]["recommendation"] != "买入" || rows[0]["recommendation"] != "观望" || rows[3]["recommendation"] != "回避" || rows[5]["recommendation"] != "关注" {
		t.Fatalf("%v", rows)
	}
}

func TestPickTieringWeakMarketZeroBuy(t *testing.T) {
	var rows []map[string]interface{}
	for i := 0; i < 10; i++ {
		rows = append(rows, map[string]interface{}{"pickScore": float64(50 + i), "recommendation": "观望", "source": "rule"})
	}
	applyPickTiering(rows, 62.0)
	for i, r := range rows {
		if r["recommendation"] == "买入" {
			t.Fatalf("row %d (score %v) must not be forced to 买入 below buyTh", i, r["pickScore"])
		}
	}
}

func TestPickTieringPreservesAIWatchAndAvoid(t *testing.T) {
	rows := []map[string]interface{}{
		{"pickScore": 85.0, "recommendation": "观望", "stance": "中性", "source": "ai", "operationAdvice": "等待回调"},
		{"pickScore": 82.0, "recommendation": "回避", "stance": "偏空", "source": "ai", "operationAdvice": "规避"},
		{"pickScore": 70.0, "recommendation": "关注", "stance": "偏多", "source": "rule"},
	}
	applyPickTiering(rows, 62.0)
	if rows[0]["recommendation"] != "观望" || rows[0]["operationAdvice"] != "等待回调" {
		t.Fatalf("AI 观望 was overwritten: %+v", rows[0])
	}
	if rows[1]["recommendation"] != "回避" {
		t.Fatalf("AI 回避 was overwritten: %+v", rows[1])
	}
	if rows[2]["recommendation"] != "买入" {
		t.Fatalf("rule candidate >= buyTh should be 买入, got %+v", rows[2])
	}
}

func TestWithSnapshotBarVolumeExtrapolation(t *testing.T) {
	hist := []factor.Bar{{Date: "2026-11-19", Open: 100, High: 102, Low: 99, Close: 101, Volume: 1000}}
	snap := snapRow{Symbol: "AAPL", Last: 103, Prev: 101, Volume: 500}

	// Intraday at 25% progress -> effProgress = max(0.18, 0.25^0.72) ≈ 0.36856
	out := withSnapshotBar(hist, "2026-11-20", snap, 25.0)
	if len(out) != 2 {
		t.Fatalf("expected appended bar, got %d", len(out))
	}
	wantEff := math.Max(0.18, math.Pow(0.25, 0.72))
	if math.Abs(out[1].Volume-500/wantEff) > 1e-6 {
		t.Fatalf("got extrapolated vol %v, want %v", out[1].Volume, 500/wantEff)
	}

	// Very early session (1% progress) clamped at 0.18
	outEarly := withSnapshotBar(hist, "2026-11-20", snap, 1.0)
	if math.Abs(outEarly[1].Volume-500/0.18) > 1e-6 {
		t.Fatalf("got clamped vol %v, want %v", outEarly[1].Volume, 500/0.18)
	}

	// When today's bar is already stored, snapshot must not overwrite or extrapolate
	withToday := append(append([]factor.Bar{}, hist...), factor.Bar{Date: "2026-11-20", Close: 102, Volume: 900})
	outExisting := withSnapshotBar(withToday, "2026-11-20", snap, 25.0)
	if len(outExisting) != 2 || outExisting[1].Volume != 900 {
		t.Fatalf("existing daily bar should not be replaced: %+v", outExisting)
	}

	// At progress 0 or 100, volume is kept raw
	out100 := withSnapshotBar(hist, "2026-11-20", snap, 100.0)
	if out100[1].Volume != 500 {
		t.Fatalf("progress 100 should not extrapolate: %v", out100[1].Volume)
	}
}

func TestDumpJSONValidUTF8AndJSON(t *testing.T) {
	payload := map[string]interface{}{
		"title":   "美股科技板块大涨，美联储纪要偏鸽派，市场风险偏好显著回升",
		"summary": "中文测试内容重复测试中文测试内容重复测试中文测试内容重复测试中文测试内容重复测试",
		"score":   88,
	}
	for _, lim := range []int{25, 45, 80, 120} {
		out := dumpJSON(payload, lim)
		if len(out) > lim {
			t.Fatalf("limit %d exceeded: len=%d out=%s", lim, len(out), out)
		}
		if !utf8.ValidString(out) {
			t.Fatalf("limit %d produced invalid UTF-8: %q", lim, out)
		}
		if !json.Valid([]byte(out)) {
			t.Fatalf("limit %d produced invalid JSON: %q", lim, out)
		}
	}
}

func TestMarketBenchmarksUseIndices(t *testing.T) {
	if marketBenchmarks["HK"][0].Symbol != "^HSI" {
		t.Fatalf("HK benchmark must be ^HSI, got %+v", marketBenchmarks["HK"])
	}
	if marketBenchmarks["CN"][0].Symbol != "000001.SH" {
		t.Fatalf("CN benchmark must be 000001.SH, got %+v", marketBenchmarks["CN"])
	}
	if resolveSymbolSentiment100(map[string]float64{"AAPL": 40}, "MSFT") != 50.0 {
		t.Fatal("uncovered symbol sentiment should default to neutral 50.0")
	}
	if resolveSymbolSentiment100(map[string]float64{"AAPL": 40}, "AAPL") != 70.0 {
		t.Fatal("covered symbol sentiment should normalize (-100..100 -> 0..100)")
	}
}
