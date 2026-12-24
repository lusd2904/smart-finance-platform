package heatsnap

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"math"
	"strings"
	"testing"
)

func f64p(v float64) *float64 { return &v }

func TestIntradayVolumeProgressUShapedCurve(t *testing.T) {
	if got := intradayVolumeProgress(0); got != 0.18 {
		t.Fatalf("progress=0 want 0.18 floor, got %v", got)
	}
	if got := intradayVolumeProgress(0.05); got != 0.18 {
		t.Fatalf("early open progress=0.05 want 0.18 floor, got %v", got)
	}
	mid := intradayVolumeProgress(0.5)
	wantMid := math.Pow(0.5, 0.72)
	if math.Abs(mid-wantMid) > 1e-9 || mid <= 0.5 {
		t.Fatalf("midday progress=0.5 want concave %v (>0.5), got %v", wantMid, mid)
	}
	if got := intradayVolumeProgress(1.0); got != 1.0 {
		t.Fatalf("close progress=1 want 1, got %v", got)
	}
}

func TestPctRankAverageTieHandling(t *testing.T) {
	// Sorted values: [10 (idx 0), 20 (idx 1), 20 (idx 2), 30 (idx 3)]
	// Tied indices 1 and 2 must both receive average rank (1+2)/2 / 3 = 0.5
	ranks := pctRank([]float64{20, 10, 30, 20})
	if len(ranks) != 4 {
		t.Fatalf("len=%d", len(ranks))
	}
	if ranks[0] != 0.5 || ranks[3] != 0.5 {
		t.Fatalf("tied values must share exact midpoint 0.5 (no order bias): %v", ranks)
	}
	if ranks[1] != 0 || ranks[2] != 1 {
		t.Fatalf("expected min=0, max=1, got %v", ranks)
	}
}

func TestScoreRowsMissingIndicatorsRenormalizesWeightsNoOrderBias(t *testing.T) {
	// Two identical-turnover / change rows ("AAA" vs "ZZZ") with missing TurnoverRate
	// and VolumeRatio (nil): both must tie identically and not be penalized by nil=0.
	rows := []*Row{
		{Symbol: "AAA", Turnover: 1e9, ChangePct: 5.0},
		{Symbol: "ZZZ", Turnover: 1e9, ChangePct: 5.0},
		{Symbol: "MID", Turnover: 6e8, ChangePct: 2.0, TurnoverRate: f64p(4.0), VolumeRatio: f64p(3.0)},
		{Symbol: "LOW", Turnover: 5e8, ChangePct: 1.0, TurnoverRate: f64p(2.0), VolumeRatio: f64p(1.5)},
	}
	scoreRows(rows)
	if rows[0].Heat != rows[1].Heat {
		t.Fatalf("tied rows with missing indicators must get identical score (no alphabetical bias): %v vs %v", rows[0].Heat, rows[1].Heat)
	}
	// AAA and ZZZ tie at top on Turnover and |ChangePct|: avg rank (2+3)/2 / 3 = 5/6 -> 83.3
	wantTop := math.Round((5.0/6.0)*1000) / 10
	if math.Abs(rows[0].Heat-wantTop) > 0.1 {
		t.Fatalf("expected renormalized score ~%v (not penalized by nil=0), got %v", wantTop, rows[0].Heat)
	}
	if rows[3].Heat != 0 {
		t.Fatalf("lowest row across all present dims should get 0, got %v", rows[3].Heat)
	}
}

func TestFinalCoverageRequires85Percent(t *testing.T) {
	if hasFinalCoverage(84, 100) {
		t.Fatal("84/100 must NOT pass 85% final coverage threshold")
	}
	if !hasFinalCoverage(85, 100) {
		t.Fatal("85/100 must pass 85% final coverage threshold")
	}
	if hasFinalCoverage(0, 0) {
		t.Fatal("empty universe must NOT pass final coverage threshold")
	}
}

func TestIntradayActivityScalesByPace(t *testing.T) {
	// Early session (progress=0.25 -> vp=0.25^0.72≈0.3686): turnover equal to avg5*vp
	// is on exact normal pace (ratio=1.0) -> activity must be 50.0, not depressed!
	vp := intradayVolumeProgress(0.25)
	intraday := activityScore(1000*vp, 1000, 0.25, false)
	if math.Abs(intraday-50.0) > 0.1 {
		t.Fatalf("intraday on-pace activity=%v want ~50.0", intraday)
	}
	// Final session uses full avg5 (no pace scaling).
	finalLow := activityScore(1000*vp, 1000, 0.25, true)
	if finalLow >= 30.0 {
		t.Fatalf("final session with low cumulative turnover should score low, got %v", finalLow)
	}
}

