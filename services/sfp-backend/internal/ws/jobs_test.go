package ws

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestJobsGatewayCheckOrigin(t *testing.T) {
	gw := &JobsGateway{AllowedOrigins: []string{"https://app.example.com", "admin.example.com"}}

	cases := []struct {
		name   string
		host   string
		origin string
		want   bool
	}{
		{"no origin non-browser", "api.local:9099", "", true},
		{"same origin exact", "api.local:9099", "https://api.local:9099", true},
		{"same origin case-insensitive", "API.LOCAL:9099", "http://api.local:9099", true},
		{"allowed full origin", "api.local:9099", "https://app.example.com", true},
		{"allowed full origin trailing slash", "api.local:9099", "https://app.example.com/", true},
		{"allowed host only", "api.local:9099", "https://admin.example.com", true},
		{"evil cross-site origin rejected", "api.local:9099", "https://evil.attacker.test", false},
		{"subdomain confusion rejected", "api.local:9099", "https://app.example.com.evil.test", false},
		{"malformed origin rejected", "api.local:9099", "://bad-url", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/ws/jobs", nil)
			req.Host = tc.host
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			if got := gw.CheckOrigin(req); got != tc.want {
				t.Fatalf("CheckOrigin(%q, host=%q) = %v, want %v", tc.origin, tc.host, got, tc.want)
			}
		})
	}

	if gw.CheckOrigin(nil) {
		t.Fatal("nil request must be rejected")
	}

	// Fallback to WS_ALLOWED_ORIGINS environment variable when AllowedOrigins slice is empty.
	t.Setenv("WS_ALLOWED_ORIGINS", "https://env-allowed.example.com, console.example.com")
	envGW := &JobsGateway{}
	reqEnvOK := httptest.NewRequest(http.MethodGet, "http://api.local:9099/ws/jobs", nil)
	reqEnvOK.Host = "api.local:9099"
	reqEnvOK.Header.Set("Origin", "https://env-allowed.example.com")
	if !envGW.CheckOrigin(reqEnvOK) {
		t.Fatal("expected WS_ALLOWED_ORIGINS env origin to be allowed")
	}
	reqEnvBad := httptest.NewRequest(http.MethodGet, "http://api.local:9099/ws/jobs", nil)
	reqEnvBad.Host = "api.local:9099"
	reqEnvBad.Header.Set("Origin", "https://evil.example.com")
	if envGW.CheckOrigin(reqEnvBad) {
		t.Fatal("expected unlisted origin to be rejected under WS_ALLOWED_ORIGINS")
	}
}

func TestNormalizeIntervalClampsBounds(t *testing.T) {
	if got := normalizeInterval(""); got != defaultIntervalSeconds {
		t.Fatalf("empty interval=%d, want %d", got, defaultIntervalSeconds)
	}
	if got := normalizeInterval("1"); got != minIntervalSeconds {
		t.Fatalf("low interval=%d, want %d", got, minIntervalSeconds)
	}
	if got := normalizeInterval("999"); got != maxIntervalSeconds {
		t.Fatalf("high interval=%d, want %d", got, maxIntervalSeconds)
	}
}
