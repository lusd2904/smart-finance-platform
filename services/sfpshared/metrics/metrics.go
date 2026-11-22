// Package metrics provides a zero-dependency Prometheus text-format exporter,
// HTTP instrumentation middleware, and dependency-aware /readyz probes.
package metrics

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lusd2904/smart-finance-platform/services/sfpshared/logx"
)

var defaultBuckets = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0}

// maxPathSeries 限制 path 标签的不同取值数量（P8），超出后归入 "/:other"。
const maxPathSeries = 1000

type reqKey struct {
	service string
	method  string
	path    string
	status  string
}

type counterKey struct {
	name  string
	label string
	val   string
}

type histData struct {
	counts []uint64
	sum    float64
	total  uint64
}

const maxLabelCounters = 200

type Registry struct {
	service  string
	mu       sync.RWMutex
	reqs     map[reqKey]uint64
	counters map[counterKey]uint64
	durs     map[string]*histData
	gauges   map[string]float64
	db       *sql.DB
}

func New(service string) *Registry {
	return &Registry{
		service:  service,
		reqs:     map[reqKey]uint64{},
		counters: map[counterKey]uint64{},
		durs:     map[string]*histData{},
		gauges:   map[string]float64{},
	}
}

func (r *Registry) AttachDB(db *sql.DB) {
	r.mu.Lock()
	r.db = db
	r.mu.Unlock()
}

func (r *Registry) SetGauge(name string, val float64) {
	r.mu.Lock()
	r.gauges[name] = val
	r.mu.Unlock()
}

// IncCounter 递增带单标签的有界业务计数器（超出序列数上限时归入 "other"）。
func (r *Registry) IncCounter(name, labelName, labelVal string) {
	if r == nil || name == "" {
		return
	}
	if labelVal == "" {
		labelVal = "unknown"
	}
	k := counterKey{name: name, label: labelName, val: labelVal}
	r.mu.Lock()
	if _, ok := r.counters[k]; !ok && len(r.counters) >= maxLabelCounters {
		k.val = "other"
	}
	r.counters[k]++
	r.mu.Unlock()
}

func (r *Registry) ObserveHTTP(method, path string, status int, dur time.Duration) {
	normPath := NormalizePath(path)
	// FIX 2026-11-22 (P8): 未匹配路由（404 扫描请求等）统一归为一个标签，避免基数膨胀。
	if status == http.StatusNotFound {
		normPath = "/:unmatched"
	}
	st := strconv.Itoa(status)
	sec := dur.Seconds()
	dk := method + "|" + normPath
	r.mu.Lock()
	if _, exists := r.durs[dk]; !exists && len(r.durs) >= maxPathSeries {
		normPath = "/:other"
		dk = method + "|" + normPath
	}
	k := reqKey{service: r.service, method: method, path: normPath, status: st}
	r.reqs[k]++
	h := r.durs[dk]
	if h == nil {
		h = &histData{counts: make([]uint64, len(defaultBuckets))}
		r.durs[dk] = h
	}
	for i, b := range defaultBuckets {
		if sec <= b {
			h.counts[i]++
		}
	}
	h.sum += sec
	h.total++
	r.mu.Unlock()
}

// Middleware records http_requests_total and http_request_duration_seconds
// while preserving http.Hijacker / http.Flusher for WebSocket and SSE routes.
func (r *Registry) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/metrics" {
			next.ServeHTTP(w, req)
			return
		}
		// FIX 2026-11-22 (E3c): 统一 request-id——沿用上游（nginx / 网关）传入的 X-Request-ID，缺失时生成，
		// 并回写到响应头，便于跨服务日志关联。
		rid := strings.TrimSpace(req.Header.Get("X-Request-ID"))
		if rid == "" || len(rid) > 128 {
			rid = newRequestID()
			req.Header.Set("X-Request-ID", rid)
		}
		w.Header().Set("X-Request-ID", rid)
		req = req.WithContext(logx.WithRequestID(req.Context(), rid))
		start := time.Now()
		rw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rw, req)
		r.ObserveHTTP(req.Method, req.URL.Path, rw.status, time.Since(start))
	})
}

