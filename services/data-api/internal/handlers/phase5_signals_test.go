package handlers

import (
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
)

func TestPhase5SignalEndpointsReturnRowsAndDegradeOnMissingTables(t *testing.T) {
	endpoints := []struct {
		path  string
		table string
	}{
		{"/market/signals/smart-money?market=US&symbol=AAPL&limit=5", "market_smart_money_daily"},
		{"/market/signals/microstructure?market=US&symbol=AAPL&limit=5", "market_microstructure_daily"},
		{"/market/signals/macro-calendar?market=US&days=14&highImpactOnly=true&limit=7", "market_macro_event"},
		{"/market/picks/falsification?market=US&symbol=AAPL&days=10&onlyTriggered=true", "market_stock_pick_falsification"},
		{"/market/research/filing-diff?market=US&symbol=AAPL", "research_filing_diff"},
	}
	for _, endpoint := range endpoints {
		t.Run(endpoint.table, func(t *testing.T) {
			db := openAlgoStubDB(t, func(query string, _ []driver.Value) algoStubResult {
				if !strings.Contains(query, endpoint.table) {
					t.Fatalf("query did not target %s: %s", endpoint.table, query)
				}
				cols := []string{"market", "symbol"}
				values := []driver.Value{"US", "AAPL"}
				if endpoint.table == "market_smart_money_daily" {
					cols = append(cols, "trade_date", "smart_money_score")
					values = append(values, "2026-12-22", 4.5)
				}
				if endpoint.table == "market_microstructure_daily" {
					cols = append(cols, "open_close_div", "vwap_dev_pct")
					values = append(values, 0.3, 1.2)
				}
				if endpoint.table == "market_macro_event" {
					cols = append(cols, "event_date", "event_time_utc", "impact_level")
					values = append(values, "2026-12-22", "12:00", "high")
				}
				if endpoint.table == "market_stock_pick_falsification" {
					cols = append(cols, "pick_id", "check_date", "triggered")
					values = append(values, int64(2), "2026-12-22", int64(1))
				}
				if endpoint.table == "research_filing_diff" {
					cols = append(cols, "text_change_score", "cosine_similarity", "risk_tone_delta")
					values = append(values, 0.4, 0.7, -0.2)
				}
				return algoStubResult{cols: cols, rows: [][]driver.Value{values}}
			})
			srv := &Server{DB: store.NewWithSQL(db)}
			rec := httptest.NewRecorder()
			switch endpoint.table {
			case "market_smart_money_daily":
				srv.MarketSmartMoney(rec, httptest.NewRequest(http.MethodGet, endpoint.path, nil))
			case "market_microstructure_daily":
				srv.MarketMicrostructure(rec, httptest.NewRequest(http.MethodGet, endpoint.path, nil))
			case "market_macro_event":
				srv.MarketMacroCalendar(rec, httptest.NewRequest(http.MethodGet, endpoint.path, nil))
			case "market_stock_pick_falsification":
				srv.MarketPickFalsification(rec, httptest.NewRequest(http.MethodGet, endpoint.path, nil))
			case "research_filing_diff":
				srv.MarketFilingDiff(rec, httptest.NewRequest(http.MethodGet, endpoint.path, nil))
			}
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "AAPL") {
				t.Fatalf("expected populated 200 response, got %d %s", rec.Code, rec.Body.String())
			}
			for _, snake := range []string{"trade_date", "smart_money_score", "open_close_div", "event_date", "impact_level", "pick_id", "check_date", "text_change_score", "cosine_similarity", "risk_tone_delta"} {
				if strings.Contains(rec.Body.String(), "\""+snake+"\":") {
					t.Errorf("snake_case field leaked: %s", rec.Body.String())
				}
			}
			if endpoint.table == "market_stock_pick_falsification" && !strings.Contains(rec.Body.String(), "\"triggered\":true") {
				t.Errorf("triggered was not encoded as bool: %s", rec.Body.String())
			}
			if endpoint.table == "market_macro_event" && (!strings.Contains(rec.Body.String(), "\"highImpactOnly\":true") || !strings.Contains(rec.Body.String(), "\"limit\":7") || !strings.Contains(rec.Body.String(), "\"defenseActive\":true")) {
				t.Errorf("macro filters/defense contract missing: %s", rec.Body.String())
			}
		})
	}
	db := openAlgoStubDB(t, func(string, []driver.Value) algoStubResult { return algoStubResult{err: contextErrMissingTable{}} })
	srv := &Server{DB: store.NewWithSQL(db)}
	for _, endpoint := range endpoints {
		rec := httptest.NewRecorder()
		switch endpoint.table {
		case "market_smart_money_daily":
			srv.MarketSmartMoney(rec, httptest.NewRequest(http.MethodGet, endpoint.path, nil))
		case "market_microstructure_daily":
			srv.MarketMicrostructure(rec, httptest.NewRequest(http.MethodGet, endpoint.path, nil))
		case "market_macro_event":
			srv.MarketMacroCalendar(rec, httptest.NewRequest(http.MethodGet, endpoint.path, nil))
		case "market_stock_pick_falsification":
			srv.MarketPickFalsification(rec, httptest.NewRequest(http.MethodGet, endpoint.path, nil))
		case "research_filing_diff":
			srv.MarketFilingDiff(rec, httptest.NewRequest(http.MethodGet, endpoint.path, nil))
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("%s missing table status=%d body=%s", endpoint.table, rec.Code, rec.Body.String())
		}
	}
}

