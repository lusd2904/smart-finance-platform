package logx

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestLogxRequestIDJSON(t *testing.T) {
	var buf bytes.Buffer
	l := New("trade-api", &buf)
	ctx := WithRequestID(context.Background(), "req-abc-123")
	FromContext(ctx, l).Info("order submitted", "orderId", 42)
	out := buf.String()
	for _, want := range []string{`"service":"trade-api"`, `"requestId":"req-abc-123"`, `"orderId":42`, `"msg":"order submitted"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected %s in %s", want, out)
		}
	}
}
