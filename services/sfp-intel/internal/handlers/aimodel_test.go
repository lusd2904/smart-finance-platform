package handlers

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/config"
	"github.com/lusd2904/smart-finance-platform/services/sfp-intel/internal/store"
)

type stubSQLConnector struct {
	queryFn func(ctx context.Context, query string, args []driver.NamedValue) (*stubSQLRows, error)
	execFn  func(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error)
}

func (c *stubSQLConnector) Connect(context.Context) (driver.Conn, error) {
	return &stubSQLConn{c: c}, nil
}
func (c *stubSQLConnector) Driver() driver.Driver { return nil }

type stubSQLConn struct{ c *stubSQLConnector }

func (s *stubSQLConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (s *stubSQLConn) Close() error                        { return nil }
func (s *stubSQLConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (s *stubSQLConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if s.c.queryFn == nil {
		return &stubSQLRows{}, nil
	}
	return s.c.queryFn(ctx, query, args)
}
func (s *stubSQLConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if s.c.execFn == nil {
		return driver.RowsAffected(1), nil
	}
	return s.c.execFn(ctx, query, args)
}

type stubSQLRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *stubSQLRows) Columns() []string { return r.cols }
func (r *stubSQLRows) Close() error      { return nil }
func (r *stubSQLRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func aiModelCols() []string {
	return []string{
		"model_id", "model_code", "model_name", "provider", "model_sort", "scope",
		"api_key", "base_url", "model_type", "max_tokens", "temperature",
		"support_reasoning", "support_images", "status", "user_id", "dept_id",
		"create_by", "create_time", "update_by", "update_time", "remark",
	}
}

func aiModelRow(id int64, ownerUID, deptID int64, createBy, baseURL string) []driver.Value {
	return []driver.Value{
		id, "gpt-test", "Test Model", "OpenAI", int64(1), "chat",
		"", baseURL, "chat", int64(4096), 0.7,
		"N", "N", "0", ownerUID, deptID,
		createBy, nil, "", nil, "",
	}
}

func TestAiModelAllHidesBaseURLForNonAdmin(t *testing.T) {
	db := sql.OpenDB(&stubSQLConnector{
		queryFn: func(_ context.Context, query string, _ []driver.NamedValue) (*stubSQLRows, error) {
			return &stubSQLRows{
				cols: aiModelCols(),
				rows: [][]driver.Value{aiModelRow(1, 1, 100, "admin", "http://10.0.0.8:11434/v1")},
			}, nil
		},
	})
	defer func() { _ = db.Close() }()

	srv := &Server{Store: store.NewWithDB(db, &config.Config{})}

	// Normal user must not see baseUrl
	reqUser := httptest.NewRequest(http.MethodGet, "/ai/model/all?scope=chat", nil)
	reqUser = reqUser.WithContext(auth.WithUser(reqUser.Context(), &auth.User{UserID: 9, UserName: "bob", Permissions: []string{"ai:chat:use"}}))
	recUser := httptest.NewRecorder()
	srv.AiModelAll(recUser, reqUser)
	var respUser struct {
		Code int                      `json:"code"`
		Data []map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(recUser.Body.Bytes(), &respUser); err != nil {
		t.Fatalf("decode user response: %v", err)
	}
	if respUser.Code != 200 || len(respUser.Data) != 1 {
		t.Fatalf("unexpected response: %+v", respUser)
	}
	if _, exists := respUser.Data[0]["baseUrl"]; exists {
		t.Fatalf("non-admin must not receive baseUrl: %+v", respUser.Data[0])
	}

	// Admin receives baseUrl
	reqAdmin := httptest.NewRequest(http.MethodGet, "/ai/model/all?scope=chat", nil)
	reqAdmin = reqAdmin.WithContext(auth.WithUser(reqAdmin.Context(), &auth.User{UserID: 1, UserName: "admin", Permissions: []string{"*:*:*"}}))
	recAdmin := httptest.NewRecorder()
	srv.AiModelAll(recAdmin, reqAdmin)
	var respAdmin struct {
		Code int                      `json:"code"`
		Data []map[string]interface{} `json:"data"`
	}
	_ = json.Unmarshal(recAdmin.Body.Bytes(), &respAdmin)
	if respAdmin.Data[0]["baseUrl"] != "http://10.0.0.8:11434/v1" {
		t.Fatalf("admin should receive baseUrl, got %+v", respAdmin.Data[0])
	}
}

func TestAiModelEditAndDeleteOwnershipEnforcement(t *testing.T) {
	var updated, deleted atomic.Int32
	db := sql.OpenDB(&stubSQLConnector{
		queryFn: func(_ context.Context, query string, args []driver.NamedValue) (*stubSQLRows, error) {
			if strings.Contains(query, "FROM sys_user") {
				uid, _ := args[0].Value.(int64)
				dept := int64(200)
				if uid == 12 {
					dept = 100 // same dept as owner
				}
				return &stubSQLRows{cols: []string{"dept_id"}, rows: [][]driver.Value{{dept}}}, nil
			}
			// model_id=5 owned by user_id=10, dept_id=100
			return &stubSQLRows{
				cols: aiModelCols(),
				rows: [][]driver.Value{aiModelRow(5, 10, 100, "owner", "https://api.example.com/v1")},
			}, nil
		},
		execFn: func(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
			if strings.HasPrefix(strings.TrimSpace(query), "UPDATE ai_models") {
				updated.Add(1)
			}
			if strings.HasPrefix(strings.TrimSpace(query), "DELETE FROM ai_models") {
				deleted.Add(1)
			}
			return driver.RowsAffected(1), nil
		},
	})
	defer func() { _ = db.Close() }()

	srv := &Server{Store: store.NewWithDB(db, &config.Config{})}

	callEdit := func(u *auth.User) int {
		body, _ := json.Marshal(map[string]interface{}{"modelId": 5, "modelName": "Renamed"})
		req := httptest.NewRequest(http.MethodPut, "/ai/model", bytes.NewReader(body))
		req = req.WithContext(auth.WithUser(req.Context(), u))
		rec := httptest.NewRecorder()
		srv.AiModelEdit(rec, req)
		var out map[string]interface{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return int(out["code"].(float64))
	}
	callDelete := func(u *auth.User) int {
		req := httptest.NewRequest(http.MethodDelete, "/ai/model/5", nil)
		req = req.WithContext(auth.WithUser(req.Context(), u))
		rec := httptest.NewRecorder()
		srv.AiModelDelete(rec, req)
		var out map[string]interface{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return int(out["code"].(float64))
	}

	outsider := &auth.User{UserID: 99, UserName: "outsider", Permissions: []string{"ai:model:edit", "ai:model:remove"}}
	if code := callEdit(outsider); code != 403 {
		t.Fatalf("expected 403 on outsider edit, got %d", code)
	}
	if code := callDelete(outsider); code != 403 {
		t.Fatalf("expected 403 on outsider delete, got %d", code)
	}
	if updated.Load() != 0 || deleted.Load() != 0 {
		t.Fatalf("outsider must not mutate DB: updated=%d deleted=%d", updated.Load(), deleted.Load())
	}

	// Owner, same-dept teammate, and admin are allowed
	owner := &auth.User{UserID: 10, UserName: "owner", Permissions: []string{"ai:model:edit", "ai:model:remove"}}
	teammate := &auth.User{UserID: 12, UserName: "teammate", Permissions: []string{"ai:model:edit", "ai:model:remove"}}
	admin := &auth.User{UserID: 1, UserName: "admin", Permissions: []string{"*:*:*"}}

	for _, u := range []*auth.User{owner, teammate, admin} {
		if code := callEdit(u); code != 200 {
			t.Fatalf("expected 200 edit for %s, got %d", u.UserName, code)
		}
		if code := callDelete(u); code != 200 {
			t.Fatalf("expected 200 delete for %s, got %d", u.UserName, code)
		}
	}
}

func TestMentionAliasCacheSingleflightDeduplicatesConcurrentQueries(t *testing.T) {
	var queries atomic.Int32
	gate := make(chan struct{})
	db := sql.OpenDB(&stubSQLConnector{
		queryFn: func(ctx context.Context, _ string, _ []driver.NamedValue) (*stubSQLRows, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Error("expected bounded timeout deadline on mention alias SQL query")
			}
			queries.Add(1)
			<-gate
			return &stubSQLRows{
				cols: []string{"name", "symbol", "market"},
				rows: [][]driver.Value{{"寒武纪", "688256.SH", "CN"}},
			}, nil
		},
	})
	defer func() { _ = db.Close() }()

	// Reset global cache for isolated test
	mentionAliasCache.mu.Lock()
	mentionAliasCache.values = nil
	mentionAliasCache.expires = time.Time{}
	mentionAliasCache.mu.Unlock()

	st := store.NewWithDB(db, &config.Config{})
	var wg sync.WaitGroup
	results := make([][]mentionedSymbol, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = extractMentionedSymbolsWithStore(st, "寒武纪最近怎么样")
		}(i)
	}
	time.Sleep(25 * time.Millisecond)
	close(gate)
	wg.Wait()

	if q := queries.Load(); q != 1 {
		t.Fatalf("expected singleflight to coalesce 8 callers into 1 SQL query, got %d", q)
	}
	for i, got := range results {
		if len(got) != 1 || got[0].Symbol != "688256.SH" {
			t.Fatalf("caller %d unexpected result: %+v", i, got)
		}
	}
}

func TestAiModelMasks100xInternalIPAndPreservesOnEdit(t *testing.T) {
	const realInternalURL = "http://100.64.12.34:18080/v1"
	const maskedURL = "http://100.*.*.*:****/v1"
	var savedBaseURL string

	rowWithKey := func() []driver.Value {
		r := aiModelRow(27, 1, 100, "admin", realInternalURL)
		r[6] = "encrypted-api-key-value" // api_key column
		return r
	}

	db := sql.OpenDB(&stubSQLConnector{
		queryFn: func(_ context.Context, query string, _ []driver.NamedValue) (*stubSQLRows, error) {
			if strings.Contains(query, "SELECT COUNT(*)") {
				return &stubSQLRows{cols: []string{"cnt"}, rows: [][]driver.Value{{int64(1)}}}, nil
			}
			return &stubSQLRows{cols: aiModelCols(), rows: [][]driver.Value{rowWithKey()}}, nil
		},
		execFn: func(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(query, "UPDATE ai_models") && len(args) > 6 {
				savedBaseURL, _ = args[6].Value.(string)
			}
			return driver.RowsAffected(1), nil
		},
	})
	defer func() { _ = db.Close() }()

	srv := &Server{Store: store.NewWithDB(db, &config.Config{})}
	admin := &auth.User{UserID: 1, UserName: "admin", Permissions: []string{"*:*:*"}}

	// 1. List & Detail mask 100.x.x.x IP and port.
	recList := httptest.NewRecorder()
	srv.AiModelList(recList, httptest.NewRequest(http.MethodGet, "/ai/model/list", nil))
	if strings.Contains(recList.Body.String(), "100.64.12.34") || strings.Contains(recList.Body.String(), "18080") {
		t.Fatalf("AiModelList leaked internal IP/port: %s", recList.Body.String())
	}
	if !strings.Contains(recList.Body.String(), maskedURL) {
		t.Fatalf("AiModelList expected masked URL %q, got %s", maskedURL, recList.Body.String())
	}

	recGet := httptest.NewRecorder()
	srv.AiModelDetail(recGet, httptest.NewRequest(http.MethodGet, "/ai/model/27", nil))
	if strings.Contains(recGet.Body.String(), "100.64.12.34") || !strings.Contains(recGet.Body.String(), maskedURL) {
		t.Fatalf("AiModelDetail must mask 100.x.x.x URL: %s", recGet.Body.String())
	}

	// 2. Edit passing back the masked baseUrl + masked apiKey succeeds and preserves original DB baseUrl.
	editPayload, _ := json.Marshal(map[string]interface{}{
		"modelId":   27,
		"modelName": "DeepSeek Updated",
		"baseUrl":   maskedURL,
		"apiKey":    "********************************************************",
	})
	reqEdit := httptest.NewRequest(http.MethodPut, "/ai/model", bytes.NewReader(editPayload))
	reqEdit = reqEdit.WithContext(auth.WithUser(reqEdit.Context(), admin))
	recEdit := httptest.NewRecorder()
	srv.AiModelEdit(recEdit, reqEdit)
	var editResp map[string]interface{}
	_ = json.Unmarshal(recEdit.Body.Bytes(), &editResp)
	if editResp["code"].(float64) != 200 {
		t.Fatalf("expected 200 when editing with masked baseUrl, got %+v", editResp)
	}
	if savedBaseURL != realInternalURL {
		t.Fatalf("expected original DB baseUrl %q preserved on update, got %q", realInternalURL, savedBaseURL)
	}

	// 3. Changing baseUrl to a genuinely new address without a new apiKey still fails S14 guard.
	badPayload, _ := json.Marshal(map[string]interface{}{
		"modelId": 27,
		"baseUrl": "https://attacker.example.com/v1",
		"apiKey":  "********************************************************",
	})
	reqBad := httptest.NewRequest(http.MethodPut, "/ai/model", bytes.NewReader(badPayload))
	reqBad = reqBad.WithContext(auth.WithUser(reqBad.Context(), admin))
	recBad := httptest.NewRecorder()
	srv.AiModelEdit(recBad, reqBad)
	var badResp map[string]interface{}
	_ = json.Unmarshal(recBad.Body.Bytes(), &badResp)
	if badResp["code"].(float64) == 200 {
		t.Fatalf("changing baseUrl without re-entering apiKey must still be blocked, got %+v", badResp)
	}
}
