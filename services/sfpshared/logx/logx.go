package logx

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
)

type ctxKey struct{}

// WithRequestID stores the request ID on ctx for cross-package log correlation (E3c).
func WithRequestID(ctx context.Context, requestID string) context.Context {
	rid := strings.TrimSpace(requestID)
	if rid == "" {
		return ctx
	}
	return context.WithValue(ctx, ctxKey{}, rid)
}

// RequestIDFrom returns the request ID bound to ctx, or "" if unset.
func RequestIDFrom(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	rid, _ := ctx.Value(ctxKey{}).(string)
	return rid
}

// New creates a JSON slog.Logger stamped with service=<name>.
func New(service string, writers ...io.Writer) *slog.Logger {
	var w io.Writer = os.Stdout
	if len(writers) > 0 && writers[0] != nil {
		w = writers[0]
	}
	h := slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelInfo})
	l := slog.New(h)
	if s := strings.TrimSpace(service); s != "" {
		l = l.With("service", s)
	}
	return l
}

// SetupDefault installs New(service) as the default slog & stdlib log bridge (E3c).
func SetupDefault(service string) *slog.Logger {
	l := New(service)
	slog.SetDefault(l)
	return l
}

// FromContext enriches base (or slog.Default()) with requestId when present on ctx.
func FromContext(ctx context.Context, base ...*slog.Logger) *slog.Logger {
	l := slog.Default()
	if len(base) > 0 && base[0] != nil {
		l = base[0]
	}
	if rid := RequestIDFrom(ctx); rid != "" {
		return l.With("requestId", rid)
	}
	return l
}
