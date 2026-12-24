package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/store"
)

type stubTxSQLConnector struct {
	queryFn func(ctx context.Context, query string, args []driver.NamedValue) (*stubSQLRows, error)
	execFn  func(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error)
}

func (c *stubTxSQLConnector) Connect(context.Context) (driver.Conn, error) {
	return &stubTxSQLConn{c: c}, nil
}
func (c *stubTxSQLConnector) Driver() driver.Driver { return nil }

type stubTxSQLConn struct{ c *stubTxSQLConnector }

func (s *stubTxSQLConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (s *stubTxSQLConn) Close() error                        { return nil }
func (s *stubTxSQLConn) Begin() (driver.Tx, error)           { return &stubSQLTx{}, nil }
func (s *stubTxSQLConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return &stubSQLTx{}, nil
}
func (s *stubTxSQLConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if s.c.queryFn == nil {
		return &stubSQLRows{}, nil
	}
	return s.c.queryFn(ctx, query, args)
}
func (s *stubTxSQLConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if s.c.execFn == nil {
		return driver.RowsAffected(1), nil
	}
	return s.c.execFn(ctx, query, args)
}

type stubSQLTx struct{}

func (t *stubSQLTx) Commit() error   { return nil }
func (t *stubSQLTx) Rollback() error { return nil }

func TestFlexBoolUnmarshal(t *testing.T) {
	valid := []struct {
		raw  string
		want bool
		bit  string
	}{
		{`true`, true, "1"},
		{`false`, false, "0"},
		{`"1"`, true, "1"},
		{`"0"`, false, "0"},
		{`"true"`, true, "1"},
		{`"false"`, false, "0"},
		{`"Y"`, true, "1"},
		{`"N"`, false, "0"},
		{`""`, false, "0"},
		{`1`, true, "1"},
		{`0`, false, "0"},
		{`null`, false, "0"},
	}
	for _, tc := range valid {
		var fb FlexBool
		if err := json.Unmarshal([]byte(tc.raw), &fb); err != nil {
			t.Fatalf("FlexBool unmarshal %s failed: %v", tc.raw, err)
		}
		if bool(fb) != tc.want || fb.Bit() != tc.bit {
			t.Fatalf("FlexBool(%s) = %v/%s, want %v/%s", tc.raw, bool(fb), fb.Bit(), tc.want, tc.bit)
		}
	}
	for _, bad := range []string{`"maybe"`, `2`, `[]`, `{}`} {
		var fb FlexBool
		if err := json.Unmarshal([]byte(bad), &fb); err == nil {
			t.Fatalf("FlexBool(%s) expected error, got %v", bad, fb)
		}
	}
}

func TestReqMessagesAndItemsReturnItemsEnvelopeAndMaskPhones(t *testing.T) {
	now := time.Date(2026, 12, 24, 17, 10, 0, 0, time.UTC)
	db := sql.OpenDB(&stubTxSQLConnector{
		queryFn: func(_ context.Context, query string, _ []driver.NamedValue) (*stubSQLRows, error) {
			if strings.Contains(query, "FROM ai_req_message") {
				return &stubSQLRows{
					cols: []string{"msg_id", "user_id", "user_name", "nick_name", "role", "content", "create_time"},
					rows: [][]driver.Value{
						{int64(2), int64(100), "13800001234", "13800001234", "user", "需求内容", now},
						{int64(1), int64(0), "bot-1", "DeepSeek", "ai", "收到", now},
					},
				}, nil
			}
			if strings.Contains(query, "FROM ai_req_item") {
				return &stubSQLRows{
					cols: []string{"item_id", "title", "detail", "priority", "status", "created_by_name", "remark", "create_time", "update_time"},
					rows: [][]driver.Value{
						{int64(15), "统一契约", "返回items包装", "P0", "pending", "13800001234", "", now, now},
					},
				}, nil
			}
			return &stubSQLRows{}, nil
		},
	})
	defer func() { _ = db.Close() }()

	srv := &Server{Store: store.NewWithDB(db, &config.Config{})}

	recMsg := httptest.NewRecorder()
	srv.ReqMessagesGet(recMsg, httptest.NewRequest(http.MethodGet, "/ai/req/messages?limit=50", nil))
	var msgResp struct {
		Code int `json:"code"`
		Data struct {
			Items []map[string]interface{} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recMsg.Body.Bytes(), &msgResp); err != nil {
		t.Fatalf("decode messages response: %v (%s)", err, recMsg.Body.String())
	}
	if msgResp.Code != 200 || len(msgResp.Data.Items) != 2 {
		t.Fatalf("expected 2 items in {items: [...]}, got %+v", msgResp)
	}
	if msgResp.Data.Items[1]["userName"] != "138****1234" || msgResp.Data.Items[1]["nickName"] != "138****1234" {
		t.Fatalf("expected phone username masked in message, got %+v", msgResp.Data.Items[1])
	}

	recItems := httptest.NewRecorder()
	srv.ReqItemsGet(recItems, httptest.NewRequest(http.MethodGet, "/ai/req/items", nil))
	var itemResp struct {
		Code int `json:"code"`
		Data struct {
			Items []map[string]interface{} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recItems.Body.Bytes(), &itemResp); err != nil {
		t.Fatalf("decode items response: %v (%s)", err, recItems.Body.String())
	}
	if itemResp.Code != 200 || len(itemResp.Data.Items) != 1 {
		t.Fatalf("expected 1 item in {items: [...]}, got %+v", itemResp)
	}
	if itemResp.Data.Items[0]["createdBy"] != "138****1234" {
		t.Fatalf("expected phone masked in createdBy, got %+v", itemResp.Data.Items[0])
	}
}

func TestReqBotsGetAndPutDTOContract(t *testing.T) {
	var inserted [][]driver.Value
	db := sql.OpenDB(&stubTxSQLConnector{
		queryFn: func(_ context.Context, query string, _ []driver.NamedValue) (*stubSQLRows, error) {
			if strings.Contains(query, "FROM ai_req_bot") {
				return &stubSQLRows{
					cols: []string{"bot_id", "model_id", "display_name", "is_decider", "enabled", "sort_order"},
					rows: [][]driver.Value{
						{int64(1), int64(27), "架构师", "1", "1", int64(0)},
					},
				}, nil
			}
			if strings.Contains(query, "FROM ai_models") {
				return &stubSQLRows{
					cols: aiModelCols(),
					rows: [][]driver.Value{
						aiModelRow(27, 1, 100, "admin", "http://100.64.10.20:18080/v1"),
					},
				}, nil
			}
			return &stubSQLRows{}, nil
		},
		execFn: func(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(query, "INSERT INTO ai_req_bot") {
				vals := make([]driver.Value, len(args))
				for i, a := range args {
					vals[i] = a.Value
				}
				inserted = append(inserted, vals)
			}
			return driver.RowsAffected(1), nil
		},
	})
	defer func() { _ = db.Close() }()

	srv := &Server{Store: store.NewWithDB(db, &config.Config{})}

	// 1. GET /ai/req/bots returns {bots, models} with bool flags and safe model fields only.
	recGet := httptest.NewRecorder()
	srv.ReqBotsGet(recGet, httptest.NewRequest(http.MethodGet, "/ai/req/bots", nil))
	var getResp struct {
		Code int `json:"code"`
		Data struct {
			Bots   []map[string]interface{} `json:"bots"`
			Models []map[string]interface{} `json:"models"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recGet.Body.Bytes(), &getResp); err != nil {
		t.Fatalf("decode bots get: %v (%s)", err, recGet.Body.String())
	}
	if getResp.Code != 200 || len(getResp.Data.Bots) != 1 || len(getResp.Data.Models) != 1 {
		t.Fatalf("unexpected bots/models response: %+v", getResp)
	}
	bot := getResp.Data.Bots[0]
	if bot["displayName"] != "架构师" || bot["userName"] != "架构师" || bot["nickName"] != "架构师" {
		t.Fatalf("expected displayName + compat userName/nickName, got %+v", bot)
	}
	if bot["enabled"] != true || bot["isDecider"] != true {
		t.Fatalf("expected boolean enabled/isDecider, got %+v", bot)
	}
	mdl := getResp.Data.Models[0]
	if _, hasKey := mdl["apiKey"]; hasKey {
		t.Fatalf("models must not expose apiKey: %+v", mdl)
	}
	if _, hasURL := mdl["baseUrl"]; hasURL {
		t.Fatalf("models must not expose baseUrl/internal IP: %+v", mdl)
	}

	// 2. PUT /ai/req/bots accepts mixed bool / "0"/"1" and displayName / nickName / userName / systemPrompt.
	putBody := `{
		"bots": [
			{"modelId": 27, "displayName": "主审", "enabled": true, "isDecider": true, "systemPrompt": "严谨评审", "sortOrder": 0},
			{"modelId": 28, "nickName": "风控官", "enabled": "1", "isDecider": "0", "sortOrder": 1},
			{"modelId": 29, "userName": "备选", "enabled": "0", "isDecider": false, "sortOrder": 2}
		]
	}`
	recPut := httptest.NewRecorder()
	srv.ReqBotsPut(recPut, httptest.NewRequest(http.MethodPut, "/ai/req/bots", strings.NewReader(putBody)))
	var putResp map[string]interface{}
	if err := json.Unmarshal(recPut.Body.Bytes(), &putResp); err != nil {
		t.Fatalf("decode bots put: %v", err)
	}
	if putResp["code"].(float64) != 200 {
		t.Fatalf("expected 200 on PUT /ai/req/bots, got %+v", putResp)
	}
	if len(inserted) != 3 {
		t.Fatalf("expected 3 inserts, got %d", len(inserted))
	}
	// args: model_id, display_name, is_decider, enabled, sort_order
	if inserted[0][0] != int64(27) || inserted[0][1] != "主审" || inserted[0][2] != "1" || inserted[0][3] != "1" {
		t.Fatalf("unexpected row 0: %+v", inserted[0])
	}
	if inserted[1][0] != int64(28) || inserted[1][1] != "风控官" || inserted[1][2] != "0" || inserted[1][3] != "1" {
		t.Fatalf("unexpected row 1: %+v", inserted[1])
	}
	if inserted[2][0] != int64(29) || inserted[2][1] != "备选" || inserted[2][2] != "0" || inserted[2][3] != "0" {
		t.Fatalf("unexpected row 2: %+v", inserted[2])
	}

	// Verify DTO preserves systemPrompt mapping on conversion.
	var dto reqBotInputDTO
	if err := json.Unmarshal([]byte(`{"modelId":27,"displayName":"主审","systemPrompt":"只讨论需求","enabled":true,"isDecider":"1"}`), &dto); err != nil {
		t.Fatalf("dto unmarshal: %v", err)
	}
	mapped := dto.toStoreBot(0)
	if mapped.ModelID != 27 || mapped.DisplayName != "主审" || mapped.SystemPrompt != "只讨论需求" || mapped.Enabled != "1" || mapped.IsDecider != "1" {
		t.Fatalf("unexpected mapped store.ReqBot: %+v", mapped)
	}

	// Duplicate modelId must be rejected cleanly.
	dupBody := `{"bots":[{"modelId":27,"displayName":"A","enabled":true,"isDecider":true},{"modelId":27,"displayName":"B","enabled":true,"isDecider":false}]}`
	recDup := httptest.NewRecorder()
	srv.ReqBotsPut(recDup, httptest.NewRequest(http.MethodPut, "/ai/req/bots", strings.NewReader(dupBody)))
	var dupResp map[string]interface{}
	_ = json.Unmarshal(recDup.Body.Bytes(), &dupResp)
	if dupResp["code"].(float64) == 200 {
		t.Fatalf("expected duplicate modelId error, got %+v", dupResp)
	}
}

func TestReqRoomMasksPhoneAndExcludesBuiltinAndEnvUsers(t *testing.T) {
	t.Setenv("AI_REQ_EXCLUDED_USERS", "bot_service")
	db := sql.OpenDB(&stubTxSQLConnector{
		queryFn: func(_ context.Context, query string, _ []driver.NamedValue) (*stubSQLRows, error) {
			if strings.Contains(query, "FROM sys_user") {
				return &stubSQLRows{
					cols: []string{"user_id", "user_name", "nick_name"},
					rows: [][]driver.Value{
						{int64(1), "sys_root", "系统超管"},
						{int64(2), "demo_seed", "演示账号"},
						{int64(50), "bot_service", "服务账号"},
						{int64(100), "17600000316", "乐文"},
						{int64(101), "13911112222", "13911112222"},
						{int64(102), "alice", "爱丽丝"},
					},
				}, nil
			}
			return &stubSQLRows{cols: []string{"bot_id", "model_id", "display_name", "is_decider", "enabled", "sort_order"}}, nil
		},
	})
	defer func() { _ = db.Close() }()

	srv := &Server{Store: store.NewWithDB(db, &config.Config{})}

	rec := httptest.NewRecorder()
	srv.ReqRoom(rec, httptest.NewRequest(http.MethodGet, "/ai/req/room", nil))
	raw := rec.Body.String()
	if strings.Contains(raw, "17600000316") || strings.Contains(raw, "13911112222") {
		t.Fatalf("phone number leaked in ReqRoom response: %s", raw)
	}
	var resp struct {
		Code int `json:"code"`
		Data struct {
			Members []map[string]interface{} `json:"members"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("decode ReqRoom: %v", err)
	}
	if len(resp.Data.Members) != 3 {
		t.Fatalf("expected 3 non-excluded members, got %d: %+v", len(resp.Data.Members), resp.Data.Members)
	}
	if resp.Data.Members[0]["userName"] != "176****0316" || resp.Data.Members[0]["nickName"] != "乐文" {
		t.Fatalf("unexpected member[0]: %+v", resp.Data.Members[0])
	}
	if resp.Data.Members[1]["userName"] != "139****2222" || resp.Data.Members[1]["nickName"] != "139****2222" {
		t.Fatalf("unexpected member[1]: %+v", resp.Data.Members[1])
	}
	if resp.Data.Members[2]["userName"] != "alice" || resp.Data.Members[2]["nickName"] != "爱丽丝" {
		t.Fatalf("unexpected member[2]: %+v", resp.Data.Members[2])
	}

	// Excluded built-in user posting message gets generic message without exposing hardcoded usernames.
	reqPost := httptest.NewRequest(http.MethodPost, "/ai/req/messages", bytes.NewReader([]byte(`{"content":"hello"}`)))
	reqPost = reqPost.WithContext(auth.WithUser(reqPost.Context(), &auth.User{UserID: 1, UserName: "sys_root"}))
	recPost := httptest.NewRecorder()
	srv.ReqMessagesPost(recPost, reqPost)
	postStr := recPost.Body.String()
	if strings.Contains(strings.ToLower(postStr), "niangao") || strings.Contains(strings.ToLower(postStr), "admin") {
		t.Fatalf("error message must not expose hardcoded internal usernames: %s", postStr)
	}
	if !strings.Contains(postStr, "当前账号不在需求沟通群中") {
		t.Fatalf("expected generic exclusion message, got %s", postStr)
	}
}
