package httpx

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

func isRestrictedDestIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil && ip4[0] == 169 && ip4[1] == 254 {
		return true
	}
	return false
}

func isPrivateOrRestrictedIP(ip net.IP) bool {
	if isRestrictedDestIP(ip) {
		return true
	}
	return ip.IsLoopback() || ip.IsPrivate()
}

func validateTargetURL(u *url.URL, blockPrivate bool) error {
	if u == nil {
		return errors.New("empty URL")
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
	if u.User != nil {
		return errors.New("URL userinfo is not allowed")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || host == "metadata.google.internal" || host == "metadata.goog" {
		return errors.New("restricted metadata host")
	}
	if ip := net.ParseIP(host); ip != nil {
		if blockPrivate && isPrivateOrRestrictedIP(ip) {
			return fmt.Errorf("blocked private or restricted IP %s", ip)
		}
		if !blockPrivate && isRestrictedDestIP(ip) {
			return fmt.Errorf("blocked restricted IP %s", ip)
		}
	}
	return nil
}

func dialControl(blockPrivate bool) func(network, address string, c syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip := net.ParseIP(host)
		if ip == nil {
			return fmt.Errorf("invalid resolved IP %q", host)
		}
		if blockPrivate {
			if isPrivateOrRestrictedIP(ip) {
				return fmt.Errorf("blocked private or restricted IP %s", ip)
			}
			return nil
		}
		if isRestrictedDestIP(ip) {
			return fmt.Errorf("blocked link-local/metadata IP %s", ip)
		}
		return nil
	}
}

// NewLLMHTTPClient constructs a dedicated *http.Client with explicit dial, TLS,
// response-header, and idle-connection timeouts so long-running LLM requests
// never share or hang on http.DefaultClient / http.DefaultTransport.
// It allows local/private LAN AI gateways (Ollama/vLLM) while blocking cloud
// metadata / link-local / unspecified / multicast destinations at dial and redirect time.
func NewLLMHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	headerTimeout := 120 * time.Second
	if timeout < headerTimeout {
		headerTimeout = timeout
	}
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   dialControl(false),
	}
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return validateTargetURL(req.URL, false)
		},
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           dialer.DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          64,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: headerTimeout,
			ExpectContinueTimeout: 1 * time.Second,
		},
	}
}

// NewSafePublicHTTPClient constructs an *http.Client for untrusted external URL
// fetching (news/IR pages): no environment proxy, blocks loopback/private/link-local
// IPs at both dial and redirect time, and caps redirects.
func NewSafePublicHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	dialer := &net.Dialer{
		Timeout:   5 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   dialControl(true),
	}
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			return validateTargetURL(req.URL, true)
		},
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           dialer.DialContext,
			MaxIdleConns:          32,
			MaxIdleConnsPerHost:   8,
			IdleConnTimeout:       60 * time.Second,
			TLSHandshakeTimeout:   8 * time.Second,
			ResponseHeaderTimeout: timeout,
			ExpectContinueTimeout: 1 * time.Second,
		},
	}
}

// ValidatePublicURL verifies that raw is an http(s) URL pointing to a non-private,
// non-restricted host (resolving DNS only at dial time via NewSafePublicHTTPClient).
func ValidatePublicURL(raw string) (*url.URL, error) {
	u, err := url.ParseRequestURI(strings.TrimSpace(raw))
	if err != nil {
		return nil, err
	}
	if err := validateTargetURL(u, true); err != nil {
		return nil, err
	}
	return u, nil
}

// SafeHTTPDialCheck exposes context-aware validation for callers needing explicit
// pre-check hooks (e.g. unit tests).
func SafeHTTPDialCheck(ctx context.Context, rawURL string) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	_, err := ValidatePublicURL(rawURL)
	return err
}
