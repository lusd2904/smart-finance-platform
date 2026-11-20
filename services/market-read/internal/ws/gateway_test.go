package ws

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCheckOriginPolicy(t *testing.T) {
	gw := &Gateway{AllowedOrigins: []string{"https://app.example.com", "admin.example.com"}}

	cases := []struct {
		name   string
		host   string
		origin string
		want   bool
	}{
		{"no origin non-browser", "api.local:8080", "", true},
		{"same origin exact", "api.local:8080", "https://api.local:8080", true},
		{"same origin case-insensitive", "API.LOCAL:8080", "http://api.local:8080", true},
		{"allowed full origin", "api.local:8080", "https://app.example.com", true},
		{"allowed host only", "api.local:8080", "https://admin.example.com", true},
		{"evil cross-site origin rejected", "api.local:8080", "https://evil.attacker.test", false},
		{"malformed origin rejected", "api.local:8080", "://bad-url", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/ws/market/quotes", nil)
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if got := gw.CheckOrigin(req); got != tc.want {
				t.Fatalf("CheckOrigin(%q, host=%q) = %v, want %v", tc.origin, tc.host, got, tc.want)
			}
		})
	}
}
