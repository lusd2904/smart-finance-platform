package handlers

import (
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
)

func TestFactorQCReturnsPruningSummaryAndTrends(t *testing.T) {
	now := time.Now().UTC()
	db := openAlgoStubDB(t, func(query string, args []driver.Value) algoStubResult {
		if strings.Contains(query, "FROM quant_factor_qc_history") {
			return algoStubResult{
				cols: []string{"factor_key", "label", "family", "as_of", "ic_mean", "qc_status", "weight_mult"},
				rows: [][]driver.Value{
					{"fam_momentum", "动量因子族", "family", "2026-12-06", -0.018, "pruned", 0.0},
					{"fam_trend", "趋势因子族", "family", "2026-12-06", 0.045, "active", 1.15},
					{"fam_momentum", "动量因子族", "family", "2026-11-29", -0.010, "decayed", 0.50},
					{"fam_trend", "趋势因子族", "family", "2026-11-29", 0.038, "active", 1.00},
				},
			}
		}
		if strings.Contains(query, "FROM quant_factor_qc") {
			return algoStubResult{
				cols: []string{
					"factor_key", "factor_label", "horizon", "ic_mean", "ic_std", "ir", "spread",
					"sample_dates", "symbol_count", "quantile_json", "payload_json", "as_of", "create_time",
					"qc_status", "weight_mult", "rolling_ic_mean", "fail_streak", "status_reason",
				},
				rows: [][]driver.Value{
					{
						"fam_trend", "趋势因子族", "5", 0.045, 0.02, 2.25, 1.8,
						int64(32), int64(30), `{"q1":0.1,"q5":1.9}`, `{"family":"family","tStat":2.4,"ok":true}`, "2026-12-06", now,
						"active", 1.15, 0.041, int64(0), "滚动RankIC稳健(0.0410)",
					},
					{
						"fam_momentum", "动量因子族", "5", -0.018, 0.03, -0.60, -0.7,
						int64(32), int64(30), `{"q1":0.5,"q5":-0.2}`, `{"family":"family","tStat":-0.9,"ok":true}`, "2026-12-06", now,
						"pruned", 0.0, -0.014, int64(3), "连续3期RankIC失效",
					},
					{
						"fam_reversion", "回归因子族", "5", 0.008, 0.02, 0.40, 0.2,
						int64(32), int64(30), `{}`, `{"family":"family","tStat":0.7,"ok":true}`, "2026-12-06", now,
						"decayed", 0.70, 0.011, int64(1), "信号衰减(连续1期偏弱)",
					},
				},
			}
		}
		return algoStubResult{}
	})
	srv := &Server{DB: store.NewWithSQL(db)}

	rec := httptest.NewRecorder()
	srv.FactorQC(rec, httptest.NewRequest(http.MethodGet, "/quant/factor/qc?market=US", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d body=%s", rec.Code, rec.Body.String())
	}

	var env struct {
		Code int `json:"code"`
		Data struct {
			Items   []map[string]interface{} `json:"items"`
			Summary struct {
				ActiveCount  int      `json:"activeCount"`
				DecayedCount int      `json:"decayedCount"`
				PrunedCount  int      `json:"prunedCount"`
				PrunedKeys   []string `json:"prunedKeys"`
			} `json:"summary"`
			Trends struct {
				Dates  []string                 `json:"dates"`
				Series []map[string]interface{} `json:"series"`
			} `json:"trends"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if env.Code != 200 || len(env.Data.Items) != 3 {
		t.Fatalf("unexpected FactorQC payload: %+v", env)
	}
	if env.Data.Summary.ActiveCount != 1 || env.Data.Summary.DecayedCount != 1 || env.Data.Summary.PrunedCount != 1 {
		t.Fatalf("unexpected summary counts: %+v", env.Data.Summary)
	}
	if len(env.Data.Summary.PrunedKeys) != 1 || env.Data.Summary.PrunedKeys[0] != "fam_momentum" {
		t.Fatalf("unexpected prunedKeys: %v", env.Data.Summary.PrunedKeys)
	}
	if len(env.Data.Trends.Dates) != 2 || env.Data.Trends.Dates[0] != "2026-11-29" || len(env.Data.Trends.Series) != 2 {
		t.Fatalf("unexpected trends payload: %+v", env.Data.Trends)
	}
}

func TestFactorQCHistoryGracefulFallbackOnMissingTable(t *testing.T) {
	db := openAlgoStubDB(t, func(query string, args []driver.Value) algoStubResult {
		return algoStubResult{err: contextErrMissingTable{}}
	})
	srv := &Server{DB: store.NewWithSQL(db)}

	rec := httptest.NewRecorder()
	srv.FactorQCHistory(rec, httptest.NewRequest(http.MethodGet, "/quant/factor/qc/history?market=HK&horizon=5", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 fallback, got %d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"market":"HK"`) || !strings.Contains(rec.Body.String(), `"series":[]`) || !strings.Contains(rec.Body.String(), `"degraded":true`) {
		t.Fatalf("expected graceful degraded history payload, got %s", rec.Body.String())
	}
}

func TestFactorQCHistoryRejectsNonSchemaError(t *testing.T) {
	db := openAlgoStubDB(t, func(string, []driver.Value) algoStubResult {
		return algoStubResult{err: contextErrTimeout{}}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	rec := httptest.NewRecorder()
	srv.FactorQCHistory(rec, httptest.NewRequest(http.MethodGet, "/quant/factor/qc/history?market=US", nil))
	if !strings.Contains(rec.Body.String(), `"success":false`) {
		t.Fatalf("expected error envelope on timeout, got %s", rec.Body.String())
	}
}

func TestFactorSnapshotsExportCSVFormulaInjection(t *testing.T) {
	now := time.Now().UTC()
	db := openAlgoStubDB(t, func(query string, _ []driver.Value) algoStubResult {
		return algoStubResult{
			cols: []string{"symbol", "market", "as_of", "score_total", "risk_level", "trend_direction", "alpha101_count", "alpha158_count", "alpha_json", "create_time"},
			rows: [][]driver.Value{
				{"=CMD|' /C calc'!A0", "+US", "@2026-12-23", -12.5, "-high", "=bull", int64(1), int64(2), `{}`, now},
			},
		}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	rec := httptest.NewRecorder()
	srv.FactorSnapshotsExport(rec, httptest.NewRequest(http.MethodGet, "/quant/factor/snapshots/export", nil))
	body := rec.Body.String()
	for _, want := range []string{"'=CMD", "'+US", "'@2026-12-23", "'-12.5", "'-high", "'=bull"} {
		if !strings.Contains(body, want) {
			t.Fatalf("CSV missing sanitized cell %q in body:\n%s", want, body)
		}
	}
}

type contextErrMissingTable struct{}

func (contextErrMissingTable) Error() string { return "Error 1146: Table doesn't exist" }
func (contextErrMissingTable) Unwrap() error {
	return &mysql.MySQLError{Number: 1146, Message: "Table doesn't exist"}
}
