package factorqc

import (
	"fmt"
	"math"
	"testing"
)

func trendingPanel(nDates, nSymbols int) Panel {
	dates := make([]string, nDates)
	symbols := make([]string, nSymbols)
	industries := make([]string, nSymbols)
	caps := make([]float64, nSymbols)
	openM := make([][]float64, nDates)
	highM := make([][]float64, nDates)
	lowM := make([][]float64, nDates)
	closeM := make([][]float64, nDates)
	volM := make([][]float64, nDates)
	fundM := make([][]float64, nDates)
	for i := 0; i < nDates; i++ {
		openM[i] = make([]float64, nSymbols)
		highM[i] = make([]float64, nSymbols)
		lowM[i] = make([]float64, nSymbols)
		closeM[i] = make([]float64, nSymbols)
		volM[i] = make([]float64, nSymbols)
		fundM[i] = make([]float64, nSymbols)
		for j := 0; j < nSymbols; j++ {
			if i == 0 {
				closeM[i][j] = 100
				openM[i][j] = 99.8
			} else {
				drift := 0.001 + float64(j)*0.0008
				noise := float64((i*(j+3))%7-3) * 0.0005
				openM[i][j] = closeM[i-1][j] * (1 + noise*0.3)
				closeM[i][j] = closeM[i-1][j] * (1 + drift + noise)
			}
			hi := openM[i][j]
			if closeM[i][j] > hi {
				hi = closeM[i][j]
			}
			lo := openM[i][j]
			if closeM[i][j] < lo {
				lo = closeM[i][j]
			}
			highM[i][j] = hi * 1.01
			lowM[i][j] = lo * 0.99
			volM[i][j] = 1_000_000 + float64((i+j)*5000)
			fundM[i][j] = float64(-15 + j*2)
		}
	}
	for j := 0; j < nSymbols; j++ {
		symbols[j] = fmt.Sprintf("S%02d", j)
		if j%2 == 0 {
			industries[j] = "Tech"
		} else {
			industries[j] = "Finance"
		}
		caps[j] = 1e10 * float64(j+1)
	}
	// fix dates to be sortable unique
	for i := 0; i < nDates; i++ {
		dates[i] = fmt.Sprintf("2023-%03d", i+1)
	}
	return Panel{
		Dates: dates, Symbols: symbols, Industry: industries, MarketCap: caps,
		Open: openM, High: highM, Low: lowM, Close: closeM, Volume: volM, Fundamental: fundM,
	}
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
	rows := EvaluateFactor(mom20, p.Open, p.Close, []int{1, 5})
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
	if len(rep.Items) != 26*len(Periods) {
		t.Fatalf("expected 26 factors x %d periods = %d items, got %d", len(Periods), 26*len(Periods), len(rep.Items))
	}
	seen := map[string]bool{}
	for _, it := range rep.Items {
		seen[it.FactorKey] = true
		if it.QCStatus == "" {
			t.Fatalf("expected QCStatus populated on %s/%d", it.FactorKey, it.Horizon)
		}
	}
	wantKeys := []string{
		"score_total", "score_cs_neutral",
		"fam_trend", "fam_priceAction", "fam_momentum", "fam_breakout",
		"fam_volumeFlow", "fam_reversion", "fam_volatility", "fam_liquidity",
		"fam_fundamental", "fam_sentiment", "fam_sectorFlow",
		"mom20", "reversal5", "rsi14", "ma_spread", "vol_ratio20", "cs_mom20", "cs_vol_ratio",
		"alpha006", "alpha012", "alpha101", "a158_kmid", "a158_rsv20", "a158_corr20",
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

func TestEvaluatePruningStateMachine(t *testing.T) {
	posIC, negIC, weakIC := 0.045, -0.015, 0.002
	highT, lowT := 2.4, 0.3
	items := []Item{
		{FactorKey: "fam_trend", Family: "family", HorizonRow: HorizonRow{Horizon: 5, ICMean: &posIC, TStat: &highT, SampleDates: 30}},
		{FactorKey: "fam_momentum", Family: "family", HorizonRow: HorizonRow{Horizon: 5, ICMean: &negIC, TStat: &lowT, SampleDates: 30}},
		{FactorKey: "fam_reversion", Family: "family", HorizonRow: HorizonRow{Horizon: 5, ICMean: &weakIC, TStat: &lowT, SampleDates: 30}},
		{FactorKey: "fam_sentiment", Family: "multiSource", HorizonRow: HorizonRow{Horizon: 5, ICMean: nil, SampleDates: 5}},
	}
	hist := map[string][]HistoryPoint{
		"fam_trend|5":     {{AsOf: "2026-10-30", ICMean: &posIC, TStat: &highT}},
		"fam_momentum|5":  {{AsOf: "2026-11-24", ICMean: &negIC, TStat: &lowT}, {AsOf: "2026-12-01", ICMean: &weakIC, TStat: &lowT}},
		"fam_reversion|5": {{AsOf: "2026-10-30", ICMean: &posIC, TStat: &highT}},
	}
	out := EvaluatePruning(items, "2026-12-06", hist)
	if out[0].QCStatus != QCStatusActive || out[0].WeightMult == nil || *out[0].WeightMult <= 1.0 {
		t.Fatalf("expected boosted active fam_trend, got %+v", out[0].HorizonRow)
	}
	// 2026-11-24 and 2026-12-01 overlap within <20 business days of 2026-12-06 -> failStreak must stay 1 (decayed, not pruned).
	if out[1].QCStatus != QCStatusDecayed || out[1].FailStreak != 1 || out[1].WeightMult == nil || *out[1].WeightMult >= 1 {
		t.Fatalf("expected overlapping weak observations to remain decayed with streak=1, got %+v", out[1].HorizonRow)
	}
	if out[2].QCStatus != QCStatusDecayed || out[2].FailStreak != 1 || out[2].WeightMult == nil || *out[2].WeightMult >= 1.0 {
		t.Fatalf("expected decayed fam_reversion on single failure, got %+v", out[2].HorizonRow)
	}
	if out[3].QCStatus != QCStatusInsufficient || out[3].WeightMult == nil || *out[3].WeightMult != 1.0 {
		t.Fatalf("expected insufficient on <20 sampleDates, got %+v", out[3].HorizonRow)
	}
}

func TestNeweyWestTStatNotInflatedByNaNSlots(t *testing.T) {
	base := make([]float64, 30)
	for i := range base {
		base[i] = 0.03 + 0.04*float64((i%5)-2)/2.0
	}
	tClean, pClean := neweyWestTStat(base, 4)
	if tClean == nil || pClean == nil {
		t.Fatalf("expected valid tStat/pVal on clean series")
	}

	padded := make([]float64, 0, 240)
	for i := 0; i < 180; i++ {
		padded = append(padded, math.NaN())
	}
	padded = append(padded, base...)
	for i := 0; i < 30; i++ {
		padded = append(padded, math.NaN())
	}
	tPadded, pPadded := neweyWestTStat(padded, 4)
	if tPadded == nil || pPadded == nil {
		t.Fatalf("expected valid tStat/pVal on NaN-padded series")
	}
	if math.Abs(*tClean-*tPadded) > 1e-9 || math.Abs(*pClean-*pPadded) > 1e-9 {
		t.Fatalf("NaN padding inflated Newey-West stats: clean=(t=%v p=%v) padded=(t=%v p=%v)", *tClean, *pClean, *tPadded, *pPadded)
	}

	// Interior NaN gap must not be zero-padded into denominator either.
	withGap := append([]float64(nil), base[:15]...)
	withGap = append(withGap, math.NaN(), math.NaN(), math.NaN())
	withGap = append(withGap, base[15:]...)
	tGap, pGap := neweyWestTStat(withGap, 2)
	if tGap == nil || pGap == nil {
		t.Fatalf("expected valid tStat/pVal with interior NaN gap")
	}
	if math.Abs(*tGap) > math.Abs(*tClean)*1.5 {
		t.Fatalf("interior NaN gap unexpectedly inflated tStat: clean=%v gap=%v", *tClean, *tGap)
	}
}

func TestForwardReturnsUsesTradableOpenToClose(t *testing.T) {
	open := [][]float64{
		{100, 50},
		{105, 52}, // t+1 open for t=0
		{110, 55}, // t+1 open for t=1
		{120, 60},
	}
	closeP := [][]float64{
		{102, 51},
		{108, 54}, // t+1 close for t=0 (p=1)
		{115, 58}, // t+2 close for t=0 (p=2)
		{130, 66},
	}

	// p=1 at t=0: (Close[1] - Open[1]) / Open[1]
	fwd1 := ForwardReturns(open, closeP, 1)
	want00 := (108.0 - 105.0) / 105.0
	want01 := (54.0 - 52.0) / 52.0
	if math.Abs(fwd1[0][0]-want00) > 1e-12 || math.Abs(fwd1[0][1]-want01) > 1e-12 {
		t.Fatalf("p=1 t=0 got=(%v,%v) want=(%v,%v)", fwd1[0][0], fwd1[0][1], want00, want01)
	}
	if !isNaN(fwd1[3][0]) {
		t.Fatalf("last row must be NaN for p=1, got %v", fwd1[3][0])
	}

	// p=2 at t=0: (Close[2] - Open[1]) / Open[1]
	fwd2 := ForwardReturns(open, closeP, 2)
	want20 := (115.0 - 105.0) / 105.0
	if math.Abs(fwd2[0][0]-want20) > 1e-12 {
		t.Fatalf("p=2 t=0 got=%v want=%v", fwd2[0][0], want20)
	}
	if !isNaN(fwd2[2][0]) || !isNaN(fwd2[3][0]) {
		t.Fatalf("tail rows must be NaN for p=2, got row2=%v row3=%v", fwd2[2][0], fwd2[3][0])
	}

	// Missing open produces NaN (never silently reverts to Close[t])
	openMissing := [][]float64{{100, 50}, {math.NaN(), 0}, {110, 55}}
	fwdMissing := ForwardReturns(openMissing, closeP[:3], 1)
	if !isNaN(fwdMissing[0][0]) || !isNaN(fwdMissing[0][1]) {
		t.Fatalf("missing/non-positive Open[t+1] must yield NaN, got %v", fwdMissing[0])
	}
}

func TestEvaluatePruningNonOverlappingAndRecoveryBreaksStreak(t *testing.T) {
	negIC := -0.015
	strongIC := 0.045
	lowT := 0.2
	highT := 2.5

	// 1) Three truly non-overlapping weak monthly observations (>=20 bdays apart) -> pruned
	item := Item{FactorKey: "fam_momentum", Family: "family", HorizonRow: HorizonRow{Horizon: 5, ICMean: &negIC, TStat: &lowT, SampleDates: 30}}
	histPrune := map[string][]HistoryPoint{
		"fam_momentum|5": {
			{AsOf: "2026-09-25", ICMean: &negIC, TStat: &lowT},
			{AsOf: "2026-10-28", ICMean: &negIC, TStat: &lowT},
		},
	}
	outPrune := EvaluatePruning([]Item{item}, "2026-12-04", histPrune)
	if outPrune[0].QCStatus != QCStatusPruned || outPrune[0].FailStreak != 3 || outPrune[0].WeightMult == nil || *outPrune[0].WeightMult != 0 {
		t.Fatalf("expected pruned after 3 non-overlapping weak periods, got %+v", outPrune[0].HorizonRow)
	}

	// 2) Intervening strong observation breaks consecutive failure streak even if older weak period >=20 bdays ago
	histRecovered := map[string][]HistoryPoint{
		"fam_momentum|5": {
			{AsOf: "2026-09-25", ICMean: &negIC, TStat: &lowT},
			{AsOf: "2026-10-28", ICMean: &negIC, TStat: &lowT},
			{AsOf: "2026-11-20", ICMean: &strongIC, TStat: &highT},
		},
	}
	outRec := EvaluatePruning([]Item{item}, "2026-12-04", histRecovered)
	if outRec[0].QCStatus == QCStatusPruned || outRec[0].FailStreak != 1 {
		t.Fatalf("intervening strong period must break fail streak, got %+v", outRec[0].HorizonRow)
	}

	// 3) Future history entries (> asOf) and overlapping daily weak runs do not inflate streak or rolling IC
	histFutureAndOverlap := map[string][]HistoryPoint{
		"fam_momentum|5": {
			{AsOf: "2026-12-01", ICMean: &negIC, TStat: &lowT},
			{AsOf: "2026-12-02", ICMean: &negIC, TStat: &lowT},
			{AsOf: "2026-12-03", ICMean: &negIC, TStat: &lowT},
			{AsOf: "2026-12-10", ICMean: &negIC, TStat: &lowT}, // future date > asOf
		},
	}
	outOver := EvaluatePruning([]Item{item}, "2026-12-04", histFutureAndOverlap)
	if outOver[0].QCStatus != QCStatusDecayed || outOver[0].FailStreak != 1 {
		t.Fatalf("overlapping daily runs / future dates must not prune, got %+v", outOver[0].HorizonRow)
	}
}

func TestRanksAverageTieHandling(t *testing.T) {
	r := ranks([]float64{10, 20, 20, 30})
	if r[0] != 1 || r[1] != 2.5 || r[2] != 2.5 || r[3] != 4 {
		t.Fatalf("expected average tie ranks [1 2.5 2.5 4], got %v", r)
	}
}

func TestFactorQCPeriodsAreCanonical1D5D10D(t *testing.T) {
	want := []int{1, 5, 10}
	if len(Periods) != len(want) {
		t.Fatalf("Periods=%v want %v", Periods, want)
	}
	for i, w := range want {
		if Periods[i] != w {
			t.Fatalf("Periods[%d]=%d want %d (must not expose phantom 20D)", i, Periods[i], w)
		}
	}
	rep := ComputeReport(trendingPanel(40, 10), "US")
	for _, it := range rep.Items {
		if it.Horizon == 20 {
			t.Fatalf("ComputeReport must never emit phantom 20D horizon: %+v", it)
		}
	}
}