func TestDivergencesTopAndBottomAreMutuallyExclusive(t *testing.T) {
	chgUp := 1.5
	chg20 := 3.0
	posHigh := 95.0
	pace := -15.0
	idxUp := IndexFact{ChangePct: &chgUp, Chg20: &chg20, Pos60: &posHigh}
	weakBreadth := Breadth{Advance: 1000, Decline: 3500, ProfitEffect: 30, BigUp: 10, BigDown: 80}
	divs := detectDivergences(idxUp, weakBreadth, TurnoverFact{Pace: &pace}, false)
	hasTop, hasBottom, hasLowVol := false, false, false
	for _, d := range divs {
		switch d {
		case "赚指数不赚钱顶背离":
			hasTop = true
		case "恐慌衰竭底背离":
			hasBottom = true
		case "缩量新高":
			hasLowVol = true
		}
	}
	if !hasTop || hasBottom || !hasLowVol {
		t.Fatalf("top divergence must NEVER co-fire with bottom divergence; got %v", divs)
	}

	// Pos60 < 90 must NOT trigger 缩量新高 even when Chg20 > 0 and volDelta < -10.
	posLow := 23.0
	idxMid := IndexFact{ChangePct: &chgUp, Chg20: &chg20, Pos60: &posLow}
	divsLowPos := detectDivergences(idxMid, Breadth{Advance: 2500, Decline: 1500, ProfitEffect: 60}, TurnoverFact{Pace: &pace}, false)
	for _, d := range divsLowPos {
		if d == "缩量新高" {
			t.Fatalf("Pos60=23 must not trigger 缩量新高, got %v", divsLowPos)
		}
	}

	chgDown := -1.5
	idxDown := IndexFact{ChangePct: &chgDown}
	strongBreadth := Breadth{Advance: 3200, Decline: 1200, ProfitEffect: 65, BigUp: 90, BigDown: 15}
	divs2 := detectDivergences(idxDown, strongBreadth, TurnoverFact{}, true)
	if len(divs2) != 1 || divs2[0] != "恐慌衰竭底背离" {
		t.Fatalf("expected only bottom divergence on index drop + strong breadth, got %v", divs2)
	}
}

type heatInspectDriver struct {
	queries     []string
	execs       []string
	deleteSizes []int64
	deleteIdx   int
}

func (d *heatInspectDriver) Connect(context.Context) (driver.Conn, error) {
	return &heatInspectConn{d: d}, nil
}
func (d *heatInspectDriver) Driver() driver.Driver { return nil }

type heatInspectConn struct{ d *heatInspectDriver }

