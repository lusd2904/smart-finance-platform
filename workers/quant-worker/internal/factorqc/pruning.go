package factorqc

import (
	"fmt"
	"math"
	"sort"
	"time"
)

const (
	QCStatusActive       = "active"
	QCStatusDecayed      = "decayed"
	QCStatusPruned       = "pruned"
	QCStatusInsufficient = "insufficient"
)

// HistoryPoint represents one historical QC observation for a (factor_key, market, horizon) pair.
type HistoryPoint struct {
	AsOf   string
	ICMean *float64
	TStat  *float64
	Spread *float64
}

func isWeakPeriod(ic float64, tStat, spread *float64) bool {
	if ic <= 0.005 {
		return true
	}
	if tStat != nil && *tStat < 0.8 {
		return true
	}
	if spread != nil && *spread <= 0 && ic < 0.015 {
		return true
	}
	return false
}

// EvaluatePruning classifies each QC item using current metrics and up to 2 prior
// non-overlapping historical periods (rolling 3-period window) into active / decayed /
// pruned / insufficient and sets WeightMult.
func EvaluatePruning(items []Item, asOf string, history map[string][]HistoryPoint) []Item {
	out := make([]Item, len(items))
	for idx, it := range items {
		cur := it
		ewmaMult := 1.0
		if cur.EWMAICIR != nil {
			ewmaMult = math.Max(0.5, math.Min(1.5, 1+0.2*(*cur.EWMAICIR)))
		}
		if cur.SampleDates < MinICDates || cur.ICMean == nil {
			mult := ewmaMult
			cur.QCStatus = QCStatusInsufficient
			cur.WeightMult = &mult
			cur.FailStreak = 0
			cur.StatusReason = "有效样本不足(<20交易日)"
			out[idx] = cur
			continue
		}

		curIC := *cur.ICMean
		key := fmt.Sprintf("%s|%d", cur.FactorKey, cur.Horizon)
		histPts := history[key]

		// Keep only strictly prior observations (< asOf), deduplicated per date and sorted ascending.
		byDate := make(map[string]HistoryPoint, len(histPts))
		for _, hp := range histPts {
			if hp.ICMean == nil || hp.AsOf == "" {
				continue
			}
			if asOf != "" && hp.AsOf >= asOf {
				continue
			}
			byDate[hp.AsOf] = hp
		}
		prior := make([]HistoryPoint, 0, len(byDate))
		for _, hp := range byDate {
			prior = append(prior, hp)
		}
		sort.Slice(prior, func(i, j int) bool {
			return prior[i].AsOf < prior[j].AsOf
		})

		// Non-overlapping window spacing: require at least max(MinICDates=20, Horizon)
		// business days between counted QC observations so repeated daily/weekly runs
		// over the same rolling evaluation window never fabricate consecutive failures.
		minGap := MinICDates
		if cur.Horizon > minGap {
			minGap = cur.Horizon
		}

		// Rolling window: up to 2 most recent non-overlapping prior periods + current period.
		icWindow := make([]float64, 0, 3)
		if asOf != "" {
			lastWindowAsOf := asOf
			selectedPrior := make([]float64, 0, 2)
			for i := len(prior) - 1; i >= 0 && len(selectedPrior) < 2; i-- {
				if businessDaysBetween(prior[i].AsOf, lastWindowAsOf) < minGap {
					continue
				}
				selectedPrior = append(selectedPrior, *prior[i].ICMean)
				lastWindowAsOf = prior[i].AsOf
			}
			for i := len(selectedPrior) - 1; i >= 0; i-- {
				icWindow = append(icWindow, selectedPrior[i])
			}
		}
		icWindow = append(icWindow, curIC)
		rollIC := round4(mean(icWindow))
		cur.RollingICMean = &rollIC

		// Count consecutive non-overlapping weak observations; any intervening strong
		// observation breaks the consecutive failure streak immediately.
		streak := 0
		if isWeakPeriod(curIC, cur.TStat, cur.Spread) {
			streak = 1
			if asOf != "" {
				lastAsOf := asOf
				for i := len(prior) - 1; i >= 0; i-- {
					if !isWeakPeriod(*prior[i].ICMean, prior[i].TStat, prior[i].Spread) {
						break
					}
					if businessDaysBetween(prior[i].AsOf, lastAsOf) < minGap {
						continue
					}
					streak++
					lastAsOf = prior[i].AsOf
				}
			}
		}
		cur.FailStreak = streak

		switch {
		case (streak >= 3 && rollIC < 0.005) || (streak >= 2 && rollIC < -0.01):
			mult := 0.0
			cur.QCStatus = QCStatusPruned
			cur.WeightMult = &mult
			cur.StatusReason = fmt.Sprintf("连续%d期RankIC失效(滚动IC=%.4f)", streak, rollIC)
		case streak >= 1 || rollIC < 0.015 || (cur.TStat != nil && *cur.TStat < 1.2) || (cur.Turnover != nil && *cur.Turnover > 0.70 && curIC < 0.03):
			mult := 0.70
			if streak >= 2 {
				mult = 0.50
			} else if rollIC < 0.005 {
				mult = 0.55
			}
			mult = math.Round(math.Max(0.25, math.Min(0.85, mult))*100) / 100
			cur.QCStatus = QCStatusDecayed
			cur.WeightMult = &mult
			if cur.Turnover != nil && *cur.Turnover > 0.70 && curIC < 0.03 {
				cur.StatusReason = fmt.Sprintf("换手过高(%.1f%%)且RankIC偏弱(%.4f)", *cur.Turnover*100, rollIC)
			} else {
				cur.StatusReason = fmt.Sprintf("信号衰减(连续%d期偏弱, 滚动IC=%.4f)", streak, rollIC)
			}
		default:
			mult := 1.0
			if rollIC >= 0.04 && cur.TStat != nil && *cur.TStat >= 2.0 {
				mult = 1.15
			}
			cur.QCStatus = QCStatusActive
			cur.WeightMult = &mult
			cur.StatusReason = fmt.Sprintf("滚动RankIC稳健(%.4f)", rollIC)
		}
		if cur.QCStatus != QCStatusPruned && cur.WeightMult != nil {
			mult := math.Max(0.0, math.Min(1.5, *cur.WeightMult*ewmaMult))
			cur.WeightMult = &mult
		}
		out[idx] = cur
	}
	return out
}

func businessDaysBetween(start, end string) int {
	a, errA := time.Parse("2006-01-02", start)
	b, errB := time.Parse("2006-01-02", end)
	if errA != nil || errB != nil || !b.After(a) {
		return 0
	}
	days := 0
	for d := a.AddDate(0, 0, 1); !d.After(b); d = d.AddDate(0, 0, 1) {
		if d.Weekday() != time.Saturday && d.Weekday() != time.Sunday {
			days++
		}
	}
	return days
}
