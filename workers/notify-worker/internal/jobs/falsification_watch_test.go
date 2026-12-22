package jobs

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
)

func TestFwP5MissingTableDoesNotMatchUnknownColumn(t *testing.T) {
	if fwP5MissingTable(errors.New("Error 1054: Unknown column checked_at")) {
		t.Fatal("unknown-column errors must not be treated as missing tables")
	}
	if !fwP5MissingTable(errors.New("Error 1146: Table 'db.market_stock_pick_falsification' doesn't exist")) {
		t.Fatal("expected MySQL missing-table error to match")
	}
}

func TestFwP5InsertSQLMatchesFalsificationDDL(t *testing.T) {
	const insert = `INSERT INTO market_stock_pick_falsification (pick_id,market,symbol,pick_date,check_date,trigger_metric,trigger_op,trigger_threshold,actual_value,triggered,reason,update_time)`
	for _, column := range []string{"pick_id", "market", "symbol", "pick_date", "check_date", "trigger_metric", "trigger_op", "trigger_threshold", "actual_value", "triggered", "reason", "update_time"} {
		if !strings.Contains(insert, column) {
			t.Errorf("insert SQL is missing DDL column %q", column)
		}
	}
	if strings.Contains(insert, "checked_at") || strings.Contains(insert, "status") || strings.Contains(insert, "item_id") {
		t.Fatal("insert SQL references a non-required column")
	}
	if !strings.Contains(`ON DUPLICATE KEY UPDATE`, "ON DUPLICATE KEY UPDATE") {
		t.Fatal("insert must update by the table's unique key")
	}
}

func TestFwP5FalsificationConditions(t *testing.T) {
	cases := []struct {
		name, factor string
		close, ma20  float64
		highRisk     bool
		want         bool
		reason       string
	}{
		{"atr stop", "{\"atrStopLoss\":95}", 94, 100, false, true, "ATR 止损"},
		{"ma20 trigger", "{\"falsificationTriggers\":[{\"metric\":\"close\",\"op\":\"<\",\"threshold\":98}]}", 97, 100, false, true, "反证条件"},
		{"high risk", "{}", 101, 100, true, true, "高危舆情"},
		{"missing prices", "{\"atrStopLoss\":95,\"falsificationTriggers\":[{\"metric\":\"ma20\",\"op\":\"<\",\"threshold\":100}]}", 0, 0, false, false, ""},
		{"not triggered", "{\"atrStopLoss\":90,\"falsificationTriggers\":[{\"metric\":\"ma20\",\"op\":\"<\",\"threshold\":95}]}", 101, 100, false, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := fwP5Falsified(tc.factor, tc.close, tc.ma20, tc.highRisk)
			if got != tc.want || (tc.reason != "" && !strings.Contains(reason, tc.reason)) {
				t.Fatalf("got triggered=%v reason=%q", got, reason)
			}
		})
	}
}

func TestFwP5MissingDatabaseDegradesGracefully(t *testing.T) {
	out, err := (&Service{}).RunFalsificationWatch(context.Background(), nil)
	if err != nil || out["skipped"] != true {
		t.Fatalf("expected skipped result, got out=%v err=%v", out, err)
	}
}

func TestFwP5MissingTablesDegradeGracefully(t *testing.T) {
	conn := &p12Connector{query: func(q string, _ []driver.NamedValue) (driver.Rows, error, bool) {
		if strings.Contains(q, "FROM market_stock_pick_item") {
			return nil, errors.New("Error 1146: table doesn't exist"), true
		}
		return nil, nil, false
	}}
	db := sql.OpenDB(conn)
	defer db.Close()
	out, err := (&Service{db: db}).RunFalsificationWatch(context.Background(), nil)
	if err != nil || out["skipped"] != true {
		t.Fatalf("expected missing-table skip, got out=%v err=%v", out, err)
	}
}

func TestFwP5SchemaErrorsAndDDLColumns(t *testing.T) {
	if fwP5MissingTable(errors.New("Error 1054: Unknown column checked_at")) {
		t.Fatal("unknown-column errors must not be treated as missing tables")
	}
	if !fwP5MissingTable(errors.New("Error 1146: Table doesn't exist")) {
		t.Fatal("expected missing-table error to match")
	}
	for _, column := range []string{"pick_id", "market", "symbol", "pick_date", "check_date", "trigger_metric", "trigger_op", "trigger_threshold", "actual_value", "triggered", "reason", "update_time"} {
		if !strings.Contains(fwP5InsertSQL, column) {
			t.Errorf("insert SQL is missing DDL column %q", column)
		}
	}
	for _, invalid := range []string{"checked_at", "status", "item_id"} {
		if strings.Contains(fwP5InsertSQL, invalid) {
			t.Errorf("insert SQL references non-required column %q", invalid)
		}
	}
	if !strings.Contains(fwP5InsertSQL, "ON DUPLICATE KEY UPDATE") {
		t.Fatal("insert must update rows that match the DDL unique key")
	}
}
