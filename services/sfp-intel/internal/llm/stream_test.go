package llm

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUsageMetrics(t *testing.T) {
	m := usageMetrics(&usagePayload{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15})
	if m["inputTokens"] != 10 || m["outputTokens"] != 5 || m["totalTokens"] != 15 {
		t.Fatalf("unexpected metrics: %#v", m)
	}
}

func TestRunRegistryCancel(t *testing.T) {
	reg := NewRunRegistry()
	cancelled := false
	reg.Register("run1", func() { cancelled = true })
	if !reg.Cancel("run1") {
		t.Fatal("expected cancel ok")
	}
	if !cancelled {
		t.Fatal("cancel func not invoked")
	}
	if reg.Cancel("run1") {
		t.Fatal("second cancel should fail")
	}
}

func TestChatMessageMarshalMultimodalAndFilterInvalid(t *testing.T) {
	plain, err := json.Marshal(ChatMessage{Role: "user", Content: "你好"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(plain), `"content":"你好"`) {
		t.Fatalf("expected string content for text-only msg: %s", plain)
	}

	invalidOnly, err := json.Marshal(ChatMessage{
		Role:    "user",
		Content: "看图",
		Images:  []string{"http://insecure.local/a.png", "javascript:alert(1)", "file:///etc/passwd", "  "},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(invalidOnly), `"content":"看图"`) {
		t.Fatalf("invalid image schemes must be stripped back to plain text: %s", invalidOnly)
	}

	multi, err := json.Marshal(ChatMessage{
		Role:    "user",
		Content: "分析这张K线",
		Images: []string{
			"data:image/png;base64,AAAA",
			"https://cdn.example.com/chart.png",
			"http://bad.example.com/x.png",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Role    string                   `json:"role"`
		Content []map[string]interface{} `json:"content"`
	}
	if err := json.Unmarshal(multi, &decoded); err != nil {
		t.Fatalf("multimodal content should decode as array: %v (%s)", err, multi)
	}
	if len(decoded.Content) != 3 {
		t.Fatalf("expected 1 text + 2 valid images, got %d parts: %s", len(decoded.Content), multi)
	}
	if decoded.Content[0]["type"] != "text" || decoded.Content[1]["type"] != "image_url" || decoded.Content[2]["type"] != "image_url" {
		t.Fatalf("unexpected multimodal parts: %+v", decoded.Content)
	}
}
