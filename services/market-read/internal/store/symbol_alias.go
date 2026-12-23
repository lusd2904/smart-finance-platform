package store

import (
	"strings"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/symnorm"
)

func priceSymbolAliases(symbol, market string) []string {
	return symnorm.Aliases(symbol, market)
}

func mapClosesByAlias(requested []string, found map[string]float64, market string) map[string]float64 {
	aliasToRequested := map[string]string{}
	for _, symbol := range requested {
		key := strings.ToUpper(strings.TrimSpace(symbol))
		if key == "" {
			continue
		}
		for _, alias := range priceSymbolAliases(key, market) {
			if _, ok := aliasToRequested[alias]; !ok {
				aliasToRequested[alias] = key
			}
		}
	}
	out := map[string]float64{}
	for dbSymbol, close := range found {
		if close <= 0 {
			continue
		}
		dbKey := strings.ToUpper(strings.TrimSpace(dbSymbol))
		target, ok := aliasToRequested[dbKey]
		if !ok {
			for _, alias := range priceSymbolAliases(dbKey, market) {
				if t, hit := aliasToRequested[alias]; hit {
					target = t
					ok = true
					break
				}
			}
		}
		if ok {
			if _, exists := out[target]; !exists {
				out[target] = close
			}
		}
	}
	return out
}
