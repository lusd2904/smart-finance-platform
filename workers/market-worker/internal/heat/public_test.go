package heat

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/kline"
)

func TestParseTencentQuote(t *testing.T) {
	text := `v_sh000001="1~上证指数~000001~3200.12~3180.00~10~100~200~300~400~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~15:00:00~0~0.63~0~0~0~123~45000000~0";`
	q, err := ParseTencentQuote(text)
	if err != nil {
		t.Fatal(err)
	}
	last, _ := q["last"].(*float64)
	if last == nil || *last != 3200.12 {
		t.Fatalf("last=%v", q["last"])
	}
	chg, _ := q["change_pct"].(*float64)
	if chg == nil || *chg != 0.63 {
		t.Fatalf("change=%v", q["change_pct"])
	}
	turn, _ := q["turnover"].(*float64)
	// A-share parts[37] is in 万元 -> multiplied by 1e4 -> 4.5e11
	if turn == nil || *turn != 450000000000 {
		t.Fatalf("turnover=%v want 450000000000", q["turnover"])
	}

	// Small A-share stock must NOT fall back to parts[36] (volume)
	smallText := `v_sh600519="1~贵州茅台~600519~1500~1490~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~15:00:00~0~0.67~0~0~0~999~5000~0";`
	sq, err := ParseTencentQuote(smallText)
	if err != nil {
		t.Fatal(err)
	}
	if st := sq["turnover"].(*float64); st == nil || *st != 50000000 {
		t.Fatalf("small CN turnover=%v want 50000000 (not parts[36] 999)", st)
	}

	// Non-CN quote retains raw parts[37]
	usText := `v_usAAPL="200~Apple~AAPL~200~198~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~16:00:00~0~1.01~0~0~0~100~1234567~0";`
	uq, err := ParseTencentQuote(usText)
	if err != nil {
		t.Fatal(err)
	}
	if ut := uq["turnover"].(*float64); ut == nil || *ut != 1234567 {
		t.Fatalf("US turnover=%v want 1234567", ut)
	}
}

func TestFetchPublicUniverseReportsOnlySucceededSources(t *testing.T) {
	orig := getText
	defer func() { getText = orig }()
	getText = func(_ context.Context, rawURL string) (string, error) {
		switch {
		case strings.Contains(rawURL, "qt.gtimg.cn"):
			return "", errors.New("tencent timeout")
		case strings.Contains(rawURL, "ulist.np"):
			return `{"data":{"diff":[{"f3":0.5,"f6":100,"f14":"上证","f104":10,"f105":5,"f106":1}]}}`, nil
		case strings.Contains(rawURL, "clist/get"):
			return `{"data":{"diff":[{"f12":"600519","f14":"茅台","f2":1500,"f3":1.1,"f6":8e9,"f20":15e9}]}}`, nil
		default:
			return "", errors.New("sina timeout")
		}
	}
	_, extras := FetchPublicUniverse(context.Background(), "CN")
	joined := strings.Join(extras.Source, ",")
	if strings.Contains(joined, "tencent") || strings.Contains(joined, "sina") {
		t.Fatalf("failed sources must not be reported as succeeded: %v", extras.Source)
	}
	if !strings.Contains(joined, "eastmoney-index") || !strings.Contains(joined, "eastmoney-rank") {
		t.Fatalf("expected succeeded eastmoney sources, got %v", extras.Source)
	}
}

func TestParseTencentQuoteEmpty(t *testing.T) {
	q, err := ParseTencentQuote("v_sh000001=\"\";")
	if err != nil || len(q) != 0 {
		t.Fatalf("%v %#v", err, q)
	}
}

