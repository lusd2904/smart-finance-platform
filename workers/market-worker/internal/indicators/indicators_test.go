package indicators

import "testing"

func TestLatestSnapshot(t *testing.T) {
	bars := []Bar{{Close: 10}, {Close: 11}, {Close: 12}, {Close: 13}, {Close: 14}, {Close: 15}, {Close: 16}, {Close: 17}, {Close: 18}, {Close: 19}, {Close: 20}, {Close: 21}, {Close: 22}, {Close: 23}, {Close: 24}}
	dates := []string{"d1", "d2", "d3", "d4", "d5", "d6", "d7", "d8", "d9", "d10", "d11", "d12", "d13", "d14", "d15"}
	snap := LatestSnapshot(bars, dates)
	if !snap.Has || !snap.HasRSI || snap.HasMACD {
		t.Fatalf("expected Has=true HasRSI=true HasMACD=false for 15 bars, got %+v", snap)
	}
	if snap.Close != 24 || snap.RSI12 != 100 {
		t.Fatalf("close=%v rsi=%v", snap.Close, snap.RSI12)
	}
	score, ok := SnapshotTechScore(snap)
	if !ok || score != 70 {
		t.Fatalf("score=%v ok=%v want 70,true", score, ok)
	}
}

func TestLatestSnapshotShortHistoryDoesNotFalseScore30(t *testing.T) {
	var bars []Bar
	var dates []string
	for i := 0; i < 10; i++ {
		bars = append(bars, Bar{Close: float64(10 + i)})
		dates = append(dates, "d")
	}
	snap := LatestSnapshot(bars, dates)
	if snap.HasRSI || snap.HasMACD {
		t.Fatalf("10 bars must not report RSI or MACD: %+v", snap)
	}
	if score, ok := SnapshotTechScore(snap); ok || score != 0 {
		t.Fatalf("short history must return (0,false) instead of TechScore(0,0)=30, got (%v,%v)", score, ok)
	}
}

func TestLatestSnapshotFullMACDOn30Bars(t *testing.T) {
	var bars []Bar
	for i := 0; i < 30; i++ {
		bars = append(bars, Bar{Close: 100 + float64(i)*1.5})
	}
	snap := LatestSnapshot(bars, nil)
	if !snap.HasRSI || !snap.HasMACD {
		t.Fatalf("expected HasRSI and HasMACD on 30 bars: %+v", snap)
	}
	if snap.MACD != snap.MACDHist || snap.MACDDIF <= snap.MACDDEA || snap.MACD <= 0 {
		t.Fatalf("expected positive MACD histogram (DIF-DEA), got %+v", snap)
	}
}

func TestTechScore(t *testing.T) {
	if TechScore(50, 1) <= TechScore(50, -1) {
		t.Fatal("macd>0 should score higher")
	}
}
