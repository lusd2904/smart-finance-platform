package newscollect

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
	if len(secItems) != 1 || secItems[0].Source != "sec_edgar" || !strings.HasPrefix(secItems[0].Title, "[SEC 8-K]") {
		t.Fatalf("unexpected sec items: %+v", secItems)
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
