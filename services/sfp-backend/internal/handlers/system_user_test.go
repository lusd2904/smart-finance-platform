package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestUserGetRejectsInvalidPathIDWithHTTP400(t *testing.T) {
	srv := &Server{}

	for _, path := range []string{
		"/system/user/invalid-id-check",
		"/system/user/0",
		"/system/user/-5",
		"/system/user/12abc",
		"/system/user/1/extra",
	} {
		rec := httptest.NewRecorder()
		srv.UserGet(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s expected HTTP 400, got %d body=%s", path, rec.Code, rec.Body.String())
		}
		var body map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("GET %s invalid JSON: %v", path, err)
		}
		if code, _ := body["code"].(float64); int(code) != 400 {
			t.Fatalf("GET %s expected json code=400, got %v", path, body)
		}
	}

	// Empty path ID (RuoYi Add User modal initialization) keeps HTTP 200 compatibility.
	for _, path := range []string{"/system/user", "/system/user/"} {
		rec := httptest.NewRecorder()
		srv.UserGet(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s expected HTTP 200 for empty ID, got %d body=%s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestUserDeleteAndAuthRoleGetRejectInvalidPathIDWithHTTP400(t *testing.T) {
	srv := &Server{}

	for _, path := range []string{
		"/system/user/",
		"/system/user/abc",
		"/system/user/0",
		"/system/user/-2",
		"/system/user/5,abc",
		"/system/user/5,0",
	} {
		rec := httptest.NewRecorder()
		srv.UserDelete(rec, httptest.NewRequest(http.MethodDelete, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("DELETE %s expected HTTP 400, got %d body=%s", path, rec.Code, rec.Body.String())
		}
	}

	for _, path := range []string{
		"/system/user/authRole/",
		"/system/user/authRole/abc",
		"/system/user/authRole/0",
		"/system/user/authRole/-1",
	} {
		rec := httptest.NewRecorder()
		srv.UserAuthRoleGet(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s expected HTTP 400, got %d body=%s", path, rec.Code, rec.Body.String())
		}
	}
}
