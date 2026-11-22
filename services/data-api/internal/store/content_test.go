package store

import "testing"

func TestValidatePublicURLBlocksSSRF(t *testing.T) {
	badURLs := []string{
		"",
		"file:///etc/passwd",
		"ftp://example.com/news",
		"http://user:pass@example.com/news",
		"http://localhost:8080/health",
		"http://127.0.0.1/metrics",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/internal",
		"http://172.16.0.5/secret",
		"http://192.168.1.1/",
		"http://100.64.0.1/",
		"http://metadata.internal/",
		"http://foo.local/",
		"http://[::1]/",
	}
	for _, u := range badURLs {
		if err := validatePublicURL(u); err == nil {
			t.Fatalf("expected SSRF URL %q to be blocked", u)
		}
	}
	if err := validatePublicURL("https://www.reuters.com/markets/us/"); err != nil {
		t.Fatalf("expected public https URL to be allowed, got %v", err)
	}
}
