package newscollect

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseSECEdgarHKEXCNInfo(t *testing.T) {
	secXML := `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry>
    <title>8-K - NVIDIA CORP (0001045810) (Filer)</title>
    <link href="https://www.sec.gov/Archives/edgar/data/1045810/0001.htm"/>
    <summary type="html">&lt;b&gt;Filed:&lt;/b&gt; 2026-12-06 Item 2.02 Results of Operations</summary>
    <id>urn:tag:sec.gov,2026:accession=0001</id>
    <updated>2026-12-06T08:00:00Z</updated>
  </entry>
</feed>`
	secItems := parseSECEdgarAtom([]byte(secXML), "8-K")
	if len(secItems) != 1 || secItems[0].Source != "sec_edgar" || !strings.HasPrefix(secItems[0].Title, "[SEC 8-K $NVDA]") {
		t.Fatalf("unexpected sec items: %+v", secItems)
	}
	if !strings.Contains(secItems[0].Content, "[8-K核心:业绩发布/Item 2.02]") {
		t.Fatalf("missing 8-K item classification: %s", secItems[0].Content)
	}
	if secItems[0].UniqHash != MakeHash("sec_edgar", "urn:tag:sec.gov,2026:accession=0001") {
		t.Fatalf("unexpected sec hash: %s", secItems[0].UniqHash)
	}

	hkexJSON := `{"result":"[{\"NEWS_ID\":10088,\"STOCK_CODE\":\"00700\",\"STOCK_NAME\":\"騰訊控股\",\"TITLE\":\"季度業績公告\",\"FILE_LINK\":\"/listedco/listconews/sehk/2026/a.pdf\",\"DATE_TIME\":\"06/12/2026 15:30\"}]"}`
	hkItems := parseHKEXFilings([]byte(hkexJSON))
	if len(hkItems) != 1 || hkItems[0].Source != "hkex" || !strings.Contains(hkItems[0].Title, "[HKEX 0700.HK 騰訊控股]") {
		t.Fatalf("unexpected hkex items: %+v", hkItems)
	}
	if hkItems[0].URL != "https://www1.hkexnews.hk/listedco/listconews/sehk/2026/a.pdf" {
		t.Fatalf("unexpected hkex url: %s", hkItems[0].URL)
	}

	cninfoJSON := `{"announcements":[{"announcementId":"cn9901","secCode":"000001","secName":"平安银行","announcementTitle":"关于业绩<em>预告</em>修正的公告","adjunctUrl":"finalpage/2026-12-06/123.PDF","announcementTime":1796544000000}]}`
	cnItems := parseCNInfoFilings([]byte(cninfoJSON))
	if len(cnItems) != 1 || cnItems[0].Source != "cninfo" || !strings.Contains(cnItems[0].Title, "[巨潮 000001.SZ 平安银行] 关于业绩预告修正的公告") {
		t.Fatalf("unexpected cninfo items: %+v", cnItems)
	}
	if cnItems[0].URL != "https://static.cninfo.com.cn/finalpage/2026-12-06/123.PDF" {
		t.Fatalf("unexpected cninfo url: %s", cnItems[0].URL)
	}
}

func TestCNInfoNorthboundCodeAndThreeMarketFetch(t *testing.T) {
	if got := formatCNCodeForTitle("920001"); got != "920001.BJ" {
		t.Fatalf("Beijing code: %s", got)
	}
	if got := formatCNCodeForTitle("900901"); got != "900901.SH" {
		t.Fatalf("Shanghai B share code: %s", got)
	}
	var mu sync.Mutex
	seen := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		column := r.Form.Get("column")
		mu.Lock()
		seen[column] = true
		mu.Unlock()
		_, _ = w.Write([]byte(`{"announcements":[{"announcementId":"` + column + `","secCode":"920001","announcementTitle":"重大合同公告"}]}`))
	}))
	defer srv.Close()
	client := &Client{HTTP: srv.Client(), Rewrite: func(string) string { return srv.URL }}
	items, err := client.fetchCNInfo(context.Background())
	if err != nil || len(items) != 3 || !strings.Contains(items[0].Title, "920001.BJ") {
		t.Fatalf("three market rows: len=%d err=%v items=%+v", len(items), err, items)
	}
	for _, column := range []string{"sse", "szse", "bj"} {
		if !seen[column] {
			t.Errorf("missing CNInfo market %s", column)
		}
	}
}

