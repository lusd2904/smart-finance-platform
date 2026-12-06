package handlers

import (
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/data-api/internal/store"
)

func TestAlgoMLPredictionsDecodesSHAPAndFilters(t *testing.T) {
	var seen []algoStubCall
	db := openAlgoStubDB(t, func(query string, args []driver.Value) algoStubResult {
		seen = append(seen, algoStubCall{query: query, args: args})
		return algoStubResult{
			cols: []string{
				"market", "tradeDate", "horizon", "symbol", "name", "industry", "modelVersion",
				"ridgeScore", "lgbmScore", "ensembleScore", "predExcessPct", "rawProb",
				"calibratedProb", "calibrationMethod", "shapBase", "shapJson", "psiStatus", "updateTime",
			},
			rows: [][]driver.Value{
				{
					"US", "2026-12-05", int64(5), "AAPL", "Apple", "Tech", "p6-v1",
					81.5, 86.2, 84.3, 2.45, 0.61, 0.67, "platt", -0.05,
					`{"model":"ensemble","baseValue":-0.05,"predictedValue":0.42,"items":[{"feature":"ret_20d","label":"20日趋势","value":1.2,"shap":0.35},{"feature":"sent_score","label":"个股舆情分","value":0.8,"shap":0.12}]}`,
					"ok", "2026-12-06 10:00",
				},
			},
		}
	})
	srv := &Server{DB: store.NewWithSQL(db)}

	rec := httptest.NewRecorder()
	srv.AlgoMLPredictions(rec, httptest.NewRequest(http.MethodGet, "/market/algo/ml-predictions?symbol=aapl&market=US", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var env struct {
		Code int                      `json:"code"`
		Data []map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if env.Code != 200 || len(env.Data) != 1 {
		t.Fatalf("unexpected response: %+v", env)
	}
	shapObj, ok := env.Data[0]["shap"].(map[string]interface{})
	if !ok || len(shapObj) == 0 {
		t.Fatalf("expected decoded shap object, got %+v", env.Data[0]["shap"])
	}
	items, ok := shapObj["items"].([]interface{})
	if !ok || len(items) != 2 {
		t.Fatalf("expected 2 shap items, got %+v", shapObj["items"])
	}
	if len(seen) != 1 || seen[0].args[0] != "AAPL" {
		t.Fatalf("expected normalized uppercase symbol filter AAPL, got %+v", seen)
	}
}

func TestAlgoMLEvalAndAIABDecodeBooleansAndJSON(t *testing.T) {
	db := openAlgoStubDB(t, func(query string, _ []driver.Value) algoStubResult {
		if strings.Contains(query, "FROM algo_ml_model_eval") {
			return algoStubResult{
				cols: []string{
					"market", "horizon", "modelName", "asOf", "sampleDays", "sampleRows",
					"nFolds", "purgeDays", "embargoDays", "rankIcMean", "rankIcIr",
					"sharpe", "dsr", "bhFdrP", "rawBrier", "calibratedBrier",
					"calibrationMethod", "psiMax", "psiStatus", "psiJson", "foldMetricsJson",
					"gatePassed", "gateReason", "updateTime",
				},
				rows: [][]driver.Value{
					{
						"US", int64(5), "ensemble", "2026-12-05", int64(52), int64(3200),
						int64(4), int64(5), int64(2), 0.048, 0.72,
						1.85, 0.91, 0.012, 0.245, 0.211,
						"platt", 0.08, "ok", `{"ret_20d":{"psi":0.08,"status":"ok"}}`,
						`[{"fold":1,"rankIc":0.05,"dailyExcessPct":0.12}]`,
						int64(1), "通过统计与稳定性门控", "2026-12-06 10:00",
					},
				},
			}
		}
		if strings.Contains(query, "FROM algo_ai_ab_attribution") {
			return algoStubResult{
				cols: []string{
					"market", "horizon", "asOf", "windowDays", "samplePicks", "overrideCount",
					"aiAvgExcess", "ruleAvgExcess", "deltaAlpha", "aiHitRate", "ruleHitRate",
					"tStat", "pValue", "aiDegraded", "degradeReason", "detailJson", "updateTime",
				},
				rows: [][]driver.Value{
					{
						"CN", int64(5), "2026-12-05", int64(60), int64(24), int64(14),
						-0.8, 0.6, -1.4, 42.0, 58.0,
						-2.1, 0.035, int64(1), "近24期AI覆写增量Alpha=-1.40%显著为负",
						`{"upgradeCount":8,"downgradeCount":6}`, "2026-12-06 10:00",
					},
				},
			}
		}
		return algoStubResult{}
	})
	srv := &Server{DB: store.NewWithSQL(db)}

	// Test ml-eval
	recEval := httptest.NewRecorder()
	srv.AlgoMLEval(recEval, httptest.NewRequest(http.MethodGet, "/market/algo/ml-eval?market=US&horizon=5", nil))
	var evalEnv struct {
		Data []struct {
			GatePassed  bool                   `json:"gatePassed"`
			PSIFeatures map[string]interface{} `json:"psiFeatures"`
			FoldMetrics []interface{}          `json:"foldMetrics"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recEval.Body.Bytes(), &evalEnv); err != nil {
		t.Fatalf("unmarshal ml-eval: %v", err)
	}
	if len(evalEnv.Data) != 1 || !evalEnv.Data[0].GatePassed || len(evalEnv.Data[0].FoldMetrics) != 1 || len(evalEnv.Data[0].PSIFeatures) != 1 {
		t.Fatalf("unexpected ml-eval payload: %+v", evalEnv.Data)
	}

	// Test ai-ab
	recAB := httptest.NewRecorder()
	srv.AlgoAIAB(recAB, httptest.NewRequest(http.MethodGet, "/market/algo/ai-ab?market=CN", nil))
	var abEnv struct {
		Data []struct {
			AIDegraded bool                   `json:"aiDegraded"`
			DeltaAlpha float64                `json:"deltaAlpha"`
			Detail     map[string]interface{} `json:"detail"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recAB.Body.Bytes(), &abEnv); err != nil {
		t.Fatalf("unmarshal ai-ab: %v", err)
	}
	if len(abEnv.Data) != 1 || !abEnv.Data[0].AIDegraded || abEnv.Data[0].DeltaAlpha >= 0 || len(abEnv.Data[0].Detail) == 0 {
		t.Fatalf("unexpected ai-ab payload: %+v", abEnv.Data)
	}
}

func TestAlgoMLEndpointsGracefulOnMissingTables(t *testing.T) {
	db := openAlgoStubDB(t, func(string, []driver.Value) algoStubResult {
		return algoStubResult{err: contextErrMissingTable{}}
	})
	srv := &Server{DB: store.NewWithSQL(db)}
	for _, fn := range []http.HandlerFunc{srv.AlgoMLPredictions, srv.AlgoMLEval, srv.AlgoAIAB} {
		rec := httptest.NewRecorder()
		fn(rec, httptest.NewRequest(http.MethodGet, "/market/algo/ml-eval", nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"data":[]`) {
			t.Fatalf("expected 200 empty array fallback, got %d body=%s", rec.Code, rec.Body.String())
		}
	}
}
