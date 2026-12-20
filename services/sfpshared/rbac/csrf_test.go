package rbac

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestExtractRequestTokenAndBearerHeader(t *testing.T) {
	// Header takes precedence over cookie.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer header-tok")
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "cookie-tok"})
	tok, fromCookie, err := ExtractRequestToken(req)
	if err != nil || fromCookie || tok != "header-tok" {
		t.Fatalf("expected header token, got tok=%q fromCookie=%v err=%v", tok, fromCookie, err)
	}
	if got := BearerHeaderForRequest(req); got != "Bearer header-tok" {
		t.Fatalf("expected explicit header preserved, got %q", got)
	}

	// Malformed Authorization header fails closed without falling back to cookie.
	badReq := httptest.NewRequest(http.MethodGet, "/", nil)
	badReq.Header.Set("Authorization", "Basic abc")
	badReq.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "cookie-tok"})
	if _, _, err := ExtractRequestToken(badReq); err == nil {
		t.Fatal("expected malformed Authorization header to fail closed")
	}

	// Falls back to HttpOnly session cookie.
	cookieReq := httptest.NewRequest(http.MethodGet, "/", nil)
	cookieReq.AddCookie(&http.Cookie{Name: SessionCookieName, Value: " cookie-tok "})
	tok, fromCookie, err = ExtractRequestToken(cookieReq)
	if err != nil || !fromCookie || tok != "cookie-tok" {
		t.Fatalf("expected cookie token, got tok=%q fromCookie=%v err=%v", tok, fromCookie, err)
	}
	if got := BearerHeaderForRequest(cookieReq); got != "Bearer cookie-tok" {
		t.Fatalf("expected synthesized Bearer header, got %q", got)
	}

	// Empty request fails closed.
	emptyReq := httptest.NewRequest(http.MethodGet, "/", nil)
	if _, _, err := ExtractRequestToken(emptyReq); err == nil {
		t.Fatal("expected missing token to fail")
	}
	if got := BearerHeaderForRequest(emptyReq); got != "" {
		t.Fatalf("expected empty bearer header, got %q", got)
	}
}

func TestValidateCookieCSRF(t *testing.T) {
	// Safe methods bypass CSRF check.
	getReq := httptest.NewRequest(http.MethodGet, "/", nil)
	if err := ValidateCookieCSRF(getReq); err != nil {
		t.Fatalf("GET should bypass CSRF check, got %v", err)
	}

	// Mutating method missing cookie or header fails.
	postNoCookie := httptest.NewRequest(http.MethodPost, "/", nil)
	postNoCookie.Header.Set(CSRFHeaderName, "csrf-1")
	if err := ValidateCookieCSRF(postNoCookie); !errors.Is(err, ErrCSRFInvalid) {
		t.Fatalf("expected ErrCSRFInvalid without cookie, got %v", err)
	}

	postNoHeader := httptest.NewRequest(http.MethodPost, "/", nil)
	postNoHeader.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: "csrf-1"})
	if err := ValidateCookieCSRF(postNoHeader); !errors.Is(err, ErrCSRFInvalid) {
		t.Fatalf("expected ErrCSRFInvalid without header, got %v", err)
	}

	// Mismatched header fails.
	postMismatch := httptest.NewRequest(http.MethodDelete, "/", nil)
	postMismatch.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: "csrf-1"})
	postMismatch.Header.Set(CSRFHeaderName, "csrf-2")
	if err := ValidateCookieCSRF(postMismatch); !errors.Is(err, ErrCSRFInvalid) {
		t.Fatalf("expected ErrCSRFInvalid on mismatch, got %v", err)
	}

	// Matching primary header passes.
	postOK := httptest.NewRequest(http.MethodPost, "/", nil)
	postOK.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: "csrf-1"})
	postOK.Header.Set(CSRFHeaderName, "csrf-1")
	if err := ValidateCookieCSRF(postOK); err != nil {
		t.Fatalf("expected valid primary CSRF header to pass, got %v", err)
	}

	// Matching alternate header passes.
	putAltOK := httptest.NewRequest(http.MethodPut, "/", nil)
	putAltOK.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: "csrf-2"})
	putAltOK.Header.Set(AltCSRFHeaderName, "csrf-2")
	if err := ValidateCookieCSRF(putAltOK); err != nil {
		t.Fatalf("expected valid alternate CSRF header to pass, got %v", err)
	}
}
