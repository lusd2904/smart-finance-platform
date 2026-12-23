package llm

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSimHashAndSparseSimilarity(t *testing.T) {
	t1 := "[wallstreetcn] 英伟达宣布推出新一代 Blackwell GPU 芯片，台积电独家代工"
	t2 := "【财联社】英伟达发布新一代 Blackwell GPU，台积电承担全部晶圆代工制造"
	t3 := "贵州茅台发布三季度财务报告，现金分红比例维持高位"

	fp1 := ComputeSimHash64(t1)
	fp2 := ComputeSimHash64(t2)
	fp3 := ComputeSimHash64(t3)

	v1 := SparseNgramVector(t1)
	v2 := SparseNgramVector(t2)
	v3 := SparseNgramVector(t3)

	simSame := CosineSimSparse(v1, v2)
	simDiff := CosineSimSparse(v1, v3)
	if simSame <= simDiff || simSame < 0.35 {
		t.Fatalf("expected same-event similarity (%v) >> diff (%v)", simSame, simDiff)
	}
	if HammingDistance64(fp1, fp2) > HammingDistance64(fp1, fp3) {
		t.Fatalf("expected smaller hamming dist for same event: %d vs %d", HammingDistance64(fp1, fp2), HammingDistance64(fp1, fp3))
	}
}

func TestEmbedOpenAICompatible(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/embeddings") {
			t.Fatalf("unexpected embed path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"index":1,"embedding":[0,1]},{"index":0,"embedding":[1,0]}]}`))
	}))
	defer srv.Close()

	cli := &Client{http: srv.Client()}
	vecs, err := cli.Embed(context.Background(), srv.URL+"/v1", "k", "text-embedding-3-small", []string{"a", "b"})
	if err != nil {
		t.Fatalf("Embed failed: %v", err)
	}
	if len(vecs) != 2 || vecs[0][0] != 1 || vecs[1][1] != 1 {
		t.Fatalf("unexpected embedding order: %+v", vecs)
	}
	if math.Abs(CosineSimFloat32(vecs[0], vecs[1])) > 1e-6 {
		t.Fatalf("orthogonal embeddings should have cos=0")
	}
}

func TestAnalyzeEventClusterABSAAndFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		payload := map[string]interface{}{
			"choices": []map[string]interface{}{
				{
					"finish_reason": "stop",
					"message": map[string]string{
						"content": `<think>reasoning</think>{"event_type":"regulatory_probe","novelty":1.2,"surprise":-3.0,"sentiment":-0.9,"summary":"证监会立案调查","entity_impacts":[{"symbol":"600519.SH","market":"CN","role":"direct","sentiment":-0.85,"summary":"遭立案"},{"symbol":"000858.SZ","market":"CN","role":"competitor","sentiment":0.3,"summary":"同行或受益"}]}`,
					},
				},
			},
		}
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer srv.Close()

	cli := &Client{http: srv.Client()}
	resp := cli.AnalyzeEventClusterABSA(context.Background(), srv.URL, "k", "grok-4.7", ABSAClusterInput{
		ClusterID: 1, SourceCount: 2, NewsCount: 3, Sources: []string{"cninfo", "sina"},
		CascadePerHour: 1.5, RepSource: "cninfo", RepTitle: "[巨潮 600519.SH 贵州茅台] 立案调查公告", PubTime: "2026-12-06 15:00",
	}, 0.2)
	if !resp.OK || resp.Result == nil {
		t.Fatalf("ABSA failed: %+v", resp)
	}
	if resp.Result.EventType != "regulatory_probe" || resp.Result.Novelty != 1.0 || resp.Result.Surprise != -2.0 {
		t.Fatalf("unexpected normalized ABSA fields: %+v", resp.Result)
	}
	if len(resp.Result.EntityImpacts) != 2 || !IsHighRiskImpact(resp.Result.EventType, resp.Result.Sentiment, resp.Result.Surprise) {
		t.Fatalf("expected 2 entity impacts and high risk flag: %+v", resp.Result)
	}

	fb := FallbackEventABSA("hkex", "[HKEX 0700.HK 腾讯控股] 盈利预警公告：预计利润大幅不及预期", "")
	if fb.EventType != "earnings_miss" || len(fb.EntityImpacts) != 1 || fb.EntityImpacts[0].Symbol != "0700.HK" {
		t.Fatalf("unexpected fallback ABSA: %+v", fb)
	}
	if HalfLifeHoursForEventType("rumor") >= HalfLifeHoursForEventType("earnings_beat") {
		t.Fatal("rumor half-life must be much shorter than earnings_beat PEAD")
	}
}

func TestABSAEntityMarketAndCanonicalSymbols(t *testing.T) {
	if got := inferMarketFromSymbol("NVDA"); got != "" {
		t.Fatalf("market without suffix must remain unknown, got %q", got)
	}
	if got := CanonicalizeSymbol("00700.HK", "HK"); got != "0700" {
		t.Fatalf("HK leading zeros not normalized: %q", got)
	}
	if got := CanonicalizeSymbol("600519.SH", "CN"); got != "600519" {
		t.Fatalf("CN suffix not normalized: %q", got)
	}
	if got := CanonicalizeSymbol("BABA.US", "US"); got != "BABA" {
		t.Fatalf("US suffix not normalized: %q", got)
	}
	out := normalizeABSAResult(&ABSAResult{EntityImpacts: []ABSAEntityImpact{
		{Symbol: "0700.HK", Market: "HK", Role: "direct"},
		{Symbol: "0700", Market: "HK", Role: "direct"},
		{Symbol: "0700", Market: "US", Role: "direct"},
	}})
	if len(out.EntityImpacts) != 2 {
		t.Fatalf("dedup key must include market and canonical symbol: %+v", out.EntityImpacts)
	}
}

func TestABSAExplicitInvalidMarketRemainsVisibleForRejection(t *testing.T) {
	out := normalizeABSAResult(&ABSAResult{EntityImpacts: []ABSAEntityImpact{{Symbol: "NVDA", Market: "HKEX", Role: "direct"}}})
	if len(out.EntityImpacts) != 1 || out.EntityImpacts[0].Market != "HKEX" {
		t.Fatalf("invalid explicit market must reach catalog validation for rejection: %+v", out.EntityImpacts)
	}
}

func TestBJCodeRegexRequiresExplicitBJSuffix(t *testing.T) {
	bareNums := extractFallbackEntities("eastmoney", "合同金额 450000 万元，采购 830799 件设备，编号 920001", "")
	if len(bareNums) != 0 {
		t.Fatalf("bare 5-6 digit numbers without .BJ suffix must not match BJ codes: %+v", bareNums)
	}
	explicit := extractFallbackEntities("eastmoney", "北交所公司 830799.BJ 与 920001.BJ 发布业绩快报", "")
	if len(explicit) != 2 || explicit[0].Symbol != "830799.BJ" || explicit[0].Market != "CN" || explicit[1].Symbol != "920001.BJ" || explicit[1].Market != "CN" {
		t.Fatalf("explicit .BJ codes must match: %+v", explicit)
	}
}
