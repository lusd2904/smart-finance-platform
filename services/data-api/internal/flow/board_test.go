package flow

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func sampleSectorJSON() []byte {
	payload := map[string]interface{}{
		"data": map[string]interface{}{
			"diff": []map[string]interface{}{
				{
					"f12":  "BK0477",
					"f14":  "酿酒行业",
					"f2":   100.5,
					"f3":   1.2,
					"f62":  1.5e8,
					"f184": 2.3,
					"f204": "贵州茅台",
					"f205": "600519",
				},
			},
		},
	}
	raw, _ := json.Marshal(payload)
	return raw
}

func TestFetchSectorsFallsBackToDelayHostOnPush2Failure(t *testing.T) {
	var hit []string
	push2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = append(hit, "push2")
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer push2.Close()

	delay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = append(hit, "delay")
		if !strings.Contains(r.URL.RawQuery, "fields=f12,f14,f2,f3,f62,f184,f204,f205") {
			t.Fatalf("unexpected fields query: %s", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(sampleSectorJSON())
	}))
	defer delay.Close()

	prevPush, prevDelay := eastmoneyPush2Base, eastmoneyDelayBase
	eastmoneyPush2Base, eastmoneyDelayBase = push2.URL, delay.URL
	t.Cleanup(func() {
		eastmoneyPush2Base, eastmoneyDelayBase = prevPush, prevDelay
	})

	svc := &Service{Client: http.DefaultClient}
	sectors := svc.fetchSectors(t.Context(), "industry", 10)
	if len(sectors) != 1 {
		t.Fatalf("got %d sectors, want 1 after delay fallback: %v", len(sectors), sectors)
	}
	if sectors[0]["code"] != "BK0477" || sectors[0]["name"] != "酿酒行业" {
		t.Fatalf("mapped: %v", sectors[0])
	}
	if len(hit) < 2 || hit[0] != "push2" || hit[1] != "delay" {
		t.Fatalf("host order = %v, want [push2 delay]", hit)
	}
}

func TestFetchSectorsFallsBackToDelayHostOnEmptyDiff(t *testing.T) {
	var hit []string
	push2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = append(hit, "push2")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"diff":[]}}`))
	}))
	defer push2.Close()

	delay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hit = append(hit, "delay")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(sampleSectorJSON())
	}))
	defer delay.Close()

	prevPush, prevDelay := eastmoneyPush2Base, eastmoneyDelayBase
	eastmoneyPush2Base, eastmoneyDelayBase = push2.URL, delay.URL
	t.Cleanup(func() {
		eastmoneyPush2Base, eastmoneyDelayBase = prevPush, prevDelay
	})

	svc := &Service{Client: http.DefaultClient}
	sectors := svc.fetchSectors(t.Context(), "industry", 5)
	if len(sectors) != 1 {
		t.Fatalf("got %d sectors, want 1 after empty-diff fallback", len(sectors))
	}
	if len(hit) != 2 || hit[0] != "push2" || hit[1] != "delay" {
		t.Fatalf("host order = %v, want [push2 delay]", hit)
	}
}

func TestFetchSectorsKeepsPush2WhenPopulated(t *testing.T) {
	var delayHits int
	push2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(sampleSectorJSON())
	}))
	defer push2.Close()

	delay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		delayHits++
		w.WriteHeader(http.StatusOK)
	}))
	defer delay.Close()

	prevPush, prevDelay := eastmoneyPush2Base, eastmoneyDelayBase
	eastmoneyPush2Base, eastmoneyDelayBase = push2.URL, delay.URL
	t.Cleanup(func() {
		eastmoneyPush2Base, eastmoneyDelayBase = prevPush, prevDelay
	})

	svc := &Service{Client: http.DefaultClient}
	sectors := svc.fetchSectors(t.Context(), "industry", 5)
	if len(sectors) != 1 {
		t.Fatalf("got %d sectors, want 1 from push2", len(sectors))
	}
	if delayHits != 0 {
		t.Fatalf("delay host hit %d times, want 0 when push2 succeeds", delayHits)
	}
}

func TestGetBoardSeparatesConceptAndIndustryAndUsesSafeStr(t *testing.T) {
	push2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"diff":[{"f12":null,"f14":"算力","f2":10.5,"f3":2.3,"f62":100,"f184":1.2,"f204":null,"f205":null}]}}`))
	}))
	defer push2.Close()

	prevPush, prevDelay := eastmoneyPush2Base, eastmoneyDelayBase
	eastmoneyPush2Base, eastmoneyDelayBase = push2.URL, push2.URL
	t.Cleanup(func() {
		eastmoneyPush2Base, eastmoneyDelayBase = prevPush, prevDelay
	})

	svc := &Service{Client: http.DefaultClient}
	got := svc.GetBoard(t.Context(), "concept", 5)
	concepts, ok := got["concept"].([]map[string]interface{})
	if !ok || len(concepts) != 1 {
		t.Fatalf("concept = %#v, want 1 item", got["concept"])
	}
	if concepts[0]["code"] != "" || concepts[0]["leaderName"] != "" {
		t.Fatalf("nil fields leaked as %#v", concepts[0])
	}
	if ind, _ := got["industry"].([]map[string]interface{}); len(ind) != 0 {
		t.Fatalf("industry should be empty when kind=concept, got %#v", ind)
	}
}

