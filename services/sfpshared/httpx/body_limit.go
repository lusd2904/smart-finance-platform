package httpx

import (
	"net/http"
	"sort"
	"strings"
)

// DefaultMaxJSONBodyBytes caps ordinary API/JSON request bodies at 2 MiB.
const DefaultMaxJSONBodyBytes int64 = 2 << 20

type routeBodyLimit struct {
	prefix string
	limit  int64
}

// LimitRequestBody wraps next with per-route http.MaxBytesReader enforcement and
// early Content-Length rejection (HTTP 413). WebSocket upgrade requests bypass
// body wrapping so http.Hijacker continues to function unmodified.
func LimitRequestBody(defaultMax int64, overrides map[string]int64, next http.Handler) http.Handler {
	if defaultMax <= 0 {
		defaultMax = DefaultMaxJSONBodyBytes
	}
	routes := make([]routeBodyLimit, 0, len(overrides))
	for prefix, limit := range overrides {
		if prefix != "" && limit > 0 {
			routes = append(routes, routeBodyLimit{prefix: prefix, limit: limit})
		}
	}
	sort.Slice(routes, func(i, j int) bool {
		return len(routes[i].prefix) > len(routes[j].prefix)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if next == nil {
			http.NotFound(w, r)
			return
		}
		if isWebSocketUpgrade(r) {
			next.ServeHTTP(w, r)
			return
		}
		limit := matchBodyLimit(r.URL.Path, defaultMax, routes)
		if r.ContentLength > limit {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = w.Write([]byte(`{"code":413,"msg":"请求体过大"}`))
			return
		}
		if r.Body != nil && r.Body != http.NoBody {
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}
		next.ServeHTTP(w, r)
	})
}

func matchBodyLimit(path string, defaultMax int64, routes []routeBodyLimit) int64 {
	for _, rt := range routes {
		if strings.HasPrefix(path, rt.prefix) {
			return rt.limit
		}
	}
	return defaultMax
}

func isWebSocketUpgrade(r *http.Request) bool {
	if r == nil || r.Method != http.MethodGet {
		return false
	}
	if !strings.HasPrefix(r.URL.Path, "/ws/") {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return false
	}
	for _, tok := range strings.Split(r.Header.Get("Connection"), ",") {
		if strings.EqualFold(strings.TrimSpace(tok), "upgrade") {
			return true
		}
	}
	return false
}
