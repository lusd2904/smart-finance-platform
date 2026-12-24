package cron

import (
	"testing"
	"time"
)

func shanghai(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func mustParse(t *testing.T, expr string, loc *time.Location) *Schedule {
	t.Helper()
	s, err := Parse(expr, loc)
	if err != nil {
		t.Fatalf("parse %q: %v", expr, err)
	}
	return s
}

func TestParseRejectsWrongFieldCount(t *testing.T) {
	_, err := Parse("0 15 * * *", shanghai(t))
	if err == nil {
		t.Fatal("expected error for 5-field cron")
	}
}

func TestParseRejectsLW(t *testing.T) {
	if _, err := Parse("0 0 0 L * ?", shanghai(t)); err == nil {
		t.Fatal("expected error for L")
	}
}

func TestNextEveryNMinutesShanghai(t *testing.T) {
	loc := shanghai(t)
	s := mustParse(t, "0 0/15 * * * ?", loc)
	from := time.Date(2026, 9, 8, 10, 7, 30, 0, loc)
	got := s.Next(from)
	want := time.Date(2026, 9, 8, 10, 15, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("next=%s want=%s", got, want)
	}
}

func TestNextHourlyAtMinuteShanghai(t *testing.T) {
	loc := shanghai(t)
	s := mustParse(t, "0 15 * * * ?", loc)
	from := time.Date(2026, 9, 8, 10, 15, 0, 0, loc)
	got := s.Next(from)
	want := time.Date(2026, 9, 8, 11, 15, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("next=%s want=%s", got, want)
	}
}

func TestNextDailyClockShanghai(t *testing.T) {
	loc := shanghai(t)
	s := mustParse(t, "0 30 5 * * ?", loc)
	from := time.Date(2026, 9, 8, 4, 0, 0, 0, loc)
	got := s.Next(from)
	want := time.Date(2026, 9, 8, 5, 30, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("next=%s want=%s", got, want)
	}
	from = time.Date(2026, 9, 8, 5, 30, 0, 0, loc)
	got = s.Next(from)
	want = time.Date(2026, 9, 9, 5, 30, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("next after fire=%s want=%s", got, want)
	}
}

func TestNextHourList(t *testing.T) {
	loc := shanghai(t)
	s := mustParse(t, "0 50 7,8,21 * * ?", loc)
	from := time.Date(2026, 9, 8, 8, 51, 0, 0, loc)
	got := s.Next(from)
	want := time.Date(2026, 9, 8, 21, 50, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("next=%s want=%s", got, want)
	}
}

func TestAnalysisJobCronsParse(t *testing.T) {
	loc := shanghai(t)
	exprs := []string{
		"0 30 5 * * ?",
		"0 15 * * * ?",
		"0 0/30 * * * ?",
		"0 0/15 * * * ?",
		"0 5 7 * * ?",
		"0 5 8 * * ?",
		"0 5 21 * * ?",
		"0 0/5 * * * ?",
		"0 25 7 * * ?",
		"0 25 8 * * ?",
		"0 25 21 * * ?",
		"0 50 7,8,21 * * ?",
		"0 0/10 * * * ?",
	}
	from := time.Date(2026, 9, 8, 12, 0, 0, 0, loc)
	for _, expr := range exprs {
		s := mustParse(t, expr, loc)
		next := s.Next(from)
		if next.IsZero() {
			t.Fatalf("%q produced no next fire", expr)
		}
		if next.Location().String() != "Asia/Shanghai" {
			t.Fatalf("%q next location=%s", expr, next.Location())
		}
	}
}

func TestUTCVsShanghaiSameExpression(t *testing.T) {
	expr := "0 25 7 * * ?"
	sh := mustParse(t, expr, shanghai(t))
	utc := mustParse(t, expr, time.UTC)
	fromSH := time.Date(2026, 9, 8, 0, 0, 0, 0, shanghai(t))
	fromUTC := time.Date(2026, 9, 8, 0, 0, 0, 0, time.UTC)
	gotSH := sh.Next(fromSH)
	gotUTC := utc.Next(fromUTC)
	if gotSH.Hour() != 7 || gotSH.Minute() != 25 {
		t.Fatalf("shanghai wall clock = %s", gotSH)
	}
	if gotUTC.Hour() != 7 || gotUTC.Minute() != 25 {
		t.Fatalf("utc wall clock = %s", gotUTC)
	}
	if gotSH.Equal(gotUTC) {
		t.Fatal("Asia/Shanghai and UTC next times should differ for the same wall-clock cron")
	}
}

func TestPrevOrEqual(t *testing.T) {
	loc := shanghai(t)
	s := mustParse(t, "0 0/5 * * * ?", loc)
	from := time.Date(2026, 9, 8, 10, 7, 0, 0, loc)
	prev := s.PrevOrEqual(from, time.Hour)
	want := time.Date(2026, 9, 8, 10, 5, 0, 0, loc)
	if !prev.Equal(want) {
		t.Fatalf("prev=%s want=%s", prev, want)
	}
}

func TestNamedMonthsAndWeekdays(t *testing.T) {
	loc := shanghai(t)
	s := mustParse(t, "0 0 9 ? JAN-MAR MON-FRI", loc)
	// 2026-01-03 is Saturday -> next match is Monday 2026-01-05 09:00
	from := time.Date(2026, 1, 3, 12, 0, 0, 0, loc)
	got := s.Next(from)
	want := time.Date(2026, 1, 5, 9, 0, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("got=%s want=%s", got, want)
	}
}

func TestDSTFallBackStrictlyAfterFrom(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip(err)
	}
	s := mustParse(t, "0 0/15 * * * ?", ny)
	// 2026-11-01 01:30 EST (-05:00) is the second occurrence of 01:30.
	from := time.Date(2026, 11, 1, 1, 30, 0, 0, time.FixedZone("EST", -5*3600)).In(ny)
	for i := 0; i < 6; i++ {
		next := s.Next(from)
		if !next.After(from) {
			t.Fatalf("Next did not strictly advance across DST fall-back: from=%s next=%s", from, next)
		}
		from = next
	}
}