func TestSECUAIndexExtractionAndNegativeCIKCache(t *testing.T) {
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("User-Agent") != secUserAgent {
			t.Errorf("SEC UA = %q", r.Header.Get("User-Agent"))
		}
		switch r.URL.Path {
		case "/index":
			_, _ = w.Write([]byte(`<html><a href="doc.xml">XML</a></html>`))
		case "/doc.xml":
			_, _ = w.Write([]byte(`<ownershipDocument><transactionCode> S </transactionCode></ownershipDocument>`))
		}
	}))
	defer srv.Close()
	client := &Client{HTTP: srv.Client()}
	items := enrichSECItems(context.Background(), client, []Item{{Source: "sec_edgar", Title: "[SEC Form 4] filing", URL: srv.URL + "/index", Content: "[Form4:低信号例行交易] old"}})
	if len(items) != 1 || !strings.Contains(items[0].Content, "[Form4:公开市场减持]") || strings.Contains(items[0].Content, "低信号") || items[0].URL != srv.URL+"/doc.xml" {
		t.Fatalf("SEC index XML enrichment: %+v", items)
	}

	oldLoader, oldCache, oldExpiry := secCIKLoader, secCIKCache, secCIKExpiry
	defer func() { secCIKLoader, secCIKCache, secCIKExpiry = oldLoader, oldCache, oldExpiry }()
	secCIKLoader = func(context.Context, *Client) (map[string]string, error) { return nil, errors.New("offline") }
	secCIKCache, secCIKExpiry = nil, time.Time{}
	client.secCIKTickers(context.Background())
	if time.Until(secCIKExpiry) > 5*time.Minute || time.Until(secCIKExpiry) < 4*time.Minute {
		t.Fatalf("failed CIK lookup should cache for about 5 minutes: %v", time.Until(secCIKExpiry))
	}
}

func TestSECMappingInjectionAndItemFallback(t *testing.T) {
	secXML := "<feed><entry><title>8-K - Test Corp (0001234567) (Filer)</title><summary>Item 4.02 financial restatement</summary><id>x</id><updated>2026-12-06T08:00:00Z</updated></entry></feed>"
	items := parseSECEdgarAtomWithMap([]byte(secXML), "8-K", map[string]string{"0001234567": "TEST"})
	if len(items) != 1 || !strings.HasPrefix(items[0].Title, "[SEC 8-K $TEST]") {
		t.Fatalf("ticker injection failed: %+v", items)
	}
	if !strings.Contains(items[0].Content, "[8-K高危:财报重述/Item 4.02]") {
		t.Fatalf("item 4.02 classification failed: %s", items[0].Content)
	}
	failed := parseSECEdgarAtomWithMap([]byte("<feed><entry><title>8-K - Test Corp (0001234567)</title><summary>Item 2.02 results</summary><id>y</id></entry></feed>"), "8-K", nil)
	if len(failed) != 1 || !strings.Contains(failed[0].Content, "Item 2.02") {
		t.Fatalf("summary fallback failed: %+v", failed)
	}
}

