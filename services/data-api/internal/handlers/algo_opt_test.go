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

func algoOptCall(t *testing.T, fn algoStubHandler, path string) map[string]interface{} {
	t.Helper()
	var result map[string]interface{}
	t.Run(path, func(st *testing.T) {
		db := openAlgoStubDB(st, fn)
		srv := &Server{DB: store.NewWithSQL(db)}
		rec := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, path, nil)
		if strings.Contains(path, "event-clusters") {
			srv.AlgoEventClusters(rec, request)
		}
		if strings.Contains(path, "ml-eval") {
			srv.AlgoMLEval(rec, request)
		}
		if strings.Contains(path, "ml-predictions") {
			srv.AlgoMLPredictions(rec, request)
		}
		var env struct {
			Data []map[string]interface{} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			st.Fatalf("decode %s: %v (%s)", path, err, rec.Body.String())
		}
		if len(env.Data) > 0 {
			result = env.Data[0]
		}
	})
	return result
}

func TestAlgoEventClustersExtendedAndLegacy(t *testing.T) {
	newCalls := 0
	row := algoOptCall(t, func(query string, _ []driver.Value) algoStubResult {
		newCalls++
		if strings.Contains(query, "FROM sentiment_event_cluster") {
			if !strings.Contains(query, "COALESCE(ei2.revoked, 0) = 0") {
				t.Errorf("cluster query missing revoked filter: %s", query)
			}
			return algoStubResult{cols: []string{"clusterId", "sourcesJson", "absaVersion"}, rows: [][]driver.Value{{int64(1), `[]`, int64(3)}}}
		}
		if !strings.Contains(query, "COALESCE(revoked, 0) = 0") {
			t.Errorf("impact query missing revoked filter: %s", query)
		}
		return algoStubResult{cols: []string{"clusterId", "symbol", "highRisk", "analysisVersion"}, rows: [][]driver.Value{{int64(1), "AAPL", int64(0), int64(4)}}}
	}, "/market/algo/event-clusters?highRiskOnly=1")
	if row["absaVersion"] != float64(3) || len(row["entityImpacts"].([]interface{})) != 1 || row["hasHighRisk"] != false {
		t.Fatalf("unexpected cluster result: %#v", row)
	}
	impact := row["entityImpacts"].([]interface{})[0].(map[string]interface{})
	if impact["analysisVersion"] != float64(4) || newCalls != 2 {
		t.Fatalf("analysisVersion/filter missing: %#v calls=%d", impact, newCalls)
	}

	legacyCalls := 0
	legacy := algoOptCall(t, func(query string, _ []driver.Value) algoStubResult {
		legacyCalls++
		if strings.Contains(query, "absa_attempts") || strings.Contains(query, "revoked") || strings.Contains(query, "analysis_version") {
			return algoStubResult{err: &mysql.MySQLError{Number: 1054, Message: "Unknown column 'revoked'"}}
		}
		if strings.Contains(query, "FROM sentiment_entity_impact") {
			return algoStubResult{cols: []string{"clusterId", "symbol", "highRisk"}, rows: [][]driver.Value{{int64(7), "AAPL", int64(1)}}}
		}
		return algoStubResult{cols: []string{"clusterId", "sourcesJson"}, rows: [][]driver.Value{{int64(7), `[]`}}}
	}, "/market/algo/event-clusters")
	if legacy["clusterId"] != float64(7) || legacyCalls != 4 || legacy["hasHighRisk"] != true {
		t.Fatalf("legacy fallback failed: %#v calls=%d", legacy, legacyCalls)
	}
}

func TestAlgoMLExtensionsAndLegacyFallback(t *testing.T) {
	eval := algoOptCall(t, func(query string, _ []driver.Value) algoStubResult {
		if !strings.Contains(query, "net_top5_excess") {
			t.Errorf("eval missing net fields: %s", query)
		}
		return algoStubResult{cols: []string{"netTop5Excess", "pitVerified", "sensitivityJson", "regimeMetricsJson", "gatePassed", "psiJson", "foldMetricsJson"}, rows: [][]driver.Value{{0.12, int64(1), `{"cost":1}`, `{"bull":2}`, int64(1), `{}`, `[]`}}}
	}, "/market/algo/ml-eval")
	if eval["netTop5Excess"] != float64(0.12) || eval["pitVerified"] != true || eval["sensitivity"].(map[string]interface{})["cost"] != float64(1) || eval["regimeMetrics"].(map[string]interface{})["bull"] != float64(2) {
		t.Fatalf("unexpected eval: %#v", eval)
	}
	pred := algoOptCall(t, func(query string, _ []driver.Value) algoStubResult {
		if !strings.Contains(query, "universe_version") || !strings.Contains(query, "shadow_mode") {
			t.Errorf("predictions missing extension fields: %s", query)
		}
		return algoStubResult{cols: []string{"universeVersion", "costModelVersion"}, rows: [][]driver.Value{{"u2", "c3"}}}
	}, "/market/algo/ml-predictions")
	if pred["universeVersion"] != "u2" || pred["costModelVersion"] != "c3" {
		t.Fatalf("unexpected prediction: %#v", pred)
	}

	legacyEvalCalls, legacyPredCalls := 0, 0
	legacyEval := algoOptCall(t, func(query string, _ []driver.Value) algoStubResult {
		legacyEvalCalls++
		if strings.Contains(query, "net_top5_excess") {
			return algoStubResult{err: &mysql.MySQLError{Number: 1054, Message: "Unknown column 'net_top5_excess'"}}
		}
		return algoStubResult{cols: []string{"gatePassed", "psiJson", "foldMetricsJson"}, rows: [][]driver.Value{{int64(0), `{}`, `[]`}}}
	}, "/market/algo/ml-eval")
	legacyPred := algoOptCall(t, func(query string, _ []driver.Value) algoStubResult {
		legacyPredCalls++
		if strings.Contains(query, "universe_version") {
			return algoStubResult{err: &mysql.MySQLError{Number: 1054, Message: "Unknown column 'universe_version'"}}
		}
		return algoStubResult{cols: []string{"shapJson"}, rows: [][]driver.Value{{`{}`}}}
	}, "/market/algo/ml-predictions")
	if legacyEval == nil || legacyPred == nil || legacyEvalCalls != 2 || legacyPredCalls != 2 {
		t.Fatalf("ML legacy fallback failed: eval=%#v/%d pred=%#v/%d", legacyEval, legacyEvalCalls, legacyPred, legacyPredCalls)
	}
}
