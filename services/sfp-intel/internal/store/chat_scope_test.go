package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/config"
)

func TestIsChatUsableScope(t *testing.T) {
	for _, sc := range []string{"", " ", "chat", "CHAT", "global", " Global "} {
		if !IsChatUsableScope(sc) {
			t.Fatalf("expected scope %q to be usable in chat", sc)
		}
	}
	for _, sc := range []string{"sentiment", "research", "system"} {
		if IsChatUsableScope(sc) {
			t.Fatalf("expected scope %q to be rejected in chat", sc)
		}
	}
}

func TestResolveChatModelRejectsNonChatScope(t *testing.T) {
	conn := &toolStubConnector{
		fn: func(query string, args []interface{}) (*toolStubRows, error) {
			scope := "sentiment"
			if len(args) > 0 && args[0] == int64(2) {
				scope = "global"
			}
			return &toolStubRows{
				cols: []string{
					"model_id", "model_code", "model_name", "provider", "model_sort", "scope",
					"api_key", "base_url", "model_type", "max_tokens", "temperature",
					"support_reasoning", "support_images", "status", "user_id", "dept_id",
					"create_by", "create_time", "update_by", "update_time", "remark",
				},
				rows: [][]driver.Value{{
					int64(1), "m-code", "m-name", "openai", int64(1), scope,
					"", "https://example.com/v1", "chat", int64(2048), 0.2,
					"N", "N", "0", int64(1), int64(0),
					"admin", nil, "", nil, "",
				}},
			}, nil
		},
	}
	db := sql.OpenDB(conn)
	defer func() { _ = db.Close() }()
	st := &Store{db: db, cfg: &config.Config{}}

	if _, err := st.ResolveChatModel(context.Background(), 1); err == nil || !strings.Contains(err.Error(), "后台场景") {
		t.Fatalf("expected sentiment model to be rejected, got %v", err)
	}
	model, err := st.ResolveChatModel(context.Background(), 2)
	if err != nil || model == nil || model.Scope != "global" {
		t.Fatalf("expected global model allowed, got model=%+v err=%v", model, err)
	}
}
