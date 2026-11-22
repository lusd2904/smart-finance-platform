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
}
