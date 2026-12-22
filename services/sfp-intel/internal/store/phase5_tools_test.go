package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
)

func TestPhase5ToolsReturnRowsAndDegradeForMissingTables(t *testing.T) {
	newStore := func(missing bool) (*Store, *toolStubConnector) {
		conn := &toolStubConnector{fn: func(query string, _ []interface{}) (*toolStubRows, error) {
			if missing {
				return nil, errors.New("Error 1146: Table doesn't exist")
			}
			if !strings.Contains(query, "market_smart_money_daily") && !strings.Contains(query, "market_microstructure_daily") && !strings.Contains(query, "market_macro_event") && !strings.Contains(query, "market_stock_pick_falsification") {
				t.Fatalf("unexpected query: %s", query)
			}
			return &toolStubRows{cols: []string{"symbol", "signal"}, rows: [][]driver.Value{{"AAPL", "buy"}}}, nil
		}}
		return &Store{db: sql.OpenDB(conn)}, conn
	}
	methods := []struct {
		name string
		call func(*Store) map[string]interface{}
		key  string
	}{
		{"smart money and microstructure", func(s *Store) map[string]interface{} {
			return s.ToolSmartMoneyMicrostructure(context.Background(), "AAPL", "US")
		}, "smartMoney"},
		{"macro risk calendar", func(s *Store) map[string]interface{} { return s.ToolMacroRiskCalendar(context.Background(), "US", 14) }, "events"},
		{"pick falsification alerts", func(s *Store) map[string]interface{} {
			return s.ToolPickFalsificationAlerts(context.Background(), "US", true, 20)
		}, "alerts"},
	}
	for _, method := range methods {
		t.Run(method.name, func(t *testing.T) {
			s, conn := newStore(false)
			defer s.db.Close()
			result := method.call(s)
			items, ok := result[method.key].([]map[string]interface{})
			if !ok || len(items) == 0 {
				t.Fatalf("expected rows, got %#v", result)
			}
			if len(conn.queries) == 0 {
				t.Fatal("expected query")
			}
			s, _ = newStore(true)
			defer s.db.Close()
			result = method.call(s)
			items, ok = result[method.key].([]map[string]interface{})
			if !ok || len(items) != 0 {
				t.Fatalf("expected empty legacy fallback, got %#v", result)
			}
		})
	}
}

func TestToolModelEvalFactorQCKeepsNullableRows(t *testing.T) {
	conn := &toolStubConnector{fn: func(query string, _ []interface{}) (*toolStubRows, error) {
		if strings.Contains(query, "FROM algo_ml_model_eval") {
			return &toolStubRows{
				cols: []string{"market", "horizon", "model_name", "as_of", "sample_days", "sample_rows", "rank_ic_mean", "rank_ic_ir", "sharpe", "dsr", "raw_brier", "calibrated_brier", "psi_status", "gate_passed", "gate_reason"},
				rows: [][]driver.Value{{"US", int64(5), "model-a", "2026-12-20", int64(30), int64(100), 0.1, 0.2, 0.3, 0.4, 0.5, 0.6, "ok", int64(1), nil}},
			}, nil
		}
		if strings.Contains(query, "FROM quant_factor_qc") {
			return &toolStubRows{
				cols: []string{"factor_key", "factor_label", "market", "horizon", "ic_mean", "ic_std", "ir", "spread", "sample_dates", "symbol_count", "as_of"},
				rows: [][]driver.Value{{"momentum", "Momentum", "US", int64(5), 0.1, 0.2, 0.3, 0.4, int64(30), int64(100), nil}},
			}, nil
		}
		t.Fatalf("unexpected query: %s", query)
		return nil, nil
	}}
	db := sql.OpenDB(conn)
	defer db.Close()

	got := (&Store{db: db}).ToolModelEvalFactorQC(context.Background(), "ALL")
	models := got["modelEvaluations"].([]map[string]interface{})
	factors := got["factorQC"].([]map[string]interface{})
	if len(models) != 1 || models[0]["gateReason"] != "" {
		t.Fatalf("NULL gate_reason row was lost or malformed: %#v", models)
	}
	if len(factors) != 1 || factors[0]["asOf"] != "" {
		t.Fatalf("NULL as_of row was lost or malformed: %#v", factors)
	}
}
