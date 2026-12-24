package store

import "testing"

func TestValidateModelBaseURL(t *testing.T) {
	allowed := []string{
		"",
		"https://api.openai.com/v1",
		"http://host.docker.internal:11434/v1",
		"http://ollama:11434/v1",
		"http://127.0.0.1:8000/v1",
	}
	for _, u := range allowed {
		if err := ValidateModelBaseURL(u); err != nil {
			t.Fatalf("expected BaseURL %q to be allowed, got %v", u, err)
		}
	}

	blocked := []string{
		"file:///etc/passwd",
		"ftp://example.com/v1",
		"https://user:secret@api.openai.com/v1",
		"http://169.254.169.254/latest/meta-data/",
		"http://metadata.google.internal/computeMetadata/v1/",
		"http://0.0.0.0:11434/v1",
	}
	for _, u := range blocked {
		if err := ValidateModelBaseURL(u); err == nil {
			t.Fatalf("expected dangerous BaseURL %q to be rejected", u)
		}
	}
	if err := ValidateModelBaseURL("http://100.*.*.*:****/v1"); err == nil {
		t.Fatal("expected masked internal BaseURL placeholder to be rejected by ValidateModelBaseURL")
	}
}

func TestMaskInternalBaseURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"http://100.64.12.34:18080/v1", "http://100.*.*.*:****/v1"},
		{"https://100.100.1.2/v1/chat/completions", "https://100.*.*.*/v1/chat/completions"},
		{"http://10.0.0.8:11434/v1", "http://10.0.0.8:11434/v1"},
		{"https://api.deepseek.com/v1", "https://api.deepseek.com/v1"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := MaskInternalBaseURL(tc.in); got != tc.want {
			t.Fatalf("MaskInternalBaseURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if !IsMaskedInternalBaseURL("http://100.*.*.*:****/v1") || !IsMaskedInternalBaseURL("https://100.*.*.*/v1") {
		t.Fatal("expected IsMaskedInternalBaseURL to recognize masked 100.x.x.x URLs")
	}
	if IsMaskedInternalBaseURL("https://api.deepseek.com/v1") {
		t.Fatal("public URL must not be flagged as masked")
	}
}
