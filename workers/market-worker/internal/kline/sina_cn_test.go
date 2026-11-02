package kline

import "testing"

func TestParseSinaBarsCNKeys(t *testing.T) {
	arr := extractJSONArray([]byte(`[{"day":"2026-10-27","open":"1303.210","high":"1322.000","low":"1296.000","close":"1318.490","volume":"4249133"},{"day":"2026-10-28","open":"1311.840","high":"1343.880","low":"1310.000","close":"1335.000","volume":"5768593"}]`))
	rows := parseSinaBars(arr, "600519", "CN", "2026-01-01")
	if len(rows) != 2 || rows[1].TradeDate != "2026-10-28" || rows[1].Close != 1335 || rows[1].Low != 1310 || rows[1].Volume != 57686 {
		t.Fatalf("unexpected rows: %+v", rows)
	}
	us := parseSinaBars(extractJSONArray([]byte(`[{"d":"2026-10-28","o":"10","h":"11","l":"9","c":"10.5","v":"100"}]`)), "AAPL", "US", "2026-01-01")
	if len(us) != 1 || us[0].Close != 10.5 {
		t.Fatalf("US keys broken: %+v", us)
	}
}
