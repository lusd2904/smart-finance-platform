package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
)

func TestFactorQCHistoryIncludesRecentDatesAndRequestedFactor(t *testing.T) {
	db := sql.OpenDB(streakConnector{query: func(query string, args []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(query, "MAX(as_of)") || !strings.Contains(query, "ORDER BY as_of DESC, factor_key ASC") {
			t.Fatalf("history query is still pinned to one date or unordered: %s", query)
		}
		if !strings.Contains(query, "factor_key = ?") || len(args) != 7 || args[4].Value != int64(3) || args[5].Value != "alpha101" {
			t.Fatalf("requested factor / date window missing: %s %#v", query, args)
		}
		return &streakRows{count: 7, rows: [][]driver.Value{
			{"alpha101", "Alpha 101", "alpha", "2026-12-22", float64(0.3), "active", float64(1.2)},
			{"alpha101", "Alpha 101", "alpha", "2026-12-21", float64(0.2), "watch", float64(0.8)},
		}}, nil
	}})
	defer db.Close()
	out, err := (&DB{sql: db}).FactorQCHistory(context.Background(), "US", 5, 3, "alpha101")
	if err != nil {
		t.Fatal(err)
	}
	dates := out["dates"].([]string)
	series := out["series"].([]map[string]interface{})
	if len(dates) != 2 || dates[0] != "2026-12-21" || dates[1] != "2026-12-22" || len(series) != 1 {
		t.Fatalf("recent factor history missing: %#v", out)
	}
	if got := series[0]["statuses"].([]string); len(got) != 2 || got[0] != "watch" || got[1] != "active" {
		t.Fatalf("status series not date-aligned: %#v", got)
	}
	if got := series[0]["mults"].([]interface{}); len(got) != 2 || got[0] != float64(0.8) || got[1] != float64(1.2) {
		t.Fatalf("multiplier series not date-aligned: %#v", got)
	}
}

func TestFactorQCReportOnlyFallsBackOnMySQL1054(t *testing.T) {
	// 1. Timeout/non-1054 error must NOT retry legacy query
	timeoutCalls := 0
	dbTimeout := sql.OpenDB(streakConnector{query: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
		timeoutCalls++
		return nil, errors.New("context deadline exceeded")
	}})
	defer dbTimeout.Close()
	if _, err := (&DB{sql: dbTimeout}).FactorQCReport(context.Background(), "US"); err == nil || timeoutCalls != 1 {
		t.Fatalf("expected immediate error without retry, err=%v calls=%d", err, timeoutCalls)
	}

	// 2. Exact MySQL 1054 retries legacy query and marks degraded=true
	legacyCalls := 0
	db1054 := sql.OpenDB(streakConnector{query: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
		if strings.Contains(query, "FROM quant_factor_qc_history") {
			return &streakRows{count: 7}, nil
		}
		legacyCalls++
		if strings.Contains(query, "qc_status") {
			return nil, &mysql.MySQLError{Number: 1054, Message: "Unknown column 'qc_status'"}
		}
		return &streakRows{count: 13}, nil
	}})
	defer db1054.Close()
	rep, err := (&DB{sql: db1054}).FactorQCReport(context.Background(), "US")
	if err != nil || legacyCalls != 2 || rep["degraded"] != true {
		t.Fatalf("expected 1054 legacy retry with degraded=true, rep=%#v calls=%d err=%v", rep, legacyCalls, err)
	}
}

func TestLoadSymbolMultiSourceNoRetryOnNoRowsAndQualityScore(t *testing.T) {
	sentCalls := 0
	db := sql.OpenDB(streakConnector{query: func(query string, _ []driver.NamedValue) (driver.Rows, error) {
		switch {
		case strings.Contains(query, "FROM research_company_rating"):
			// fin=4, moat=3 (both <= 5 -> scaled *20 => 80, 60 -> avg 70)
			return &streakRows{count: 7, rows: [][]driver.Value{{24.0, 4.0, 4.5, 4.0, 3.0, 0.2, 100.0}}}, nil
		case strings.Contains(query, "FROM algo_symbol_sentiment"):
			sentCalls++
			return &streakRows{count: 6}, nil // sql.ErrNoRows
		default:
			return &streakRows{count: 3}, nil
		}
	}})
	defer db.Close()
	in := (&DB{sql: db}).LoadSymbolMultiSource(context.Background(), "AAPL", "US")
	if !in.HasFundamental || in.QualityScore != 70.0 {
		t.Fatalf("unexpected QualityScore=%v HasFundamental=%v", in.QualityScore, in.HasFundamental)
	}
	if sentCalls != 1 {
		t.Fatalf("algo_symbol_sentiment must NOT retry on ErrNoRows, got %d calls", sentCalls)
	}
}
