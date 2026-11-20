package indicators

import (
	"math"

	qfind "github.com/lusd2904/smart-finance-platform/services/quantfactor/indicators"
)

type Bar struct {
	Close float64
	High  float64
	Low   float64
}

type Snapshot struct {
	Date     string
	Close    float64
	RSI12    float64
	MACD     float64
	MACDDIF  float64
	MACDDEA  float64
	MACDHist float64
	Has      bool
	HasRSI   bool
	HasMACD  bool
}

// LatestSnapshot computes Wilder RSI(12) and full MACD(12,26,9) using shared
// quantfactor/indicators while recording explicit availability flags HasRSI and HasMACD.
func LatestSnapshot(bars []Bar, dates []string) Snapshot {
	if len(bars) == 0 {
		return Snapshot{}
	}
	closes := make([]float64, len(bars))
	for i, b := range bars {
		closes[i] = b.Close
	}
	date := ""
	if len(dates) > 0 {
		date = dates[len(dates)-1]
	}
	last := len(closes) - 1
	snap := Snapshot{
		Date:  date,
		Close: closes[last],
		Has:   true,
	}
	if rsi := qfind.RSI(closes, 12); len(rsi) > last && rsi[last] != nil {
		snap.RSI12 = *rsi[last]
		snap.HasRSI = true
	}
	if len(closes) >= 26 {
		dif, dea, hist := qfind.MACD(closes, 12, 26, 9)
		if len(dif) > last && dif[last] != nil {
			snap.MACDDIF = *dif[last]
		}
		if len(dea) > last && dea[last] != nil {
			snap.MACDDEA = *dea[last]
		}
		if len(hist) > last && hist[last] != nil {
			snap.MACDHist = *hist[last]
			snap.MACD = *hist[last]
			snap.HasMACD = true
		}
	}
	return snap
}

func TechScore(rsi, macd float64) float64 {
	score := 50.0
	score += (rsi - 50) * 0.4
	if macd > 0 {
		score += 8
	} else if macd < 0 {
		score -= 8
	}
	if score < 0 {
		return 0
	}
	if score > 100 {
		return 100
	}
	return math.Round(score*10) / 10
}

// SnapshotTechScore computes technical score only when at least one indicator is
// valid, avoiding false TechScore(0, 0)=30 on short histories (< 13 bars).
func SnapshotTechScore(snap Snapshot) (float64, bool) {
	if !snap.Has || (!snap.HasRSI && !snap.HasMACD) {
		return 0, false
	}
	score := 50.0
	if snap.HasRSI {
		score += (snap.RSI12 - 50) * 0.4
	}
	if snap.HasMACD {
		if snap.MACD > 0 {
			score += 8
		} else if snap.MACD < 0 {
			score -= 8
		}
	}
	if score < 0 {
		return 0, true
	}
	if score > 100 {
		return 100, true
	}
	return math.Round(score*10) / 10, true
}
