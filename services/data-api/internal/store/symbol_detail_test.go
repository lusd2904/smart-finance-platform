package store

import (
	"context"
	"testing"
)

func TestSymbolSentimentCandidatesAndSilentFallback(t *testing.T) {
	hk := symbolSentimentCandidates("700", "HK")
	wantHK := map[string]bool{"700": true, "0700.HK": true, "0700": true, "00700": true, "00700.HK": true}
	for k := range wantHK {
		found := false
		for _, got := range hk {
			if got == k {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing HK candidate %q in %v", k, hk)
		}
	}

	us := symbolSentimentCandidates("aapl.us", "US")
	if len(us) < 2 || us[0] != "AAPL.US" {
		t.Fatalf("unexpected US candidates: %v", us)
	}

	var nilDB *DB
	if got, err := nilDB.SymbolAlgoSentiment(context.Background(), "AAPL", "US"); err != nil || got != nil {
		t.Fatalf("nil DB should degrade silently, got=%v err=%v", got, err)
	}
	emptyDB := &DB{}
	if got, err := emptyDB.SymbolAlgoSentiment(context.Background(), "", "US"); err != nil || got != nil {
		t.Fatalf("empty symbol should degrade silently, got=%v err=%v", got, err)
	}
}
