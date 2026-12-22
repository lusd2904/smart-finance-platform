package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"testing"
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