func TestExtractJSONP(t *testing.T) {
	raw, err := extractJSONP(`var xx=({"data":[{"symbol":"AAPL"}]});`)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"data":[{"symbol":"AAPL"}]}` {
		t.Fatalf("raw=%s", raw)
	}
}

func TestSinaUSRowAmountFallback(t *testing.T) {
	row := sinaUSRow(map[string]any{"symbol": "aapl", "cname": "苹果", "price": "10", "volume": "5", "chg": "1.2", "mktcap": "100"})
	if row.Symbol != "AAPL" {
		t.Fatalf("symbol=%s", row.Symbol)
	}
	if row.Turnover == nil || *row.Turnover != 50 {
		t.Fatalf("turnover=%v", row.Turnover)
	}
}

func TestCandidateFromEastmoneyAndDerived(t *testing.T) {
	c := candidateFromEastmoney(map[string]any{
		"f12": "000001", "f14": "平安", "f2": 10.0, "f3": 1.0, "f6": 1e9, "f20": 2e11,
		"f15": 10.5, "f16": 9.5, "f18": 10.0,
	})
	if c.ChangeAmount == nil || *c.ChangeAmount < 0.09 || *c.ChangeAmount > 0.11 {
		t.Fatalf("derived changeAmount=%v", c.ChangeAmount)
	}
	if c.Amplitude == nil || *c.Amplitude != 10 {
		t.Fatalf("derived amplitude=%v", c.Amplitude)
	}
}

func TestSinaUSRowParsesExtras(t *testing.T) {
	row := sinaUSRow(map[string]any{
		"symbol": "MSFT", "cname": "微软", "price": "100", "volume": "2",
		"chg": "2", "diff": "2", "pe": "28.5", "high": "102", "low": "98", "preclose": "98",
	})
	if row.ChangeAmount == nil || *row.ChangeAmount != 2 {
		t.Fatalf("changeAmount=%v", row.ChangeAmount)
	}
	if row.PE == nil || *row.PE != 28.5 {
		t.Fatalf("pe=%v", row.PE)
	}
	if row.Amplitude == nil || *row.Amplitude < 4.08 || *row.Amplitude > 4.09 {
		t.Fatalf("amplitude=%v", row.Amplitude)
	}
}

func TestFetchPublicUniverseUsesInjectedHTTP(t *testing.T) {
	orig := getText
	defer func() { getText = orig }()
	getText = func(_ context.Context, rawURL string) (string, error) {
		switch {
		case strings.Contains(rawURL, "qt.gtimg.cn"):
			return `v_sh000001="1~idx~000001~3200~3180~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~15:00:00~0~1.10~0~0~0~0~1000000000~0";`, nil
		case strings.Contains(rawURL, "ulist.np"):
			return `{"data":{"diff":[{"f3":1.2,"f6":2000000000,"f14":"上证","f104":2000,"f105":800,"f106":100}]}}`, nil
		case strings.Contains(rawURL, "clist/get"):
			return `{"data":{"diff":[{"f12":"600519","f14":"茅台","f2":1500,"f3":1.1,"f4":16.5,"f6":8000000000,"f7":2.4,"f8":0.85,"f9":22.1,"f10":1.6,"f20":15000000000,"f62":120000000}]}}`, nil
		case strings.Contains(rawURL, "getHQNodeData"):
			return `[{"code":"000001","name":"平安","mktcap":25000000000,"amount":9000000000,"changepercent":-0.5,"trade":10}]`, nil
		default:
			return `[]`, nil
		}
	}
	cands, extras := FetchPublicUniverse(context.Background(), "CN")
	if extras.IndexChange == nil || *extras.IndexChange != 1.2 {
		t.Fatalf("index=%v", extras.IndexChange)
	}
	if extras.Advance == nil || *extras.Advance != 2000 {
		t.Fatalf("advance=%v", extras.Advance)
	}
	found := false
	for _, c := range cands {
		if c.Symbol == "600519" {
			found = true
			if c.MarketCap == nil || *c.MarketCap != 15000000000 {
				t.Fatalf("cap=%v", c.MarketCap)
			}
			if c.ChangeAmount == nil || *c.ChangeAmount != 16.5 {
				t.Fatalf("changeAmount=%v", c.ChangeAmount)
			}
			if c.TurnoverRate == nil || *c.TurnoverRate != 0.85 {
				t.Fatalf("turnoverRate=%v", c.TurnoverRate)
			}
			if c.VolumeRatio == nil || *c.VolumeRatio != 1.6 {
				t.Fatalf("volumeRatio=%v", c.VolumeRatio)
			}
			if c.Amplitude == nil || *c.Amplitude != 2.4 {
				t.Fatalf("amplitude=%v", c.Amplitude)
			}
			if c.PE == nil || *c.PE != 22.1 {
				t.Fatalf("pe=%v", c.PE)
			}
			if c.MainNetInflow == nil || *c.MainNetInflow != 120000000 {
				t.Fatalf("mainNetInflow=%v", c.MainNetInflow)
			}
		}
	}
	if !found {
		t.Fatalf("candidates=%+v", cands)
	}
}

func TestUSHeatIndexMapsGSPCToUsINX(t *testing.T) {
	if got := usHeatIndexTencent(); got != "usINX" {
		t.Fatalf("usHeatIndexTencent=%q want usINX (^GSPC, not usGSPC)", got)
	}
	tencent, sina, ok := kline.VendorIndex("^GSPC", "US")
	if !ok || tencent != "usINX" || sina != ".INX" {
		t.Fatalf("VendorIndex(^GSPC,US)=(%q,%q,%v)", tencent, sina, ok)
	}
	tencent, sina, ok = kline.VendorIndex("^DJI", "US")
	if !ok || tencent != "usDJI" || sina != ".DJI" {
		t.Fatalf("VendorIndex(^DJI,US)=(%q,%q,%v)", tencent, sina, ok)
	}
	tencent, sina, ok = kline.VendorIndex("^IXIC", "US")
	if !ok || tencent != "usIXIC" || sina != ".IXIC" {
		t.Fatalf("VendorIndex(^IXIC,US)=(%q,%q,%v)", tencent, sina, ok)
	}
}

func TestIndexDailySymbolsUsesShanghaiCompositeSuffix(t *testing.T) {
	cn := IndexDailySymbols("CN")
	if !containsStr(cn, "000001.SH") {
		t.Fatalf("CN daily-bar fallback must use 000001.SH, got %v", cn)
	}
	if containsStr(cn, "000001") {
		t.Fatalf("CN daily-bar fallback must not use bare 000001 (bank): %v", cn)
	}
}

func containsStr(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func TestDailyBarChangePct(t *testing.T) {
	got := DailyBarChangePct(5050, 5000)
	if got == nil || *got != 1 {
		t.Fatalf("change=%v", got)
	}
	if DailyBarChangePct(0, 5000) != nil || DailyBarChangePct(5000, 0) != nil {
		t.Fatal("zero closes must be nil")
	}
}

func TestFetchUSIndexChangeUsesTencentINX(t *testing.T) {
	orig := getText
	defer func() { getText = orig }()
	sawINX := false
	getText = func(_ context.Context, rawURL string) (string, error) {
		switch {
		case strings.Contains(rawURL, "qt.gtimg.cn"):
			if !strings.Contains(rawURL, "usINX") {
				t.Fatalf("US heat must query usINX, got %s", rawURL)
			}
			sawINX = true
			return `v_usINX="1~标普500~INX~5050~5000~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~15:00:00~0~1.00~0~0~0~0~1000000000~0";`, nil
		case strings.Contains(rawURL, "ulist.np"):
			return `{"data":{"diff":[]}}`, nil
		case strings.Contains(rawURL, "clist/get"):
			return `{"data":{"diff":[{"f12":"AAPL","f14":"苹果","f2":100,"f3":1.1,"f6":8000000000,"f20":2500000000000}]}}`, nil
		default:
			return `[]`, nil
		}
	}
	_, extras := FetchPublicUniverse(context.Background(), "US")
	if !sawINX {
		t.Fatal("expected Tencent usINX quote")
	}
	if extras.IndexChange == nil || *extras.IndexChange != 1 {
		t.Fatalf("index=%v want 1.00 from usINX daily change", extras.IndexChange)
	}
}

func TestFetchEastmoneyIndexRetries502AndFallsBackToBackupHost(t *testing.T) {
	origGet := getText
	origDelay := quoteRetryDelay
	defer func() {
		getText = origGet
		quoteRetryDelay = origDelay
	}()
	quoteRetryDelay = 0

	var seenHosts []string
	getText = func(_ context.Context, rawURL string) (string, error) {
		switch {
		case strings.Contains(rawURL, "push2.eastmoney.com"):
			seenHosts = append(seenHosts, "push2.eastmoney.com")
			return "", &httpStatusError{URL: rawURL, StatusCode: 502}
		case strings.Contains(rawURL, "push2delay.eastmoney.com"):
			seenHosts = append(seenHosts, "push2delay.eastmoney.com")
			return `{"data":{"diff":[{"f3":0.85,"f6":1234567890,"f14":"恒生指数","f104":52,"f105":28,"f106":2}]}}`, nil
		default:
			return "", errors.New("unexpected url: " + rawURL)
		}
	}

	got, err := FetchEastmoneyIndex(context.Background(), "116.HSI")
	if err != nil {
		t.Fatalf("expected backup host retry to succeed after 502, got err=%v", err)
	}
	if len(seenHosts) != 2 || seenHosts[0] != "push2.eastmoney.com" || seenHosts[1] != "push2delay.eastmoney.com" {
		t.Fatalf("unexpected retry sequence: %v", seenHosts)
	}
	chg, _ := got["change_pct"].(*float64)
	if chg == nil || *chg != 0.85 {
		t.Fatalf("change_pct=%v want 0.85", got["change_pct"])
	}

	// Non-retryable 404 must fail fast without retrying backup host.
	calls404 := 0
	getText = func(_ context.Context, rawURL string) (string, error) {
		calls404++
		return "", &httpStatusError{URL: rawURL, StatusCode: 404}
	}
	if _, err := FetchEastmoneyIndex(context.Background(), "116.HSI"); err == nil {
		t.Fatal("expected 404 error")
	}
	if calls404 != 1 {
		t.Fatalf("404 must not retry, got calls=%d", calls404)
	}
}

func TestFetchHKFallsBackToTencentAndSinaIndexOnEastmoney502(t *testing.T) {
	origGet := getText
	origDelay := quoteRetryDelay
	defer func() {
		getText = origGet
		quoteRetryDelay = origDelay
	}()
	quoteRetryDelay = 0

	// Case 1: Eastmoney 502 on both hosts, Tencent HSI succeeds -> uses Tencent, skips Sina index.
	sinaIndexCalled := false
	getText = func(_ context.Context, rawURL string) (string, error) {
		switch {
		case strings.Contains(rawURL, "qt.gtimg.cn"):
			return `v_r_hkHSI="100~恒生指数~HSI~20150~20000~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~0~16:00:00~0~0.75~0~0~0~0~98000000000~0";`, nil
		case strings.Contains(rawURL, "ulist.np"):
			return "", &httpStatusError{URL: rawURL, StatusCode: 502}
		case strings.Contains(rawURL, "hq.sinajs.cn"):
			sinaIndexCalled = true
			return "", errors.New("should not call sina index when tencent succeeded")
		case strings.Contains(rawURL, "clist/get"):
			return `{"data":{"diff":[{"f12":"00700","f14":"腾讯控股","f2":400,"f3":1.5,"f6":8000000000,"f20":3800000000000}]}}`, nil
		default:
			return `[]`, nil
		}
	}
	_, extras := FetchPublicUniverse(context.Background(), "HK")
	if sinaIndexCalled {
		t.Fatal("sina-index should not be called when tencent-index already provided change_pct")
	}
	if extras.IndexChange == nil || *extras.IndexChange != 0.75 {
		t.Fatalf("HK index change=%v want 0.75 from tencent", extras.IndexChange)
	}
	if !containsStr(extras.Source, "tencent-index") || containsStr(extras.Source, "eastmoney-index") {
		t.Fatalf("unexpected sources=%v", extras.Source)
	}

	// Case 2: Both Tencent and Eastmoney fail (502) -> automatically falls back to Sina index.
	getText = func(_ context.Context, rawURL string) (string, error) {
		switch {
		case strings.Contains(rawURL, "qt.gtimg.cn"):
			return "", &httpStatusError{URL: rawURL, StatusCode: 502}
		case strings.Contains(rawURL, "ulist.np"):
			return "", &httpStatusError{URL: rawURL, StatusCode: 502}
		case strings.Contains(rawURL, "hq.sinajs.cn/list=rt_hkHSI"):
			return `var hq_str_rt_hkHSI="HSI,恒生指数,20050.0,20000.0,20200.0,19980.0,20180.0,180.0,0.90,0,0,120000000000,500000000";`, nil
		case strings.Contains(rawURL, "clist/get"):
			return `{"data":{"diff":[{"f12":"00700","f14":"腾讯控股","f2":400,"f3":1.5,"f6":8000000000,"f20":3800000000000}]}}`, nil
		default:
			return `[]`, nil
		}
	}
	_, extras2 := FetchPublicUniverse(context.Background(), "HK")
	if extras2.IndexChange == nil || *extras2.IndexChange != 0.90 {
		t.Fatalf("HK fallback index change=%v want 0.90 from sina-index", extras2.IndexChange)
	}
	if extras2.IndexTurnover == nil || *extras2.IndexTurnover != 120000000000 {
		t.Fatalf("HK fallback index turnover=%v want 120000000000", extras2.IndexTurnover)
	}
	if !containsStr(extras2.Source, "sina-index") {
		t.Fatalf("expected sina-index in sources, got %v", extras2.Source)
	}
}

func TestParseSinaIndexQuoteCNHKUSAndReferer(t *testing.T) {
	cn := ParseSinaIndexQuote("CN", `var hq_str_s_sh000001="上证指数,3350.12,18.50,0.56,3123456,45678900";`)
	if chg, _ := cn["change_pct"].(*float64); chg == nil || *chg != 0.56 {
		t.Fatalf("CN sina change_pct=%v want 0.56", cn["change_pct"])
	}
	if tv, _ := cn["turnover"].(*float64); tv == nil || *tv != 45678900e4 {
		t.Fatalf("CN sina turnover=%v want 456789000000", cn["turnover"])
	}

	us := ParseSinaIndexQuote("US", `var hq_str_gb_$inx="标普500指数,5950.00,-0.42,2026-12-30 16:00:00,-25.10";`)
	if chg, _ := us["change_pct"].(*float64); chg == nil || *chg != -0.42 {
		t.Fatalf("US sina change_pct=%v want -0.42", us["change_pct"])
	}

	if got := refererForURL("https://push2.eastmoney.com/api/qt/ulist.np/get"); got != "https://quote.eastmoney.com/" {
		t.Fatalf("eastmoney referer=%q", got)
	}
	if got := refererForURL("https://qt.gtimg.cn/q=r_hkHSI"); got != "https://gu.qq.com/" {
		t.Fatalf("tencent referer=%q", got)
	}
	if got := refererForURL("https://hq.sinajs.cn/list=rt_hkHSI"); got != "https://finance.sina.com.cn" {
		t.Fatalf("sina referer=%q", got)
	}
}
