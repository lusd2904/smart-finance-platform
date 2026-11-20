package market

import (
	"testing"
	"time"
)

func TestCombinePickScoreClosedMarket(t *testing.T) {
	factor := 70.0
	// sentiment already on 0..100 scale; 40 ≡ old market raw -2 after NormalizeSentiment
	sent := 40.0
	got := CombinePickScore(&factor, &sent, false)
	if got < 60 || got > 65 {
		t.Fatalf("unexpected closed-market score: %v", got)
	}
}

func TestExposureScaleMissingHeat(t *testing.T) {
	if g := ExposureScale(nil, nil, true); g != 1.0 {
		t.Fatalf("missing heat should be 1.0, got %v", g)
	}
}

func TestRecoFromSignalBuy(t *testing.T) {
	reco, stance := RecoFromSignal("BUY", 65)
	if reco != "买入" || stance != "偏多" {
		t.Fatalf("expected buy reco, got %s %s", reco, stance)
	}
}

func TestMergeCandidatesSkipsIndex(t *testing.T) {
	out := MergeCandidates(
		[]Candidate{{Symbol: "^GSPC", Name: "S&P", Market: "US", Category: "index"}},
		[]Candidate{{Symbol: "AAPL", Name: "Apple", Market: "US", Category: "mag7"}},
		10,
	)
	if len(out) != 1 || out[0].Symbol != "AAPL" {
		t.Fatalf("expected only AAPL, got %+v", out)
	}
}

func TestIsInSessionWeekend(t *testing.T) {
	sat, _ := time.Parse("2006-01-02 15:04:05", "2026-09-05 10:00:00")
	if IsInSession("US", sat) {
		t.Fatal("US should be closed on Saturday")
	}
}

func TestRound2NegativeAndPositive(t *testing.T) {
	cases := []struct {
		in, want float64
	}{
		{1.234, 1.23},
		{1.235, 1.24},
		{-1.234, -1.23},
		{-1.236, -1.24},
		{0.0, 0.0},
	}
	for _, tc := range cases {
		if got := round2(tc.in); got != tc.want {
			t.Fatalf("round2(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestApplyAIResultWhitelist(t *testing.T) {
	row := map[string]interface{}{"stance": "中性", "recommendation": "观望"}
	ApplyAIResult(row, map[string]interface{}{
		"stance":         "bullish_invalid",
		"recommendation": "全仓梭哈",
		"confidence":     150,
	})
	if row["stance"] != "中性" {
		t.Fatalf("invalid stance should be ignored, got %v", row["stance"])
	}
	if row["recommendation"] != "观望" {
		t.Fatalf("invalid recommendation should be ignored, got %v", row["recommendation"])
	}
	if row["confidence"] != 100 {
		t.Fatalf("confidence should clamp to 100, got %v", row["confidence"])
	}
	ApplyAIResult(row, map[string]interface{}{
		"stance":         "偏多",
		"recommendation": "买入",
		"confidence":     82,
	})
	if row["stance"] != "偏多" || row["recommendation"] != "买入" || row["confidence"] != 82 {
		t.Fatalf("valid AI fields not applied: %+v", row)
	}
}
