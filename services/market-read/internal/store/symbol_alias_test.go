package store

import (
	"database/sql"
	"testing"
)

func TestPriceSymbolAliasesHK(t *testing.T) {
	aliases := priceSymbolAliases("00700", "HK")
	want := map[string]bool{"00700": true, "0700.HK": true, "700": true}
	for item := range want {
		found := false
		for _, alias := range aliases {
			if alias == item {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("missing alias %s in %v", item, aliases)
		}
	}
}

func TestMapClosesByAlias(t *testing.T) {
	mapped := mapClosesByAlias([]string{"00700"}, map[string]float64{"0700.HK": 320.5}, "HK")
	if mapped["00700"] != 320.5 {
		t.Fatalf("00700=%v", mapped["00700"])
	}
}

func TestCleanLastTreatsZeroAsMissing(t *testing.T) {
	if cleanLast(sql.NullFloat64{Float64: 0, Valid: true}) != nil {
		t.Fatal("zero last should be missing")
	}
	got := cleanLast(sql.NullFloat64{Float64: 191.2, Valid: true})
	if got != 191.2 {
		t.Fatalf("got %v", got)
	}
}

func TestPriceSymbolAliasesCNNoCrossExchangeCollision(t *testing.T) {
	shAliases := priceSymbolAliases("000001.SH", "CN")
	for _, a := range shAliases {
		if a == "000001" || a == "000001.SZ" {
			t.Fatalf("000001.SH must never alias to Ping An Bank (%q): %v", a, shAliases)
		}
	}
	mapped := mapClosesByAlias([]string{"000001.SH"}, map[string]float64{"000001": 11.2, "000001.SZ": 11.2}, "CN")
	if _, hit := mapped["000001.SH"]; hit {
		t.Fatalf("000001.SH must not pick up 000001.SZ close: %v", mapped)
	}
}