func TestPhase5OptionalFiltersReachSQL(t *testing.T) {
	macroCalls := 0
	db := openAlgoStubDB(t, func(query string, args []driver.Value) algoStubResult {
		if strings.Contains(query, "SELECT *") || strings.Contains(query, "?=''") || strings.Contains(query, "UPPER(") || strings.Contains(query, "LOWER(") {
			t.Fatalf("disallowed anti-pattern in SQL: %s", query)
		}
		if strings.Contains(query, "market_macro_event") {
			macroCalls++
			if strings.Contains(query, "SELECT 1 AS hit") {
				if !strings.Contains(query, "DATE_SUB(CURDATE(), INTERVAL 1 DAY)") || !strings.Contains(query, "impact_level = 'high'") {
					t.Fatalf("macro defense query wrong: %s %#v", query, args)
				}
				return algoStubResult{cols: []string{"hit"}}
			}
			if !strings.Contains(query, "CURDATE() AND DATE_ADD(CURDATE(), INTERVAL ? DAY)") || !strings.Contains(query, "impact_level = 'high'") || !strings.Contains(query, "LIMIT ?") || len(args) != 2 {
				t.Fatalf("macro list filters wrong: %s %#v", query, args)
			}
		} else if !strings.Contains(query, "check_date >= DATE_SUB(CURDATE(), INTERVAL ? DAY)") || !strings.Contains(query, "triggered = 1") || len(args) != 2 {
			t.Fatalf("falsification filters wrong: %s %#v", query, args)
		}
		return algoStubResult{cols: []string{"event_date"}}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	srv.MarketMacroCalendar(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/?highImpactOnly=true&limit=7", nil))
	srv.MarketPickFalsification(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/?days=10&onlyTriggered=true", nil))
	if macroCalls != 2 {
		t.Fatalf("expected separate list + defense macro queries, got %d", macroCalls)
	}
}

func TestAlgoMLPredictionsIncludesPhase5FieldsAndFallsBack(t *testing.T) {
	queries := 0
	db := openAlgoStubDB(t, func(query string, _ []driver.Value) algoStubResult {
		queries++
		if strings.Contains(query, "pred_uncertainty") {
			return algoStubResult{err: &mysql.MySQLError{Number: 1054, Message: "Unknown column pred_uncertainty"}}
		}
		return algoStubResult{cols: []string{"symbol", "predExcessPct"}, rows: [][]driver.Value{{"AAPL", 1.25}}}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	rec := httptest.NewRecorder()
	srv.AlgoMLPredictions(rec, httptest.NewRequest(http.MethodGet, "/market/algo/ml-predictions?symbol=AAPL&market=US", nil))
	if rec.Code != http.StatusOK || queries != 2 {
		t.Fatalf("expected legacy retry, status=%d queries=%d body=%s", rec.Code, queries, rec.Body.String())
	}
	var env struct {
		Data []map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || len(env.Data) != 1 {
		t.Fatalf("invalid legacy response: %v %+v", err, env)
	}
}

func TestAlgoMLPredictionsExposesUncertaintyAndConfidenceBounds(t *testing.T) {
	db := openAlgoStubDB(t, func(query string, _ []driver.Value) algoStubResult {
		if !strings.Contains(query, "pred_uncertainty") {
			t.Fatalf("expected phase 5 prediction columns in query: %s", query)
		}
		return algoStubResult{cols: []string{"predUncertainty", "predCiLow", "predCiHigh"}, rows: [][]driver.Value{{0.12, -1.5, 2.0}}}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	rec := httptest.NewRecorder()
	srv.AlgoMLPredictions(rec, httptest.NewRequest(http.MethodGet, "/market/algo/ml-predictions?symbol=AAPL&market=US", nil))
	var env struct {
		Data []map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || rec.Code != http.StatusOK || len(env.Data) != 1 {
		t.Fatalf("unexpected response status=%d err=%v body=%s", rec.Code, err, rec.Body.String())
	}
	if env.Data[0]["predUncertainty"] != float64(0.12) || env.Data[0]["predCiLow"] != float64(-1.5) || env.Data[0]["predCiHigh"] != float64(2) {
		t.Fatalf("phase 5 prediction values missing: %#v", env.Data[0])
	}
}

func TestMarketMacroCalendarSplitWindowAndFailClosed(t *testing.T) {
	// 1. List window [CURDATE(), +days] (clamped to 365) separated from ±1d defense window.
	//    Even when list returns 0 rows and highImpactOnly=false, ±1d high-impact event triggers defenseActive=true.
	var listArgs []driver.Value
	db := openAlgoStubDB(t, func(query string, args []driver.Value) algoStubResult {
		if strings.Contains(query, "SELECT 1 AS hit") {
			return algoStubResult{cols: []string{"hit"}, rows: [][]driver.Value{{int64(1)}}}
		}
		listArgs = args
		return algoStubResult{cols: []string{"id", "event_date"}}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	rec := httptest.NewRecorder()
	srv.MarketMacroCalendar(rec, httptest.NewRequest(http.MethodGet, "/market/signals/macro-calendar?market=US&days=999&highImpactOnly=false", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(listArgs) < 1 || listArgs[0] != int64(365) {
		t.Fatalf("expected days clamped to 365, got args=%v", listArgs)
	}
	if !strings.Contains(rec.Body.String(), `"defenseActive":true`) || !strings.Contains(rec.Body.String(), `"days":365`) {
		t.Fatalf("expected independent defenseActive=true and days=365, body=%s", rec.Body.String())
	}

	// 2. Non-1146 DB error (e.g. 1054 or timeout) MUST fail closed (HTTP 500, never forge defenseActive=false).
	for _, simErr := range []error{
		&mysql.MySQLError{Number: 1054, Message: "Unknown column"},
		contextErrTimeout{},
	} {
		errDB := openAlgoStubDB(t, func(string, []driver.Value) algoStubResult {
			return algoStubResult{err: simErr}
		})
		errRec := httptest.NewRecorder()
		(&Server{DB: store.NewWithSQL(errDB)}).MarketMacroCalendar(errRec, httptest.NewRequest(http.MethodGet, "/market/signals/macro-calendar?market=US", nil))
		if errRec.Code != http.StatusInternalServerError || strings.Contains(errRec.Body.String(), `"defenseActive":false`) {
			t.Fatalf("non-1146 err (%v) must fail closed without forging defenseActive=false: code=%d body=%s", simErr, errRec.Code, errRec.Body.String())
		}
	}

	// 3. Exact MySQL 1146 degrades with degraded:true
	missingDB := openAlgoStubDB(t, func(string, []driver.Value) algoStubResult {
		return algoStubResult{err: &mysql.MySQLError{Number: 1146, Message: "Table doesn't exist"}}
	})
	mRec := httptest.NewRecorder()
	(&Server{DB: store.NewWithSQL(missingDB)}).MarketMacroCalendar(mRec, httptest.NewRequest(http.MethodGet, "/market/signals/macro-calendar?market=US", nil))
	if mRec.Code != http.StatusOK || !strings.Contains(mRec.Body.String(), `"degraded":true`) {
		t.Fatalf("expected 200 degraded:true on 1146, got %d %s", mRec.Code, mRec.Body.String())
	}
}

type contextErrTimeout struct{}

func (contextErrTimeout) Error() string { return "context deadline exceeded" }
