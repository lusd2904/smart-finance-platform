package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/auth"
	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/config"
)

func TestProfileStaticBlocksTraversalAndUnsafeExtensions(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	_ = os.WriteFile(filepath.Join(outside, "secret.png"), []byte("secret"), 0o600)
	_ = os.WriteFile(filepath.Join(base, "xss.html"), []byte("<script>alert(1)</script>"), 0o600)
	_ = os.WriteFile(filepath.Join(base, "xss.svg"), []byte("<svg onload=alert(1)/>"), 0o600)
	_ = os.MkdirAll(filepath.Join(base, "avatar"), 0o755)
	_ = os.WriteFile(filepath.Join(base, "avatar", "ok.png"), []byte("\x89PNG\r\n\x1a\n"), 0o600)

	srv := &Server{Config: &config.Config{UploadPath: base, UploadPrefix: "/profile"}}

	for _, p := range []string{"/profile/../../secret.png", "/profile/xss.html", "/profile/xss.svg"} {
		rec := httptest.NewRecorder()
		srv.ProfileStatic(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("path %q expected 404, got %d", p, rec.Code)
		}
	}

	rec := httptest.NewRecorder()
	srv.ProfileStatic(rec, httptest.NewRequest(http.MethodGet, "/profile/avatar/ok.png", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("valid avatar fetch failed: code=%d nosniff=%q", rec.Code, rec.Header().Get("X-Content-Type-Options"))
	}
}

func TestProfileAvatarRejectsSVGPayload(t *testing.T) {
	base := t.TempDir()
	srv := &Server{Config: &config.Config{UploadPath: base, UploadPrefix: "/profile"}}

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("avatarfile", "avatar.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("<svg xmlns='http://www.w3.org/2000/svg'><script>alert(1)</script></svg>"))
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/system/user/profile/avatar", &buf).
		WithContext(auth.WithUser(context.Background(), &auth.User{UserID: 1, UserName: "admin"}))
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.ProfileAvatar(rec, req)

	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if code, _ := body["code"].(float64); code != 601 || !strings.Contains(rec.Body.String(), "PNG") {
		t.Fatalf("expected SVG avatar rejected with warn, got %s", rec.Body.String())
	}
}
