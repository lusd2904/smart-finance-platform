package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestBeijingTimeFallback(t *testing.T) {
	got := beijingTimeNow(func(string) (*time.Location, error) { return nil, errors.New("missing tz") })
	if !strings.Contains(got, "20") {
		t.Fatalf("unexpected fallback time %q", got)
	}
}

func TestPhase4AliasesAndCrowding(t *testing.T) {
	aliases := SymbolAliases("0700.HK", "HK")
	if len(aliases) == 0 || aliases[0] != "0700.HK" {
		t.Fatalf("aliases=%v", aliases)
	}
	matrix := [][]interface{}{{1.0, 0.9, 0.1}, {0.9, 1.0, 0.9}, {0.1, 0.9, 1.0}}
	nEff, crowded := correlationSummary(matrix, []string{"A", "B", "C"}, []string{"A", "B", "C"})
	if nEff >= 3 || len(crowded) != 2 {
		t.Fatalf("nEff=%v crowded=%v", nEff, crowded)
	}
}

func TestResearchFinancialFiledDateFallback(t *testing.T) {
	queries := 0
	rows, err := loadResearchFinancialRows(func(query string, _ ...interface{}) ([]map[string]interface{}, error) {
		queries++
		if queries == 1 {
			return nil, errors.New("Unknown column 'filed_date'")
		}
		if !strings.Contains(query, "NULL AS filed_date") {
			t.Fatalf("expected filed_date compatibility query, got %s", query)
		}
		return []map[string]interface{}{{"filed_date": nil}}, nil
	}, "SELECT columns, filed_date, raw_json FROM table", "SELECT columns", "symbol=?", "AAPL", 8)
	if err != nil || queries != 2 || len(rows) != 1 {
		t.Fatalf("rows=%v queries=%d err=%v", rows, queries, err)
	}
}
