package factorqc

import (
	"fmt"
	"testing"
)

func trendingPanel(nDates, nSymbols int) Panel {
	dates := make([]string, nDates)
	symbols := make([]string, nSymbols)
	closeM := make([][]float64, nDates)
	volM := make([][]float64, nDates)
	for i := 0; i < nDates; i++ {
		dates[i] = fmt.Sprintf("2023-01-%02d", i+1)
		if i >= 31 {
			dates[i] = fmt.Sprintf("2023-02-%02d", i-30)
		}
		if i >= 59 {
			dates[i] = fmt.Sprintf("2023-03-%02d", i-58)
		}
		closeM[i] = make([]float64, nSymbols)
		volM[i] = make([]float64, nSymbols)
		for j := 0; j < nSymbols; j++ {
			if i == 0 {
				closeM[i][j] = 100
			} else {
				drift := 0.001 + float64(j)*0.0008
				noise := float64((i*(j+3))%7-3) * 0.0005
				closeM[i][j] = closeM[i-1][j] * (1 + drift + noise)
			}
			volM[i][j] = 1_000_000
			if j == 0 && i == 0 {
				symbols[j] = fmt.Sprintf("S%02d", j)
			}
		}
	}
	for j := 0; j < nSymbols; j++ {
		symbols[j] = fmt.Sprintf("S%02d", j)
	}
	// fix dates to be sortable unique
	for i := 0; i < nDates; i++ {
		dates[i] = fmt.Sprintf("2023-%03d", i+1)
	}
	return Panel{Dates: dates, Symbols: symbols, Close: closeM, Volume: volM}
}

func TestKlinesToPanelAlignsDates(t *testing.T) {
	p := KlinesToPanel(map[string][]struct {
		Date   string
		Close  float64
		Volume float64
	}{
		"AAA": {{"2024-01-02", 10, 100}, {"2024-01-03", 11, 110}},
		"BBB": {{"2024-01-03", 20, 200}, {"2024-01-04", 21, 210}},
	})
	if len(p.Symbols) != 2 || p.Symbols[0] != "AAA" {
		t.Fatalf("symbols %v", p.Symbols)
	}
	// date 2024-01-03 is index 1
	if p.Close[1][0] != 11 {
		t.Fatalf("AAA on 01-03 = %v", p.Close[1][0])
	}
	if !isNaN(p.Close[0][1]) {
		t.Fatalf("BBB on 01-02 should be missing")
	}
	if p.Volume[1][1] != 200 {
		t.Fatalf("BBB volume %v", p.Volume[1][1])
	}
}

func isNaN(v float64) bool { return v != v }

func TestMomentumICPositiveOnTrendingPanel(t *testing.T) {
	p := trendingPanel(80, 20)
	mom20 := pctChange(p.Close, 20)
	rows := EvaluateFactor(mom20, p.Close, []int{1, 5})
	var h1 *HorizonRow
	for i := range rows {
		if rows[i].Horizon == 1 {
			h1 = &rows[i]
		}
	}
	if h1 == nil {
		t.Fatal("missing horizon 1")
	}
	if h1.SampleDates < 20 {
		t.Fatalf("sampleDates %d", h1.SampleDates)
	}
	if h1.ICMean == nil || *h1.ICMean <= 0.3 {
		t.Fatalf("icMean %v", h1.ICMean)
	}
	if h1.IR == nil || *h1.IR <= 0 {
		t.Fatalf("ir %v", h1.IR)
	}
	if len(h1.Quantiles) == 0 {
		t.Fatal("expected quantiles")
	}
	if h1.Spread == nil || *h1.Spread <= 0 {
		t.Fatalf("spread %v", h1.Spread)
	}
}

func TestComputeReportRejectsSmallCrossSection(t *testing.T) {
	p := trendingPanel(10, 3)
	rep := ComputeReport(p, "US")
	if rep.OK {
		t.Fatal("expected insufficient universe")
	}
}

func TestEvaluateFactorIncludesNeweyWestTurnoverAndScoreTotal(t *testing.T) {
	p := trendingPanel(80, 12)
	rep := ComputeReport(p, "US")
	if !rep.OK {
		t.Fatalf("expected OK report, msg=%s", rep.Message)
	}
	var foundScoreTotal, foundMom bool
	for _, it := range rep.Items {
		if it.FactorKey == "score_total" {
			foundScoreTotal = true
			if it.Horizon == 5 && (it.TStat == nil || it.PValue == nil || it.Turnover == nil) {
				t.Fatalf("score_total missing NeweyWest/Turnover stats: %+v", it)
			}
		}
		if it.FactorKey == "mom20" && it.Horizon == 5 {
			foundMom = true
			if it.TStat == nil || it.PValue == nil {
				t.Fatalf("mom20 missing NeweyWest stats: %+v", it)
			}
			if it.Turnover == nil || *it.Turnover < 0 || *it.Turnover > 1 {
				t.Fatalf("unexpected turnover %v", it.Turnover)
			}
		}
	}
	if !foundScoreTotal || !foundMom {
		t.Fatalf("missing expected factors: scoreTotal=%v mom20=%v", foundScoreTotal, foundMom)
	}
}

func TestComputeReportWithWeightsCoversAll8FamiliesAndRespectsCustomWeights(t *testing.T) {
	p := trendingPanel(80, 12)
	rep := ComputeReport(p, "US")
	if len(rep.Items) != 16*len(Periods) {
		t.Fatalf("expected 16 factors x %d periods = %d items, got %d", len(Periods), 16*len(Periods), len(rep.Items))
	}
	seen := map[string]bool{}
	for _, it := range rep.Items {
		seen[it.FactorKey] = true
	}
	wantKeys := []string{
		"score_total", "fam_trend", "fam_priceAction", "fam_momentum", "fam_breakout",
		"fam_volumeFlow", "fam_reversion", "fam_volatility", "fam_liquidity",
		"mom20", "reversal5", "rsi14", "ma_spread", "vol_ratio20", "cs_mom20", "cs_vol_ratio",
	}
	for _, k := range wantKeys {
		if !seen[k] {
			t.Fatalf("missing factor key %q in ComputeReport items", k)
		}
	}

	defaultPanels := computeCorePanels(p, "US", nil)
	customPanels := computeCorePanels(p, "US", map[string]float64{
		"trend": 0.05, "priceAction": 0.05, "momentum": 0.05, "breakout": 0.05,
		"volumeFlow": 0.05, "reversion": 0.55, "volatility": 0.15, "liquidity": 0.05,
	})
	lastRow := len(p.Dates) - 1
	diff := false
	for j := range p.Symbols {
		a := defaultPanels["score_total"][lastRow][j]
		b := customPanels["score_total"][lastRow][j]
		if !isNaN(a) && !isNaN(b) && a != b {
			diff = true
			break
		}
	}
	if !diff {
		t.Fatal("expected custom factor weights to change score_total panel values")
	}
}

func TestRanksAverageTieHandling(t *testing.T) {
	r := ranks([]float64{10, 20, 20, 30})
	if r[0] != 1 || r[1] != 2.5 || r[2] != 2.5 || r[3] != 4 {
		t.Fatalf("expected average tie ranks [1 2.5 2.5 4], got %v", r)
	}
}
