package tradeexec

import (
	"math"
	"strings"

	"github.com/shopspring/decimal"
)

const (
	FallbackUSDHKD = 7.80
	FallbackUSDCNY = 7.20
)

type FxRates struct {
	USDHKD  float64
	USDCNY  float64
	Sources map[string]string
}

func NewFxRates() FxRates {
	return FxRates{
		USDHKD:  FallbackUSDHKD,
		USDCNY:  FallbackUSDCNY,
		Sources: map[string]string{"USDHKD": "fallback", "USDCNH": "fallback"},
	}
}

func NormalizeFxPairRate(symbol string, last float64) float64 {
	if last <= 0 {
		return 0
	}
	sym := strings.ToUpper(strings.TrimSpace(symbol))
	rate := last
	if last < 1 {
		rate = 1 / last
	}
	if sym == "HKDUSD" || sym == "CNHUSD" || sym == "CNYUSD" {
		if last >= 1 {
			return last
		}
		return 1 / last
	}
	return rate
}

func PickRateFromQuotes(quotes []Quote, pair string, fallback float64) (float64, string) {
	target := strings.ToUpper(pair)
	alt := ""
	switch target {
	case "USDCNH":
		alt = "USDCNY"
	case "USDCNY":
		alt = "USDCNH"
	}
	for _, q := range quotes {
		sym := strings.ToUpper(strings.ReplaceAll(q.Symbol, ".", ""))
		if sym != target && sym != alt {
			continue
		}
		last := q.LastDone
		if last == 0 {
			last = q.Last
		}
		parsed := NormalizeFxPairRate(sym, last)
		if parsed > 0 {
			return parsed, "longbridge"
		}
	}
	return fallback, "fallback"
}

func (f FxRates) ToUSD(amount float64, currency string) float64 {
	cur := strings.ToUpper(strings.TrimSpace(currency))
	if cur == "" {
		cur = "USD"
	}
	amtD, ok := decFromFloatSafe(amount)
	if !ok || amtD.IsZero() {
		return 0
	}
	switch cur {
	case "USD", "US":
		return amount
	case "HKD", "HK":
		rateD, rok := decFromFloatSafe(f.USDHKD)
		if !rok || rateD.Sign() <= 0 {
			rateD = decimal.NewFromFloat(FallbackUSDHKD)
		}
		v, _ := amtD.Div(rateD).Float64()
		return v
	case "CNY", "CNH", "CN":
		rateD, rok := decFromFloatSafe(f.USDCNY)
		if !rok || rateD.Sign() <= 0 {
			rateD = decimal.NewFromFloat(FallbackUSDCNY)
		}
		v, _ := amtD.Div(rateD).Float64()
		return v
	default:
		return amount
	}
}

func (f FxRates) FromUSD(amountUSD float64, currency string) float64 {
	cur := strings.ToUpper(strings.TrimSpace(currency))
	if cur == "" {
		cur = "USD"
	}
	amtD, ok := decFromFloatSafe(amountUSD)
	if !ok || amtD.IsZero() {
		return 0
	}
	switch cur {
	case "USD", "US":
		return amountUSD
	case "HKD", "HK":
		rateD, rok := decFromFloatSafe(f.USDHKD)
		if !rok || rateD.Sign() <= 0 {
			rateD = decimal.NewFromFloat(FallbackUSDHKD)
		}
		v, _ := amtD.Mul(rateD).Float64()
		return v
	case "CNY", "CNH", "CN":
		rateD, rok := decFromFloatSafe(f.USDCNY)
		if !rok || rateD.Sign() <= 0 {
			rateD = decimal.NewFromFloat(FallbackUSDCNY)
		}
		v, _ := amtD.Mul(rateD).Float64()
		return v
	default:
		return amountUSD
	}
}

func (f FxRates) OrderCurrency(market string) string {
	switch strings.ToUpper(strings.TrimSpace(market)) {
	case "HK":
		return "HKD"
	case "CN":
		return "CNY"
	default:
		return "USD"
	}
}

func (f FxRates) OrderNotionalUSD(quantity, price float64, market string) float64 {
	qD, qok := decFromFloatSafe(quantity)
	pD, pok := decFromFloatSafe(price)
	if !qok || !pok || qD.Sign() <= 0 || pD.Sign() <= 0 {
		return 0
	}
	localD := qD.Mul(pD)
	switch f.OrderCurrency(market) {
	case "HKD":
		rateD, rok := decFromFloatSafe(f.USDHKD)
		if !rok || rateD.Sign() <= 0 {
			rateD = decimal.NewFromFloat(FallbackUSDHKD)
		}
		return decRoundFloat(localD.Div(rateD), 2)
	case "CNY":
		rateD, rok := decFromFloatSafe(f.USDCNY)
		if !rok || rateD.Sign() <= 0 {
			rateD = decimal.NewFromFloat(FallbackUSDCNY)
		}
		return decRoundFloat(localD.Div(rateD), 2)
	default:
		return decRoundFloat(localD, 2)
	}
}

func (f FxRates) Snapshot() map[string]interface{} {
	src := f.Sources
	if src == nil {
		src = map[string]string{}
	}
	hkdSrc := src["USDHKD"]
	if hkdSrc == "" {
		hkdSrc = "fallback"
	}
	cnySrc := src["USDCNH"]
	if cnySrc == "" {
		cnySrc = "fallback"
	}
	return map[string]interface{}{
		"USDHKD":        math.Round(f.USDHKD*1e6) / 1e6,
		"USDCNH":        math.Round(f.USDCNY*1e6) / 1e6,
		"USDHKD_source": hkdSrc,
		"USDCNH_source": cnySrc,
	}
}

func SumBalanceFieldUSD(account Account, field string, fx FxRates, cashFallback bool) float64 {
	if len(account.Balances) == 0 {
		return 0
	}
	var total float64
	for _, row := range account.Balances {
		raw := 0.0
		switch field {
		case "netAssets":
			raw = row.NetAssets
		case "availableCash":
			raw = row.AvailableCash
		case "totalCash":
			raw = row.TotalCash
		}
		if raw == 0 && cashFallback {
			raw = row.AvailableCash
			if raw == 0 {
				raw = row.TotalCash
			}
		}
		total += fx.ToUSD(raw, row.Currency)
	}
	return math.Round(total*100) / 100
}

func PickNetAssets(account Account, fx FxRates) float64 {
	return SumBalanceFieldUSD(account, "netAssets", fx, true)
}

func PickAvailableCash(account Account, fx FxRates) float64 {
	return SumBalanceFieldUSD(account, "availableCash", fx, false)
}

func RawBalanceRows(account Account) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(account.Balances))
	for _, row := range account.Balances {
		avail := row.AvailableCash
		net := row.NetAssets
		if net == 0 {
			net = row.TotalCash
		}
		out = append(out, map[string]interface{}{
			"currency":      row.Currency,
			"totalCash":     row.TotalCash,
			"availableCash": avail,
			"netAssets":     net,
		})
	}
	return out
}

func AccountGuardrailSnapshot(account Account, fx FxRates) map[string]interface{} {
	return map[string]interface{}{
		"balanceByCurrency": RawBalanceRows(account),
		"netAssetsUsd":      PickNetAssets(account, fx),
		"availableCashUsd":  PickAvailableCash(account, fx),
		"fxRates":           fx.Snapshot(),
	}
}
