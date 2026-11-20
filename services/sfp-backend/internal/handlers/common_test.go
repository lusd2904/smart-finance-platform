package handlers

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lusd2904/smart-finance-platform/services/sfp-backend/internal/config"
)

func newMultipartUpload(t *testing.T, filename string, content []byte) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/common/upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func TestCommonUploadRejectsHTMLAndBlocksTraversal(t *testing.T) {
	tmp := t.TempDir()
	srv := &Server{
		Config: &config.Config{
			UploadPath:   tmp,
			UploadPrefix: "/profile",
			DownloadPath: tmp,
		},
	}

	// 1. .html / .htm must be rejected to prevent stored XSS.
	for _, bad := range []string{"xss.html", "XSS.HTM", "../evil.html"} {
		rec := httptest.NewRecorder()
		srv.CommonUpload(rec, newMultipartUpload(t, bad, []byte("<script>alert(1)</script>")))
		var resp map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("bad json for %s: %v", bad, err)
		}
		if code, _ := resp["code"].(float64); code != 601 {
			t.Fatalf("%s expected warn code 601, got %v body=%s", bad, code, rec.Body.String())
		}
	}

	// 2. Traversal filename like ../../../evil.txt must store strictly as uuid.txt inside upload dir.
	rec := httptest.NewRecorder()
	srv.CommonUpload(rec, newMultipartUpload(t, "../../../evil.txt", []byte("hello")))
	var resp map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("parse response: %v", err)
	}
	if code, _ := resp["code"].(float64); code != 200 {
		t.Fatalf("expected 200, got %v body=%s", code, rec.Body.String())
	}
	newName, _ := resp["newFileName"].(string)
	if !strings.HasSuffix(newName, ".txt") || strings.Contains(newName, "evil") || strings.Contains(newName, "..") || strings.Contains(newName, "/") {
		t.Fatalf("stored filename must be uuid+ext, got %q", newName)
	}
	// Ensure nothing was written outside tmp.
	if _, err := os.Stat(filepath.Join(filepath.Dir(tmp), "evil.txt")); !os.IsNotExist(err) {
		t.Fatalf("path traversal wrote file outside upload dir")
	}
}

func TestCommonDownloadBlocksTraversalAndSymlinks(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	secretFile := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secretFile, []byte("TOP_SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	goodFile := filepath.Join(base, "report.txt")
	if err := os.WriteFile(goodFile, []byte("OK_DATA"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkFile := filepath.Join(base, "escape.txt")
	if err := os.Symlink(secretFile, linkFile); err != nil {
		t.Fatal(err)
	}

	srv := &Server{
		Config: &config.Config{
			UploadPath:   base,
			DownloadPath: base,
		},
	}

	// Traversal & symlink escape attempts on /common/download
	for _, attack := range []string{"../../../etc/passwd", "/etc/passwd", "../secret.txt", "escape.txt", "a\r\nX-Injected: 1"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/common/download?fileName="+url.QueryEscape(attack), nil)
		srv.CommonDownload(rec, req)
		if strings.Contains(rec.Body.String(), "TOP_SECRET") || strings.Contains(rec.Body.String(), "root:") {
			t.Fatalf("download leaked secret for %q", attack)
		}
		var resp map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("expected JSON warn for %q, got %q", attack, rec.Body.String())
		}
		if code, _ := resp["code"].(float64); code != 601 {
			t.Fatalf("attack %q expected warn 601, got %v", attack, code)
		}
	}

	// Traversal & symlink escape attempts on /common/download/resource
	for _, attack := range []string{"../../../etc/passwd", "/../../../etc/passwd", "/escape.txt"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/common/download/resource?resource="+url.QueryEscape(attack), nil)
		srv.CommonDownloadResource(rec, req)
		if strings.Contains(rec.Body.String(), "TOP_SECRET") || strings.Contains(rec.Body.String(), "root:") {
			t.Fatalf("download resource leaked secret for %q", attack)
		}
		var resp map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("expected JSON warn for resource %q, got %q", attack, rec.Body.String())
		}
		if code, _ := resp["code"].(float64); code != 601 {
			t.Fatalf("resource attack %q expected warn 601, got %v", attack, code)
		}
	}

	// Legitimate download succeeds with properly formatted Content-Disposition
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/common/download?fileName=report.txt", nil)
	srv.CommonDownload(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "OK_DATA" {
		t.Fatalf("valid download failed: code=%d body=%q", rec.Code, rec.Body.String())
	}
	disp := rec.Header().Get("Content-Disposition")
	if !strings.HasPrefix(disp, "attachment;") || !strings.Contains(disp, "report.txt") {
		t.Fatalf("unexpected Content-Disposition: %q", disp)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff header")
	}
}
