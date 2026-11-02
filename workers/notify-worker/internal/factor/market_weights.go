package factor

// Item3 (2026-11-02): per-market weights, deployed only where offline backtest
// on qfq prices beat the balanced baseline after costs in both halves.
// US: no improvement -> nil (balanced default).
var marketWeights = map[string]map[string]float64{
	"HK": {"trend": .30, "priceAction": .14, "momentum": .10, "breakout": .16, "volumeFlow": .12, "reversion": .16, "volatility": .10, "liquidity": .06},
	"CN": {"trend": .30, "priceAction": .14, "momentum": .08, "breakout": .12, "volumeFlow": .12, "reversion": .08, "volatility": .26, "liquidity": .04},
}

func MarketWeights(market string) map[string]float64 {
	w, ok := marketWeights[market]
	if !ok {
		return nil
	}
	out := make(map[string]float64, len(w))
	for k, v := range w {
		out[k] = v
	}
	return out
}
