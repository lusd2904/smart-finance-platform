package store

import (
	"context"

	"github.com/lusd2904/smart-finance-platform/workers/market-worker/internal/heatsnap"
)

// HeatSnapshot runs the market_heat_snapshot job (2026-10-29).
func (s *Service) HeatSnapshot(ctx context.Context, market string, final, force bool) (map[string]any, error) {
	if market == "" {
		market = "US"
	}
	return heatsnap.Run(ctx, s.db, market, heatsnap.Options{Final: final, Force: force})
}
