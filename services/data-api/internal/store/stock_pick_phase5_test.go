package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"math"
	"testing"
	"time"
)

func TestAttachPickFactorMetadataKeepsPhase5Fields(t *testing.T) {
	item := map[string]interface{}{}
	attachPickFactorMetadata(item, "{\"mlUncertainty\":0.4,\"mlCiLow\":-1,\"mlCiHigh\":2,\"predUncertainty\":0.5,\"predCiLow\":-2,\"predCiHigh\":3,\"piotroskiFScore\":8,\"accruals\":0.2,\"smartMoneyScore\":0.7,\"microScore\":0.8,\"filingDiff\":{\"textChangeScore\":0.4},\"filingRiskToneDelta\":-0.3,\"macroDefenseActive\":true,\"falsificationTriggers\":[\"x\"]}")
	ml := item["ml"].(map[string]interface{})
	for _, key := range []string{"mlUncertainty", "mlCiLow", "mlCiHigh", "predUncertainty", "predCiLow", "predCiHigh"} {
		if _, ok := ml[key]; !ok {
			t.Errorf("missing ml.%s: %#v", key, ml)
		}
	}
	for _, key := range []string{"piotroskiFScore", "accruals", "smartMoneyScore", "microScore", "filingDiff", "filingRiskToneDelta", "macroDefenseActive", "falsificationTriggers"} {
		if _, ok := item[key]; !ok {
			t.Errorf("missing top-level %s: %#v", key, item)
		}
	}
}

func TestStockPickNegativeRoundingAndUTCTimezone(t *testing.T) {
	// 1. Negative pickScore rounding via math.Round(v*10)/10
	db := sql.OpenDB(streakConnector{query: func(q string, args []driver.NamedValue) (driver.Rows, error) {
		return &streakRows{count: 22, rows: [][]driver.Value{
			{"NEG", "US", "NegCo", int64(1), nil, nil, nil, float64(-1.46), "观察", "中性", nil, nil, nil, nil, nil, nil, nil, "rule", "{}", "", "", int64(0)},
			{"POS", "US", "PosCo", int64(2), nil, nil, nil, float64(85.66), "买入", "偏多", nil, nil, nil, nil, nil, nil, nil, "rule", "{}", "", "", int64(0)},
		}}, nil
	}})
	defer db.Close()
	items, err := (&DB{sql: db}).stockPickItems(context.Background(), 1, "US")
	if err != nil || len(items) != 2 {
		t.Fatalf("items=%v err=%v", items, err)
	}
	if got := items[0]["pickScore"].(float64); math.Abs(got-(-1.5)) > 1e-9 {
		t.Fatalf("expected -1.46 rounded to -1.5, got %v", got)
	}
	if got := items[1]["pickScore"].(float64); math.Abs(got-85.7) > 1e-9 {
		t.Fatalf("expected 85.66 rounded to 85.7, got %v", got)
	}

	// 2. fmtBJ and pickVersionLabel treat DB DATETIME wall clock as UTC regardless of driver loc
	shLoc, _ := time.LoadLocation("Asia/Shanghai")
	utcRun := time.Date(2026, 12, 23, 21, 30, 0, 0, time.UTC)
	shParsedRun := time.Date(2026, 12, 23, 21, 30, 0, 0, shLoc) // driver parsed UTC wall clock with loc=Asia/Shanghai

	wantBJ := "2026-12-24 05:30:00"
	if got := fmtBJ(sql.NullTime{Time: utcRun, Valid: true}); got != wantBJ {
		t.Fatalf("fmtBJ(UTC)=%v want %s", got, wantBJ)
	}
	if got := fmtBJ(sql.NullTime{Time: shParsedRun, Valid: true}); got != wantBJ {
		t.Fatalf("fmtBJ(shParsed)=%v want %s", got, wantBJ)
	}

	wantUSLabel := "收盘 16:30（纽约）"
	if got := pickVersionLabel(pickRun{Market: "US", Session: "close", RunTime: sql.NullTime{Time: utcRun, Valid: true}}); got != wantUSLabel {
		t.Fatalf("pickVersionLabel(UTC)=%q want %q", got, wantUSLabel)
	}
	if got := pickVersionLabel(pickRun{Market: "US", Session: "close", RunTime: sql.NullTime{Time: shParsedRun, Valid: true}}); got != wantUSLabel {
		t.Fatalf("pickVersionLabel(shParsed)=%q want %q", got, wantUSLabel)
	}
}