func (c *heatInspectConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (c *heatInspectConn) Close() error                        { return nil }
func (c *heatInspectConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }
func (c *heatInspectConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	c.d.queries = append(c.d.queries, query)
	if strings.Contains(query, "FROM market_sector_daily") {
		return &heatInspectRows{
			cols: []string{"sector_name", "turn_weighted_chg", "turnover_share", "main_net_inflow", "consec_inflow_days"},
			rows: [][]driver.Value{
				{"AI", 2.0, 0.15, 500.0, int64(3)},
				{"AI", 1.0, 0.12, 200.0, int64(2)},
				{"Bank", -1.0, 0.10, -50.0, int64(0)},
			},
		}, nil
	}
	return &heatInspectRows{cols: []string{"heat_score"}}, nil
}
func (c *heatInspectConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.d.execs = append(c.d.execs, query)
	var affected int64
	if c.d.deleteIdx < len(c.d.deleteSizes) {
		affected = c.d.deleteSizes[c.d.deleteIdx]
		c.d.deleteIdx++
	}
	return driver.RowsAffected(affected), nil
}

type heatInspectRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *heatInspectRows) Columns() []string { return r.cols }
func (r *heatInspectRows) Close() error      { return nil }
func (r *heatInspectRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestEnrichSectorDailiesSingleQueryEliminatesNPlusOne(t *testing.T) {
	drv := &heatInspectDriver{}
	db := sql.OpenDB(drv)
	defer db.Close()

	rows := []*Row{
		{Symbol: "A1", Industry: "AI", Volume: 100, Turnover: 1000, ChangePct: 3.0},
		{Symbol: "A2", Industry: "AI", Volume: 100, Turnover: 1000, ChangePct: 2.0},
		{Symbol: "B1", Industry: "Bank", Volume: 100, Turnover: 1000, ChangePct: 1.0},
		{Symbol: "B2", Industry: "Bank", Volume: 100, Turnover: 1000, ChangePct: 1.0},
	}
	dailies := enrichSectorDailies(context.Background(), db, "CN", "2026-12-23", rows)
	if len(drv.queries) != 1 {
		t.Fatalf("enrichSectorDailies must run exactly 1 query (no N+1), got %d: %v", len(drv.queries), drv.queries)
	}
	byName := map[string]sectorDaily{}
	for _, d := range dailies {
		byName[d.name] = d
	}
	if byName["AI"].consecInflowDays != 4 {
		t.Fatalf("AI consecInflowDays=%d want 4 (prior 3 + 1)", byName["AI"].consecInflowDays)
	}
	if byName["Bank"].consecInflowDays != 1 {
		t.Fatalf("Bank consecInflowDays=%d want 1 (prior negative -> reset to 1)", byName["Bank"].consecInflowDays)
	}
}

func TestApplyHeatHistoryFiltersZeroRowsAndPruneIsBounded(t *testing.T) {
	drv := &heatInspectDriver{deleteSizes: []int64{5000, 5000, 5000, 5000}}
	db := sql.OpenDB(drv)
	defer db.Close()

	s := &Summary{Heat: HeatFact{Score: 60}}
	applyHeatHistory(context.Background(), db, "CN", "2026-12-23", s)
	if len(drv.queries) != 1 || !strings.Contains(drv.queries[0], "heat_score>0 AND total>0") {
		t.Fatalf("applyHeatHistory must filter heat_score>0 AND total>0, got %v", drv.queries)
	}

	// Bounded to maxBatches=3 even if every batch deletes full 5000 rows.
	deleted, err := pruneOldHeatSnapshots(context.Background(), db, "CN", "2026-11-01", 5000, 3)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 15000 || len(drv.execs) != 3 {
		t.Fatalf("expected bounded 3 batches (15000 rows), got deleted=%d execs=%d", deleted, len(drv.execs))
	}
}

func TestComputeStructureScoreAvoidsBinaryExtremesAndUSPennyNoiseFilter(t *testing.T) {
	// Indices slightly below MA20 (-0.5%) with 55% advance breadth should NOT collapse to 0.
	vsNeg := -0.5
	posMid := 48.0
	score := computeStructureScore(
		[]IndexFact{{VsMA20: &vsNeg, Pos60: &posMid}, {VsMA20: &vsNeg, Pos60: &posMid}},
		[]IndustryFact{{WeightedChange: 0.8}, {WeightedChange: -0.3}},
		Breadth{Total: 1000, Advance: 550, AdvanceRatio: 55.0},
	)
	if score <= 20 || score >= 80 {
		t.Fatalf("expected smooth intermediate structure score (not binary 0/100), got %v", score)
	}

	// US penny stock (< $1 with 9753% turnover rate) must be flagged as micro-penny noise and damped.
	penny := &Row{Symbol: "PENNY", Last: 0.038, Turnover: 8e7, ChangePct: 120, TurnoverRate: f64p(9753.0), VolumeRatio: f64p(50)}
	blueChip := &Row{Symbol: "NVDA", Last: 140.0, Turnover: 2e10, ChangePct: 4.5, TurnoverRate: f64p(2.5), VolumeRatio: f64p(1.8)}
	if !isMicroPennyNoise("US", penny) {
		t.Fatal("expected $0.038 US penny stock to be flagged as micro-penny noise")
	}
	if isMicroPennyNoise("US", blueChip) {
		t.Fatal("blue chip NVDA must not be flagged as micro-penny noise")
	}
	rows := []*Row{penny, blueChip}
	scoreRowsForMarket("US", rows)
	if penny.Heat > 35.0 {
		t.Fatalf("US penny stock heat score must be capped <= 35, got %v", penny.Heat)
	}
}
