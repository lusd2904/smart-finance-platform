package jobs

import (
	"context"
	"errors"
	"math"
	"testing"
)

func TestDiffP5CosineAndChangeScore(t *testing.T) {
	identical := diffP5Cosine("Revenue increased and operating profit improved.", "Revenue increased and operating profit improved.")
	changed := diffP5Cosine("Revenue increased and operating profit improved.", "Litigation risk and impairment loss increased.")
	if identical < 0.999 || changed < 0 || changed >= identical {
		t.Fatalf("unexpected cosine values identical=%f changed=%f", identical, changed)
	}
	cosine, score, _ := diffP5Metrics("same filing text", "different filing content")
	if cosine < 0 || cosine > 1 || math.Abs(score-(1-cosine)*100) > 1e-9 {
		t.Fatalf("invalid similarity/change score %f/%f", cosine, score)
	}
}

func TestDiffP5RiskToneDelta(t *testing.T) {
	_, _, delta := diffP5Metrics("Revenue grew and profit improved.", "Revenue declined; litigation, risk and impairment loss increased.")
	if delta <= 0 {
		t.Fatalf("expected increased risk tone, got %f", delta)
	}
	_, _, reverse := diffP5Metrics("risk litigation loss", "revenue growth")
	if reverse >= 0 {
		t.Fatalf("expected reduced risk tone, got %f", reverse)
	}
}

func TestDiffP5MissingDatabaseDegradesGracefully(t *testing.T) {
	out, err := ComputeAndSaveFilingDiff(context.Background(), nil, "US", "AAPL", "2026-12-01", "2026-09-01", "10-Q", "2026-12-10", "old filing", "new filing")
	if err != nil || out["skipped"] != true || out["text_change_score"] == nil {
		t.Fatalf("expected computed skipped result, got out=%v err=%v", out, err)
	}
}

func TestDiffP5OnlyMissingTableIsOptional(t *testing.T) {
	if !diffP5MissingTable(errors.New("Error 1146: table doesn't exist")) {
		t.Fatal("table not exist classification expected")
	}
	if diffP5MissingTable(errors.New("Error 1054: unknown column")) {
		t.Fatal("unknown-column errors must be returned to the caller")
	}
}
