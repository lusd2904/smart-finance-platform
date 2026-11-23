// Package ctxutil provides small context-aware timing helpers shared across services and workers.
package ctxutil

import (
	"context"
	"time"
)

// Sleep waits for d or until ctx is canceled, stopping the underlying timer cleanly on exit.
func Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
