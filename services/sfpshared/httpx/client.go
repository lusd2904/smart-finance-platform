package httpx

import (
	"net"
	"net/http"
	"time"
)

// NewLLMHTTPClient constructs a dedicated *http.Client with explicit dial, TLS,
// response-header, and idle-connection timeouts so long-running LLM requests
// never share or hang on http.DefaultClient / http.DefaultTransport.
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
	}
	return &http.Client{
		Timeout: timeout,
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