type flowStubConnector struct {
	query func(string, []driver.NamedValue) (driver.Rows, error)
}

func (c flowStubConnector) Connect(context.Context) (driver.Conn, error) { return flowStubConn(c), nil }
func (c flowStubConnector) Driver() driver.Driver                        { return nil }

type flowStubConn struct {
	query func(string, []driver.NamedValue) (driver.Rows, error)
}

func (c flowStubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unsupported") }
func (c flowStubConn) Close() error                        { return nil }
func (c flowStubConn) Begin() (driver.Tx, error)           { return nil, errors.New("unsupported") }
func (c flowStubConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	return c.query(q, args)
}

type flowStubRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *flowStubRows) Columns() []string { return r.cols }
func (r *flowStubRows) Close() error      { return nil }
func (r *flowStubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestGetBoardComputesFullMarketSectorCountsAndDBAggregates(t *testing.T) {
	// Return 6 sectors (2 up, 3 down, 1 flat), request limit=5: upCount/totalSectors must reflect all 6.
	httpCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"total":6,"diff":[
			{"f12":"BK1","f14":"算力","f2":100,"f3":3.2,"f62":5e8,"f184":2.1,"f204":"中科曙光","f205":"603019"},
			{"f12":"BK2","f14":"半导体","f2":90,"f3":1.5,"f62":3e8,"f184":1.2,"f204":"中芯国际","f205":"688981"},
			{"f12":"BK3","f14":"银行","f2":80,"f3":0,"f62":1e8,"f184":0.2,"f204":"招商银行","f205":"600036"},
			{"f12":"BK4","f14":"煤炭","f2":70,"f3":-0.5,"f62":-1e8,"f184":-0.5,"f204":"中国神华","f205":"601088"},
			{"f12":"BK5","f14":"地产","f2":60,"f3":-1.2,"f62":-2e8,"f184":-1.1,"f204":"万科A","f205":"000002"},
			{"f12":"BK6","f14":"医药","f2":50,"f3":-2.0,"f62":-3e8,"f184":-1.8,"f204":"恒瑞医药","f205":"600276"}
		]}}`))
	}))
	defer srv.Close()

	prevPush, prevDelay := eastmoneyPush2Base, eastmoneyDelayBase
	eastmoneyPush2Base, eastmoneyDelayBase = srv.URL, srv.URL
	t.Cleanup(func() { eastmoneyPush2Base, eastmoneyDelayBase = prevPush, prevDelay })

	db := sql.OpenDB(flowStubConnector{query: func(q string, _ []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(q, "FROM market_heat_snapshot_meta"):
			return &flowStubRows{cols: []string{"d"}, rows: [][]driver.Value{{"2026-12-24"}}}, nil
		case strings.Contains(q, "MAX(trade_date)") && strings.Contains(q, "FROM market_heat_snapshot"):
			if strings.Contains(q, "SELECT sm.symbol") {
				return &flowStubRows{
					cols: []string{"symbol", "name", "change_pct", "lhb_inst_net_buy", "detail_json"},
					rows: [][]driver.Value{{"603019", "中科曙光", 10.02, 8.5e7, `{"explain":"三家机构席位净买"}`}},
				}, nil
			}
			return &flowStubRows{cols: []string{"d"}, rows: [][]driver.Value{{"2026-12-24"}}}, nil
		case strings.Contains(q, "SELECT COUNT(*)") && strings.Contains(q, "FROM market_heat_snapshot"):
			return &flowStubRows{cols: []string{"c"}, rows: [][]driver.Value{{int64(12)}}}, nil
		case strings.Contains(q, "SELECT sm.symbol"):
			return &flowStubRows{
				cols: []string{"symbol", "name", "change_pct", "lhb_inst_net_buy", "detail_json"},
				rows: [][]driver.Value{{"603019", "中科曙光", 10.02, 8.5e7, `{"explain":"三家机构席位净买"}`}},
			}, nil
		case strings.Contains(q, "FROM market_heat_snapshot"):
			return &flowStubRows{
				cols: []string{"symbol", "name", "change_pct", "up_days", "industry", "turnover"},
				rows: [][]driver.Value{{"603019", "中科曙光", 10.02, int64(2), "算力", 1.2e9}},
			}, nil
		case strings.Contains(q, "SELECT DATE_FORMAT(MAX(trade_date),'%Y-%m-%d')") && strings.Contains(q, "FROM market_smart_money_daily"):
			return &flowStubRows{cols: []string{"d"}, rows: [][]driver.Value{{"2026-12-24"}}}, nil
		case strings.Contains(q, "FROM market_macro_event"):
			return &flowStubRows{
				cols: []string{"event_date", "market", "title", "impact_level", "actual_val", "expected_val"},
				rows: [][]driver.Value{{"2026-12-26", "US", "FOMC Minutes", "high", "", ""}},
			}, nil
		case strings.Contains(q, "FROM research_earnings_calendar"):
			return &flowStubRows{
				cols: []string{"symbol", "name", "expected_date", "time_of_day", "eps_estimate", "eps_actual", "status"},
				rows: [][]driver.Value{{"AAPL", "苹果", "2026-12-28", "after_close", 2.15, nil, "scheduled"}},
			}, nil
		default:
			return &flowStubRows{cols: []string{"x"}}, nil
		}
	}})
	defer db.Close()

	svc := &Service{DB: db, Client: srv.Client()}
	got := svc.GetBoard(t.Context(), "industry", 5)
	if got["tradeDate"] != "2026-12-24" {
		t.Fatalf("tradeDate=%v want 2026-12-24", got["tradeDate"])
	}
	if got["upCount"] != 2 || got["downCount"] != 3 || got["totalSectors"] != 6 {
		t.Fatalf("expected full-market sector breadth 2/3/6, got up=%v down=%v total=%v", got["upCount"], got["downCount"], got["totalSectors"])
	}
	if secs, _ := got["sectors"].([]map[string]interface{}); len(secs) != 5 {
		t.Fatalf("expected top 5 sectors returned, got %d", len(secs))
	}
	if got["limitUpCount"] != 12 {
		t.Fatalf("limitUpCount=%v want 12", got["limitUpCount"])
	}
	if lu, _ := got["limitUp"].([]map[string]interface{}); len(lu) != 1 || lu[0]["symbol"] != "603019" || lu[0]["boards"] != 2 {
		t.Fatalf("unexpected limitUp: %#v", got["limitUp"])
	}
	if lhb, _ := got["lhb"].([]map[string]interface{}); len(lhb) != 1 || lhb[0]["explain"] != "三家机构席位净买" {
		t.Fatalf("unexpected lhb: %#v", got["lhb"])
	}
	cal, _ := got["calendar"].(map[string]interface{})
	if macro, _ := cal["macro"].([]map[string]interface{}); len(macro) != 1 || macro[0]["country"] != "美国" {
		t.Fatalf("unexpected macro calendar: %#v", cal)
	}
	if earn, _ := cal["earnings"].([]map[string]interface{}); len(earn) != 1 || earn[0]["symbol"] != "AAPL" {
		t.Fatalf("unexpected earnings calendar: %#v", cal)
	}

	// Second call within TTL must hit in-memory cache without another HTTP fetch.
	_ = svc.GetBoard(t.Context(), "industry", 5)
	if httpCalls != 1 {
		t.Fatalf("expected second call to hit in-memory cache (1 HTTP call), got %d", httpCalls)
	}
}
