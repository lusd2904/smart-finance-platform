package quantfactor

import (
	"math"
	"strings"
	"testing"
)

func TestDetectRegimeTransitionsAndWeights(t *testing.T) {
	// 1. 低波趋势：持续稳步上行
	upCloses := make([]float64, 90)
	px := 100.0
	for i := range upCloses {
		px *= 1.003
		upCloses[i] = px
	}
	stUp := DetectRegime(RegimeInput{IndexCloses: upCloses, BreadthRatio: 0.65, HasBreadth: true})
	if stUp.Regime != RegimeLowVolTrend || stUp.ExposureMultiplier != 1.0 {
		t.Fatalf("expected low_vol_trend (1.0), got %+v", stUp)
	}

	// 2. 弱势熊市：持续下跌 + 宽度走差
	downCloses := make([]float64, 90)
	px = 150.0
	for i := range downCloses {
		px *= 0.994
		downCloses[i] = px
	}
	stBear := DetectRegime(RegimeInput{IndexCloses: downCloses, BreadthRatio: 0.25, HasBreadth: true})
	if stBear.Regime != RegimeBear || stBear.ExposureMultiplier >= 0.5 {
		t.Fatalf("expected bear regime with reduced exposure, got %+v", stBear)
	}

	// 3. 高波震荡：前期低波，近期大幅上下拉锯但均值尚高
	chopCloses := make([]float64, 90)
	for i := 0; i < 70; i++ {
		chopCloses[i] = 100.0 + float64(i)*0.25
	}
	for i := 70; i < 90; i++ {
		swing := 4.5
		if i%2 == 0 {
			swing = -4.2
		}
		chopCloses[i] = 118.0 + swing
	}
	stChop := DetectRegime(RegimeInput{IndexCloses: chopCloses, BreadthRatio: 0.50, HasBreadth: true})
	if stChop.Regime != RegimeHighVolChop || stChop.ExposureMultiplier < 0.30 || stChop.ExposureMultiplier >= 1.0 {
		t.Fatalf("expected continuous exposure inside [0.30,1) for high-vol chop, got %+v", stChop)
	}

	// 验证 ApplyRegimeToWeights 在熊市降低动量、提升防御，且总和维持 1.0
	base := DefaultMultiSourceWeights("US")
	adj := ApplyRegimeToWeights(base, stBear)
	sum := 0.0
	for _, v := range adj {
		sum += v
	}
	if math.Abs(sum-1.0) > 1e-6 {
		t.Fatalf("expected normalized weights sum=1.0, got %.8f", sum)
	}
	if adj["momentum"] >= base["momentum"] || adj["fundamental"] <= base["fundamental"] {
		t.Fatalf("bear regime should tilt away from momentum toward fundamental: base=%v adj=%v", base, adj)
	}
}

func TestDetectRegimeShortTermVolatilityPulse(t *testing.T) {
	closes := make([]float64, 21)
	closes[0] = 100
	for i := 1; i <= 15; i++ {
		closes[i] = closes[i-1] * 1.003
	}
	shocks := []float64{-0.12, -0.12, 0.15, 0.15, 0.15}
	for i, ret := range shocks {
		closes[16+i] = closes[15+i] * (1 + ret)
	}

	st := DetectRegime(RegimeInput{IndexCloses: closes})
	if st.Regime == RegimeBear {
		t.Fatalf("expected a non-bear regime for the volatility pulse test, got %+v", st)
	}
	if st.Vol5 < 0.26 || st.VolTermRatio < 1.60 {
		t.Fatalf("expected elevated short-term volatility and inverted term structure, got Vol5=%.4f ratio=%.3f", st.Vol5, st.VolTermRatio)
	}
	if st.ExposureMultiplier >= 0.70 {
		t.Fatalf("expected pulse warning to tighten exposure, got %.2f", st.ExposureMultiplier)
	}
	if !strings.Contains(st.Reason, "短端波动率快速放大(Vol5/Vol20倒挂)") {
		t.Fatalf("expected volatility pulse warning in reason, got %q", st.Reason)
	}
}

func TestDetectRegimeBreadthDivergence(t *testing.T) {
	closes := make([]float64, 40)
	px := 100.0
	for i := range closes {
		px *= 1.003
		closes[i] = px
	}

	st := DetectRegime(RegimeInput{IndexCloses: closes, BreadthRatio: 0.22, HasBreadth: true})
	if !st.AboveMA20 || !st.BreadthDivergence {
		t.Fatalf("expected breadth divergence with index above MA20, got %+v", st)
	}
	if st.ExposureMultiplier >= 1.0 {
		t.Fatalf("expected breadth divergence to reduce exposure, got %.2f", st.ExposureMultiplier)
	}
	if st.FactorMultipliers["volatility"] <= 1.0 || st.FactorMultipliers["liquidity"] <= 1.0 {
		t.Fatalf("expected defensive factor multipliers to rise, got %v", st.FactorMultipliers)
	}
}