func TestSaturdayJob161CronAndQuestionMark(t *testing.T) {
	// jobId=161: "0 0 1 ? * 7" -> every Saturday 01:00 UTC (= 09:00 Asia/Shanghai)
	sNum := mustParse(t, "0 0 1 ? * 7", time.UTC)
	sName := mustParse(t, "0 0 1 ? * SAT", time.UTC)
	sStarDom := mustParse(t, "0 0 1 * * 7", time.UTC)

	expectedSaturdays := []time.Time{
		time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC),
		time.Date(2027, 1, 2, 1, 0, 0, 0, time.UTC),
	}
	cursor := time.Date(2026, 12, 5, 1, 0, 4, 0, time.UTC) // Saturday 09:00:04 CST
	for _, want := range expectedSaturdays {
		gotNum := sNum.Next(cursor)
		gotName := sName.Next(cursor)
		gotStar := sStarDom.Next(cursor)
		if !gotNum.Equal(want) || !gotName.Equal(want) || !gotStar.Equal(want) {
			t.Fatalf("from=%s got num=%s name=%s star=%s want=%s", cursor, gotNum, gotName, gotStar, want)
		}
		if gotNum.Weekday() != time.Saturday {
			t.Fatalf("expected Saturday, got %s (%s)", gotNum, gotNum.Weekday())
		}
		cursor = gotNum
	}

	// From Friday 2026-12-25 17:19:10 UTC -> next fire is Saturday 2026-12-26 01:00:00 UTC
	fri := time.Date(2026, 12, 25, 17, 19, 10, 0, time.UTC)
	wantNext := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	if got := sNum.Next(fri); !got.Equal(wantNext) {
		t.Fatalf("next from Friday=%s want=%s", got, wantNext)
	}
}

func TestNamedWednesdayAndJulyAndWrapAroundDow(t *testing.T) {
	// Previously rejected by naive strings.ContainsAny(p, "LW#") because WED has W and JUL has L.
	sWed := mustParse(t, "0 0 9 ? * WED", time.UTC)
	// 2026-12-25 is Friday -> next Wednesday is 2026-12-30 09:00 UTC.
	gotWed := sWed.Next(time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC))
	wantWed := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	if !gotWed.Equal(wantWed) {
		t.Fatalf("WED next=%s want=%s", gotWed, wantWed)
	}

	sJul := mustParse(t, "0 0 9 ? JUL WED", time.UTC)
	gotJul := sJul.Next(time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC))
	// 2026-07-01 is Wednesday!
	wantJul := time.Date(2026, 7, 1, 9, 0, 0, 0, time.UTC)
	if !gotJul.Equal(wantJul) {
		t.Fatalf("JUL WED next=%s want=%s", gotJul, wantJul)
	}

	// Circular wrap-around day-of-week range SAT-SUN (7-1)
	sWeekend := mustParse(t, "0 0 1 ? * SAT-SUN", time.UTC)
	gotSat := sWeekend.Next(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	if !gotSat.Equal(time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)) {
		t.Fatalf("SAT-SUN first=%s want 2026-12-26 01:00Z", gotSat)
	}
	gotSun := sWeekend.Next(gotSat)
	if !gotSun.Equal(time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)) {
		t.Fatalf("SAT-SUN second=%s want 2026-12-27 01:00Z", gotSun)
	}

	// Unsupported Quartz modifiers L/W/# (upper and lower case) remain rejected.
	for _, bad := range []string{
		"0 0 0 L * ?",
		"0 0 0 l * ?",
		"0 0 0 15W * ?",
		"0 0 0 15w * ?",
		"0 0 0 ? * 6#3",
		"0 0 0 ? * 5L",
	} {
		if _, err := Parse(bad, time.UTC); err == nil {
			t.Fatalf("expected unsupported Quartz expression %q to be rejected", bad)
		}
	}
}