func TestFetchSECEdgarUsesAllowedCount30(t *testing.T) {
	var mu sync.Mutex
	var gotQueries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/cgi-bin/browse-edgar" {
			_, _ = w.Write([]byte("<html></html>"))
			return
		}
		mu.Lock()
		gotQueries = append(gotQueries, r.URL.RawQuery)
		mu.Unlock()
		if r.URL.Query().Get("count") != "30" {
			http.Error(w, "Invalid count", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry>
    <title>8-K - Test Corp (0001045810) (Filer)</title>
    <link href="https://www.sec.gov/Archives/edgar/data/1045810/0002.htm"/>
    <summary type="html">Item 2.02 Results</summary>
    <id>urn:tag:sec.gov,2026:accession=0002</id>
    <updated>2026-12-24T12:00:00Z</updated>
  </entry>
</feed>`))
	}))
	defer srv.Close()

	oldLoader, oldCache, oldExpiry := secCIKLoader, secCIKCache, secCIKExpiry
	defer func() { secCIKLoader, secCIKCache, secCIKExpiry = oldLoader, oldCache, oldExpiry }()
	secCIKLoader = nil
	secCIKCache = map[string]string{"0001045810": "NVDA"}
	secCIKExpiry = time.Now().Add(time.Hour)

	client := &Client{
		HTTP: srv.Client(),
		Rewrite: func(raw string) string {
			u := strings.Replace(raw, "https://www.sec.gov", srv.URL, 1)
			return u
		},
	}
	items, err := client.fetchSECEdgar(context.Background())
	if err != nil {
		t.Fatalf("fetchSECEdgar returned error: %v", err)
	}
	if len(items) == 0 {
		t.Fatal("expected parsed SEC items, got 0")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(gotQueries) != 2 {
		t.Fatalf("expected 2 SEC feed requests (8-K & 4), got %d: %v", len(gotQueries), gotQueries)
	}
	for _, q := range gotQueries {
		if !strings.Contains(q, "count=30") || strings.Contains(q, "count=25") {
			t.Fatalf("expected count=30 and not count=25 in query, got %q", q)
		}
	}
}

func TestForm4Classification(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"Transaction Code P", "[Form4:公开市场增持]"},
		{"Transaction Code S", "[Form4:公开市场减持]"},
		{"10b5-1 trading plan Transaction Code S", "[Form4:10b5-1计划]"},
		{"Transaction Code M", "[Form4:常规行权/授予]"},
	} {
		if got := classifyForm4(tc.in); got != tc.want {
			t.Errorf("%q => %q, want %q", tc.in, got, tc.want)
		}
	}
	if got := classifyForm4XML([]byte("<ownership><transactionCode>P</transactionCode></ownership>")); !strings.HasPrefix(got, "[Form4:公开市场增持]") {
		t.Fatalf("xml P classification: %s", got)
	}
}

func TestForm4StructuredXMLMarker(t *testing.T) {
	body := []byte("<ownershipDocument><reportingOwner><reportingOwnerId><rptOwnerName>Jane Doe</rptOwnerName></reportingOwnerId><reportingOwnerRelationship><officerTitle>Chief Financial Officer</officerTitle></reportingOwnerRelationship></reportingOwner><nonDerivativeTransaction><transactionCoding><transactionCode>P</transactionCode></transactionCoding><transactionAmounts><transactionShares><value>1250</value></transactionShares><transactionPricePerShare><value>42.50</value></transactionPricePerShare></transactionAmounts></nonDerivativeTransaction></ownershipDocument>")
	got := classifyForm4XML(body)
	for _, want := range []string{"[Form4:公开市场增持]", "[Form4:P shares=1250 usd=53125.00 insider=Jane_Doe_(Chief_Financial_Officer)]"} {
		if !strings.Contains(got, want) {
			t.Fatalf("structured marker missing %q: %s", want, got)
		}
	}
	withoutOptionalFields := classifyForm4XML([]byte("<ownershipDocument><nonDerivativeTransaction><transactionCoding><transactionCode>S</transactionCode></transactionCoding><transactionAmounts><transactionShares><value>10</value></transactionShares></transactionAmounts></nonDerivativeTransaction></ownershipDocument>"))
	if !strings.Contains(withoutOptionalFields, "[Form4:S shares=10]") || strings.Contains(withoutOptionalFields, "usd=") || strings.Contains(withoutOptionalFields, "insider=") {
		t.Fatalf("missing price/name should be omitted safely: %s", withoutOptionalFields)
	}
}

func TestOfficialWeakTitleClassification(t *testing.T) {
	hkJSON := "{\"result\":\"[{\\\"NEWS_ID\\\":1,\\\"STOCK_CODE\\\":\\\"00700\\\",\\\"TITLE\\\":\\\"翌日披露報表\\\",\\\"LONG_TEXT\\\":\\\"回购\\\",\\\"SHORT_TEXT\\\":\\\"买入\\\"}]\"}"
	hk := parseHKEXFilings([]byte(hkJSON))
	if len(hk) != 1 || !strings.Contains(hk[0].Content, "HKEX弱标题") || !strings.Contains(hk[0].Content, "摘要") {
		t.Fatalf("hkex weak title: %+v", hk)
	}
	cnJSON := "{\"announcements\":[{\"announcementId\":\"1\",\"secCode\":\"000001\",\"announcementTitle\":\"翌日披露报表\",\"announcementTypeName\":\"回购公告\",\"adjunctTypeName\":\"PDF\"}]}"
	cn := parseCNInfoFilings([]byte(cnJSON))
	if len(cn) != 1 || !strings.Contains(cn[0].Content, "巨潮弱标题") || !strings.Contains(cn[0].Content, "类型") {
		t.Fatalf("cninfo weak title: %+v", cn)
	}
}

func TestCollectFilingsViaRewriteServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "sec"):
			_, _ = w.Write([]byte(`<feed><entry><title>8-K - APPLE INC</title><id>sec-id-1</id><updated>2026-12-06T08:00:00Z</updated></entry></feed>`))
		case strings.Contains(r.URL.Path, "hkex"):
			_, _ = w.Write([]byte(`{"result":"[{\"NEWS_ID\":22,\"STOCK_CODE\":\"09988\",\"STOCK_NAME\":\"阿里巴巴\",\"TITLE\":\"回购报告\"}]"}`))
		default:
			_, _ = w.Write([]byte(`{"announcements":[{"announcementId":"cn1","secCode":"600519","secName":"贵州茅台","announcementTitle":"季度报告","adjunctUrl":"a.pdf","announcementTime":1796544000000}]}`))
		}
	}))
	defer srv.Close()

	cli := &Client{
		HTTP: srv.Client(),
		Rewrite: func(canonical string) string {
			switch {
			case strings.Contains(canonical, "sec.gov"):
				return srv.URL + "/sec"
			case strings.Contains(canonical, "hkexnews"):
				return srv.URL + "/hkex"
			default:
				return srv.URL + "/cninfo"
			}
		},
	}
	items, reports := Collect(context.Background(), cli, FilingSources)
	if len(reports) != 3 {
		t.Fatalf("expected 3 reports, got %+v", reports)
	}
	if len(items) < 3 {
		t.Fatalf("expected >= 3 collected filing items, got %d (%+v)", len(items), items)
	}
}

func TestParseSECEdgarISO88591FeedAndFiledDateFallback(t *testing.T) {
	// Production SEC EDGAR browse-edgar Atom feeds declare ISO-8859-1 encoding
	// and -05:00 timezone offsets; verify xml.Decoder decodes them without failing.
	secISOXML := `<?xml version="1.0" encoding="ISO-8859-1" ?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <entry>
    <title>8-K - IONIS PHARMACEUTICALS INC (0001045810) (Filer)</title>
    <link rel="alternate" type="text/html" href="https://www.sec.gov/Archives/edgar/data/1045810/0001-index.htm"/>
    <summary type="html">&lt;b&gt;Filed:&lt;/b&gt; 2026-12-23 &lt;br&gt;Item 1.01: Entry into a Material Definitive Agreement</summary>
    <updated>2026-12-23T17:27:01-05:00</updated>
    <id>urn:tag:sec.gov,2008:accession-number=0001</id>
  </entry>
  <entry>
    <title>8-K - NO UPDATED CORP (0000320193) (Filer)</title>
    <link rel="alternate" type="text/html" href="https://www.sec.gov/Archives/edgar/data/320193/0002-index.htm"/>
    <summary type="html">&lt;b&gt;Filed:&lt;/b&gt; 2026-12-23 Item 2.02 Results</summary>
    <id>urn:tag:sec.gov,2008:accession-number=0002</id>
  </entry>
</feed>`
	items := parseSECEdgarAtom([]byte(secISOXML), "8-K")
	if len(items) != 2 {
		t.Fatalf("expected 2 parsed ISO-8859-1 SEC items, got %d (%+v)", len(items), items)
	}
	if items[0].PubTime.IsZero() {
		t.Fatalf("expected non-zero PubTime for -05:00 timestamp: %+v", items[0])
	}
	if items[1].PubTime.IsZero() {
		t.Fatalf("expected Filed: YYYY-MM-DD fallback PubTime when <updated> is empty: %+v", items[1])
	}
}
