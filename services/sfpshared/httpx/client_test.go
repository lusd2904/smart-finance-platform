package httpx

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestRestrictedAndPrivateIPBlocks(t *testing.T) {
	restricted := []string{
		"169.254.169.254",
		"100.100.100.200",
		"fd00:ec2::254",
		"192.0.0.1",
		"192.0.0.254",
		"198.18.0.1",
		"198.19.255.254",
		"::ffff:100.100.100.200",
		"::ffff:169.254.169.254",
		"0.0.0.0",
		"::",
		"fe80::1",
		"224.0.0.1",
	}
	for _, ipStr := range restricted {
		ip := net.ParseIP(ipStr)
		if ip == nil {
			t.Fatalf("failed to parse test ip %q", ipStr)
		}
		if !isRestrictedDestIP(ip) {
			t.Errorf("isRestrictedDestIP(%s) = false, want true", ipStr)
		}
		if !isPrivateOrRestrictedIP(ip) {
			t.Errorf("isPrivateOrRestrictedIP(%s) = false, want true", ipStr)
		}
	}

	privateOnly := []string{
		"127.0.0.1",
		"::1",
		"10.0.0.1",
		"172.16.0.5",
		"192.168.1.10",
		"100.64.0.1",
		"100.123.98.52",
		"100.127.255.254",
		"fc00::1",
	}
	for _, ipStr := range privateOnly {
		ip := net.ParseIP(ipStr)
		if isRestrictedDestIP(ip) {
			t.Errorf("isRestrictedDestIP(%s) = true, want false (private only)", ipStr)
		}
		if !isPrivateOrRestrictedIP(ip) {
			t.Errorf("isPrivateOrRestrictedIP(%s) = false, want true", ipStr)
		}
	}

	publicIPs := []string{"1.1.1.1", "8.8.8.8", "93.184.216.34", "2606:2800:220:1:248:1893:25c8:1946"}
	for _, ipStr := range publicIPs {
		ip := net.ParseIP(ipStr)
		if isRestrictedDestIP(ip) || isPrivateOrRestrictedIP(ip) {
			t.Errorf("public IP %s should not be blocked", ipStr)
		}
	}
}