func (r *Registry) Handler() http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		// FIX 2026-11-22 (S13d): 设置 METRICS_TOKEN 后，/metrics 需携带 Authorization: Bearer <token>
		// （Prometheus 侧配置 authorization.credentials）；未设置时保持兼容（仅建议内网访问）。
		if tok := strings.TrimSpace(os.Getenv("METRICS_TOKEN")); tok != "" {
			got := strings.TrimSpace(strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
			if subtle.ConstantTimeCompare([]byte(got), []byte(tok)) != 1 {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		r.WritePrometheus(w)
	}
}

func (r *Registry) WritePrometheus(w io.Writer) {
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	r.mu.RLock()
	reqs := make([]reqKey, 0, len(r.reqs))
	reqVals := make(map[reqKey]uint64, len(r.reqs))
	for k, v := range r.reqs {
		reqs = append(reqs, k)
		reqVals[k] = v
	}
	durs := make([]string, 0, len(r.durs))
	durCopy := make(map[string]histData, len(r.durs))
	for k, h := range r.durs {
		durs = append(durs, k)
		cp := make([]uint64, len(h.counts))
		copy(cp, h.counts)
		durCopy[k] = histData{counts: cp, sum: h.sum, total: h.total}
	}
	gKeys := make([]string, 0, len(r.gauges))
	gVals := make(map[string]float64, len(r.gauges))
	for k, v := range r.gauges {
		gKeys = append(gKeys, k)
		gVals[k] = v
	}
	cKeys := make([]counterKey, 0, len(r.counters))
	cVals := make(map[counterKey]uint64, len(r.counters))
	for k, v := range r.counters {
		cKeys = append(cKeys, k)
		cVals[k] = v
	}
	db := r.db
	r.mu.RUnlock()

	sort.Slice(reqs, func(i, j int) bool {
		if reqs[i].path != reqs[j].path {
			return reqs[i].path < reqs[j].path
		}
		if reqs[i].method != reqs[j].method {
			return reqs[i].method < reqs[j].method
		}
		return reqs[i].status < reqs[j].status
	})
	sort.Strings(durs)
	sort.Strings(gKeys)

	fmt.Fprintln(w, "# HELP http_requests_total Total HTTP requests processed.")
	fmt.Fprintln(w, "# TYPE http_requests_total counter")
	for _, k := range reqs {
		fmt.Fprintf(w, "http_requests_total{service=%q,method=%q,path=%q,status=%q} %d\n",
			k.service, k.method, k.path, k.status, reqVals[k])
	}

	fmt.Fprintln(w, "# HELP http_request_duration_seconds HTTP request latency histogram.")
	fmt.Fprintln(w, "# TYPE http_request_duration_seconds histogram")
	for _, dk := range durs {
		parts := strings.SplitN(dk, "|", 2)
		method, path := parts[0], parts[1]
		h := durCopy[dk]
		for i, b := range defaultBuckets {
			fmt.Fprintf(w, "http_request_duration_seconds_bucket{service=%q,method=%q,path=%q,le=\"%g\"} %d\n",
				r.service, method, path, b, h.counts[i])
		}
		fmt.Fprintf(w, "http_request_duration_seconds_bucket{service=%q,method=%q,path=%q,le=\"+Inf\"} %d\n",
			r.service, method, path, h.total)
		fmt.Fprintf(w, "http_request_duration_seconds_sum{service=%q,method=%q,path=%q} %.6f\n",
			r.service, method, path, h.sum)
		fmt.Fprintf(w, "http_request_duration_seconds_count{service=%q,method=%q,path=%q} %d\n",
			r.service, method, path, h.total)
	}

	fmt.Fprintln(w, "# HELP go_goroutines Number of goroutines.")
	fmt.Fprintln(w, "# TYPE go_goroutines gauge")
	fmt.Fprintf(w, "go_goroutines{service=%q} %d\n", r.service, runtime.NumGoroutine())

	fmt.Fprintln(w, "# HELP go_memstats_alloc_bytes Bytes of allocated heap objects.")
	fmt.Fprintln(w, "# TYPE go_memstats_alloc_bytes gauge")
	fmt.Fprintf(w, "go_memstats_alloc_bytes{service=%q} %d\n", r.service, mem.Alloc)

	if db != nil {
		st := db.Stats()
		fmt.Fprintln(w, "# HELP sfp_db_open_connections Current open database connections.")
		fmt.Fprintln(w, "# TYPE sfp_db_open_connections gauge")
		fmt.Fprintf(w, "sfp_db_open_connections{service=%q} %d\n", r.service, st.OpenConnections)
		fmt.Fprintf(w, "sfp_db_in_use_connections{service=%q} %d\n", r.service, st.InUse)
		fmt.Fprintf(w, "sfp_db_idle_connections{service=%q} %d\n", r.service, st.Idle)
	}

	for _, k := range gKeys {
		fmt.Fprintf(w, "%s{service=%q} %g\n", k, r.service, gVals[k])
	}
	sort.Slice(cKeys, func(i, j int) bool {
		if cKeys[i].name != cKeys[j].name {
			return cKeys[i].name < cKeys[j].name
		}
		if cKeys[i].label != cKeys[j].label {
			return cKeys[i].label < cKeys[j].label
		}
		return cKeys[i].val < cKeys[j].val
	})
	for _, k := range cKeys {
		if k.label != "" {
			fmt.Fprintf(w, "%s{service=%q,%s=%q} %d\n", k.name, r.service, k.label, k.val, cVals[k])
		} else {
			fmt.Fprintf(w, "%s{service=%q} %d\n", k.name, r.service, cVals[k])
		}
	}
}

func newRequestID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return hex.EncodeToString(b[:])
}

// NormalizePath collapses numeric IDs and high-cardinality dynamic path segments
// (ticker symbols, hex job IDs) so Prometheus series cardinality stays bounded.
func NormalizePath(path string) string {
	if path == "" || path == "/" {
		return "/"
	}
	parts := strings.Split(path, "/")
	for i, seg := range parts {
		if seg == "" {
			continue
		}
		if isDigits(seg) || isHexID(seg) {
			parts[i] = ":id"
			continue
		}
		if i > 0 && (parts[i-1] == "symbols" || parts[i-1] == "jobs" || parts[i-1] == "orders" || parts[i-1] == "research") &&
			seg != "list" && seg != "detail" && seg != "sync" && seg != "ratings" && seg != "earnings" && seg != "overview" {
			parts[i] = ":param"
		}
	}
	return strings.Join(parts, "/")
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return len(s) > 0
}

func isHexID(s string) bool {
	if len(s) < 16 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') || r == '-') {
			return false
		}
	}
	return true
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := w.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("hijacker not supported")
}

// Check represents a single dependency health probe for /readyz.
type Check struct {
	Name string
	Fn   func(context.Context) error
}

func ReadyzHandler(service string, checks ...Check) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		results := make(map[string]string, len(checks))
		okAll := true
		for _, chk := range checks {
			if chk.Fn == nil {
				continue
			}
			if err := chk.Fn(ctx); err != nil {
				okAll = false
				results[chk.Name] = "error: " + err.Error()
			} else {
				results[chk.Name] = "ok"
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if !okAll {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":  map[bool]string{true: "ok", false: "degraded"}[okAll],
			"service": service,
			"checks":  results,
		})
	}
}
