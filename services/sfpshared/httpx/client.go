package httpx

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const llmAllowedPrivateHostsEnv = "LLM_ALLOWED_PRIVATE_HOSTS"

var (
	// restrictedPrefixes are unconditionally blocked for all outbound HTTP clients
	// (including LLM clients even when LLM_ALLOWED_PRIVATE_HOSTS is configured).
	restrictedPrefixes = []netip.Prefix{
		netip.MustParsePrefix("169.254.0.0/16"),     // Link-local / AWS, GCP, Azure IMDS
		netip.MustParsePrefix("100.100.100.200/32"), // Alibaba Cloud metadata
		netip.MustParsePrefix("fd00:ec2::254/128"),  // AWS EC2 IPv6 IMDS
		netip.MustParsePrefix("192.0.0.0/24"),       // IETF protocol assignments (RFC 6890)
		netip.MustParsePrefix("198.18.0.0/15"),      // Benchmarking (RFC 2544)
	}
	// cgnatPrefix covers RFC 6598 shared address space (Tailscale / cloud CGNAT).
	cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")
)

func ipToAddr(ip net.IP) (netip.Addr, bool) {
	if ip == nil {
		return netip.Addr{}, false
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func isRestrictedAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsInterfaceLocalMulticast() || addr.IsUnspecified() {
		return true
	}
	for _, p := range restrictedPrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func isPrivateOrRestrictedAddr(addr netip.Addr) bool {
	if isRestrictedAddr(addr) {
		return true
	}
	addr = addr.Unmap()
	return addr.IsLoopback() || addr.IsPrivate() || cgnatPrefix.Contains(addr)
}

func isRestrictedDestIP(ip net.IP) bool {
	addr, ok := ipToAddr(ip)
	if !ok {
		return true
	}
	return isRestrictedAddr(addr)
}

func isPrivateOrRestrictedIP(ip net.IP) bool {
	addr, ok := ipToAddr(ip)
	if !ok {
		return true
	}
	return isPrivateOrRestrictedAddr(addr)
}

func isRestrictedHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	return h == "" || h == "metadata.google.internal" || h == "metadata.goog"
}

type allowedPrivateEntry struct {
	prefix netip.Prefix
	addr   netip.Addr
	host   string
	port   string
}

type privateHostAllowlist struct {
	entries []allowedPrivateEntry
}

var (
	llmAllowlistMu  sync.RWMutex
	llmAllowlistRaw string
	llmAllowlistVal privateHostAllowlist
)

func loadLLMPrivateAllowlist() privateHostAllowlist {
	raw := os.Getenv(llmAllowedPrivateHostsEnv)
	llmAllowlistMu.RLock()
	if raw == llmAllowlistRaw {
		val := llmAllowlistVal
		llmAllowlistMu.RUnlock()
		return val
	}
	llmAllowlistMu.RUnlock()

	parsed := parsePrivateHostAllowlist(raw)
	llmAllowlistMu.Lock()
	llmAllowlistRaw = raw
	llmAllowlistVal = parsed
	llmAllowlistMu.Unlock()
	return parsed
}

func parsePrivateHostAllowlist(raw string) privateHostAllowlist {
	var out privateHostAllowlist
	for _, part := range strings.Split(raw, ",") {
		item := strings.TrimSpace(part)
		if item == "" {
			continue
		}
		// 1. CIDR prefix (e.g. 10.0.0.0/8, 100.123.98.0/24, fd00::/8)
		if strings.Contains(item, "/") {
			if p, err := netip.ParsePrefix(item); err == nil {
				out.entries = append(out.entries, allowedPrivateEntry{prefix: p.Masked()})
			}
			continue
		}
		// 2. Exact IP without port (e.g. 100.123.98.52, 127.0.0.1, ::1)
		if addr, err := netip.ParseAddr(strings.Trim(item, "[]")); err == nil {
			out.entries = append(out.entries, allowedPrivateEntry{addr: addr.Unmap()})
			continue
		}
		// 3. ip:port or host:port (e.g. 100.123.98.52:20129, [::1]:8080, ollama:11434)
		if h, p, err := net.SplitHostPort(item); err == nil {
			portNum, perr := strconv.Atoi(p)
			if perr != nil || portNum <= 0 || portNum > 65535 {
				continue
			}
			h = strings.TrimSpace(h)
			if addr, aerr := netip.ParseAddr(h); aerr == nil {
				out.entries = append(out.entries, allowedPrivateEntry{addr: addr.Unmap(), port: p})
				continue
			}
			normHost := strings.ToLower(strings.TrimSuffix(h, "."))
			if !isRestrictedHost(normHost) {
				out.entries = append(out.entries, allowedPrivateEntry{host: normHost, port: p})
			}
			continue
		}
		// 4. Bare hostname without port (e.g. ollama.internal)
		normHost := strings.ToLower(strings.TrimSuffix(item, "."))
		if !isRestrictedHost(normHost) && !strings.ContainsAny(normHost, " \t/:") {
			out.entries = append(out.entries, allowedPrivateEntry{host: normHost})
		}
	}
	return out
}

func (a privateHostAllowlist) allows(origHost, origPort string, resolvedAddr netip.Addr, resolvedPort string) bool {
	if !resolvedAddr.IsValid() {
		return false
	}
	resolvedAddr = resolvedAddr.Unmap()
	// Cloud metadata & unconditionally restricted IPs/hosts can NEVER be allowlisted.
	if isRestrictedAddr(resolvedAddr) {
		return false
	}
	normOrigHost := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(origHost), "."))
	if normOrigHost != "" && isRestrictedHost(normOrigHost) {
		return false
	}
	for _, entry := range a.entries {
		if entry.prefix.IsValid() {
			if entry.prefix.Contains(resolvedAddr) {
				return true
			}
			continue
		}
		if entry.addr.IsValid() {
			if entry.addr == resolvedAddr && (entry.port == "" || entry.port == resolvedPort) {
				return true
			}
			continue
		}
		if entry.host != "" && normOrigHost != "" && entry.host == normOrigHost {
			if entry.port == "" || (entry.port == origPort && entry.port == resolvedPort) {
				return true
			}
		}
	}
	return false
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
	if isRestrictedHost(host) {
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

func llmDialControl(origHost, origPort string) func(network, address string, c syscall.RawConn) error {
	return func(_, address string, _ syscall.RawConn) error {
		if origHost != "" && isRestrictedHost(origHost) {
			return fmt.Errorf("blocked restricted metadata host %q", origHost)
		}
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		addr, err := netip.ParseAddr(host)
		if err != nil {
			return fmt.Errorf("invalid resolved IP %q", host)
		}
		addr = addr.Unmap()
		if isRestrictedAddr(addr) {
			return fmt.Errorf("blocked restricted/metadata IP %s", addr)
		}
		if isPrivateOrRestrictedAddr(addr) {
			allowlist := loadLLMPrivateAllowlist()
			if !allowlist.allows(origHost, origPort, addr, port) {
				return fmt.Errorf("blocked private IP %s:%s (not in %s)", addr, port, llmAllowedPrivateHostsEnv)
			}
		}
		return nil
	}
}

// NewLLMHTTPClient constructs a dedicated *http.Client with explicit dial, TLS,
// response-header, and idle-connection timeouts so long-running LLM requests
// never share or hang on http.DefaultClient / http.DefaultTransport.
//
// Security hardening (D1-10):
//   - Automatic redirects are disabled (CheckRedirect returns http.ErrUseLastResponse).
//   - Loopback, RFC1918, and RFC6598 CGNAT (100.64.0.0/10) private IPs are blocked
//     by default unless explicitly allowlisted via LLM_ALLOWED_PRIVATE_HOSTS
//     (comma-separated IP, CIDR, ip:port, or host:port).
//   - Cloud metadata & restricted destinations (169.254.0.0/16, 100.100.100.200/32,
//     fd00:ec2::254/128, 192.0.0.0/24, 198.18.0.0/15, link-local, unspecified,
//     multicast) are NEVER allowlisted.
func NewLLMHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 300 * time.Second
	}
	headerTimeout := 120 * time.Second
	if timeout < headerTimeout {
		headerTimeout = timeout
	}
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				origHost, origPort, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				if isRestrictedHost(origHost) {
					return nil, fmt.Errorf("blocked restricted metadata host %q", origHost)
				}
				dialer := &net.Dialer{
					Timeout:   10 * time.Second,
					KeepAlive: 30 * time.Second,
					Control:   llmDialControl(origHost, origPort),
				}
				return dialer.DialContext(ctx, network, addr)
			},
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
// fetching (news/IR pages): no environment proxy, blocks loopback/private/CGNAT/
// link-local/metadata IPs at both dial and redirect time, and caps redirects.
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