func TestLLMDialControlAndAllowlist(t *testing.T) {
	t.Setenv(llmAllowedPrivateHostsEnv, "")

	// Default (no allowlist): CGNAT / RFC1918 / loopback / metadata all blocked.
	for _, target := range []struct {
		origHost, origPort, resolved string
	}{
		{"100.123.98.52", "20129", "100.123.98.52:20129"},
		{"127.0.0.1", "11434", "127.0.0.1:11434"},
		{"10.0.0.8", "8080", "10.0.0.8:8080"},
		{"100.100.100.200", "80", "100.100.100.200:80"},
		{"fd00:ec2::254", "80", "[fd00:ec2::254]:80"},
		{"169.254.169.254", "80", "169.254.169.254:80"},
		{"192.0.0.1", "80", "192.0.0.1:80"},
		{"198.18.0.1", "80", "198.18.0.1:80"},
	} {
		ctrl := llmDialControl(target.origHost, target.origPort)
		if err := ctrl("tcp", target.resolved, nil); err == nil {
			t.Errorf("expected %s to be blocked without allowlist", target.resolved)
		}
	}

	// Public IP is allowed without allowlist.
	if err := llmDialControl("api.openai.com", "443")("tcp", "1.1.1.1:443", nil); err != nil {
		t.Fatalf("public IP should be allowed, got %v", err)
	}

	// Explicit ip:port allowlist permits exact 100.123.98.52:20129 and blocks other ports/hosts.
	t.Setenv(llmAllowedPrivateHostsEnv, "100.123.98.52:20129, 10.10.0.0/16, ollama.internal:11434")
	if err := llmDialControl("100.123.98.52", "20129")("tcp", "100.123.98.52:20129", nil); err != nil {
		t.Fatalf("allowlisted 100.123.98.52:20129 must be permitted, got %v", err)
	}
	if err := llmDialControl("100.123.98.52", "8080")("tcp", "100.123.98.52:8080", nil); err == nil {
		t.Fatal("non-allowlisted port on 100.123.98.52 must remain blocked")
	}
	if err := llmDialControl("10.10.2.3", "8000")("tcp", "10.10.2.3:8000", nil); err != nil {
		t.Fatalf("CIDR-allowlisted 10.10.2.3 must be permitted, got %v", err)
	}
	if err := llmDialControl("ollama.internal", "11434")("tcp", "192.168.1.50:11434", nil); err != nil {
		t.Fatalf("host:port allowlisted ollama.internal:11434 must be permitted, got %v", err)
	}
	if err := llmDialControl("ollama.internal", "11434")("tcp", "100.100.100.200:11434", nil); err == nil {
		t.Fatal("DNS rebinding from allowlisted hostname to 100.100.100.200 must remain blocked")
	}

	// Cloud metadata & restricted IPs can NEVER be allowlisted even if explicitly placed in env or covered by CIDR!
	t.Setenv(llmAllowedPrivateHostsEnv, "100.100.100.200,100.100.100.200:80,100.64.0.0/10,169.254.0.0/16,169.254.169.254,fd00:ec2::254,fd00::/8,192.0.0.0/24,198.18.0.0/15,metadata.google.internal")
	for _, target := range []struct {
		origHost, origPort, resolved string
	}{
		{"100.100.100.200", "80", "100.100.100.200:80"},
		{"169.254.169.254", "80", "169.254.169.254:80"},
		{"fd00:ec2::254", "80", "[fd00:ec2::254]:80"},
		{"192.0.0.1", "80", "192.0.0.1:80"},
		{"198.18.0.1", "80", "198.18.0.1:80"},
		{"metadata.google.internal", "80", "10.0.0.1:80"},
	} {
		ctrl := llmDialControl(target.origHost, target.origPort)
		if err := ctrl("tcp", target.resolved, nil); err == nil {
			t.Errorf("metadata/restricted target %s (%s) must NEVER be allowlisted", target.resolved, target.origHost)
		}
	}
}

func TestNewLLMHTTPClientBlocksPrivateAndDisablesRedirects(t *testing.T) {
	var redirected bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/target", http.StatusFound)
		case "/target":
			redirected = true
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Without allowlist, loopback httptest server is blocked.
	t.Setenv(llmAllowedPrivateHostsEnv, "")
	client := NewLLMHTTPClient(5 * time.Second)
	if resp, err := client.Get(srv.URL + "/ok"); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("expected loopback dial to be blocked without allowlist, got nil error")
	} else if !strings.Contains(err.Error(), "blocked private IP") {
		t.Fatalf("expected loopback dial to be blocked without allowlist, got err=%v", err)
	}

	// 2. With exact ip:port allowlisted, direct request succeeds on the SAME client instance.
	t.Setenv(llmAllowedPrivateHostsEnv, u.Host)
	resp, err := client.Get(srv.URL + "/ok")
	if err != nil {
		t.Fatalf("allowlisted loopback request failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	// 3. Automatic redirect must be disabled (returns 302 directly without visiting /target).
	resp, err = client.Get(srv.URL + "/redirect")
	if err != nil {
		t.Fatalf("redirect request returned unexpected error: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("expected raw 302 (no auto-redirect), got %d", resp.StatusCode)
	}
	if redirected {
		t.Fatal("NewLLMHTTPClient must NOT follow redirects")
	}
}

func TestValidatePublicURLBlocksMetadataAndCGNAT(t *testing.T) {
	for _, raw := range []string{
		"http://100.100.100.200/latest/meta-data/",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://169.254.169.254/latest/meta-data/",
		"http://100.123.98.52:20129/v1/chat/completions",
		"http://192.0.0.1/",
		"http://198.18.0.1/",
		"http://metadata.google.internal./computeMetadata/v1/",
	} {
		if _, err := ValidatePublicURL(raw); err == nil {
			t.Errorf("ValidatePublicURL(%q) should fail", raw)
		}
	}
	if _, err := ValidatePublicURL("https://example.com/news"); err != nil {
		t.Fatalf("valid public URL rejected: %v", err)
	}
}
