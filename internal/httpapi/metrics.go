package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Metrics renders the Prometheus text format by hand; the few series we need don't justify a client library.
// shortcut: request latency is a sum/count summary, not a histogram; switch to client_golang if you need p99 from Prometheus.
type Metrics struct {
	mu       sync.Mutex
	requests map[[3]string]uint64  // route, method, status class -> count
	seconds  map[[2]string]float64 // route, method -> total seconds
	counts   map[[2]string]uint64
	gauges   func(ctx context.Context) (map[string]float64, error)
}

func NewMetrics(gauges func(ctx context.Context) (map[string]float64, error)) *Metrics {
	return &Metrics{requests: map[[3]string]uint64{}, seconds: map[[2]string]float64{}, counts: map[[2]string]uint64{}, gauges: gauges}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) { r.status = code; r.ResponseWriter.WriteHeader(code) }

// Wrap records every request under its route pattern (not the raw path, which would explode cardinality).
func (m *Metrics) Wrap(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		mux.ServeHTTP(rec, r)
		_, pattern := mux.Handler(r)
		if pattern == "" {
			pattern = "unmatched"
		}
		route := strings.TrimPrefix(pattern, r.Method+" ")
		class := fmt.Sprintf("%dxx", rec.status/100)
		m.mu.Lock()
		m.requests[[3]string{route, r.Method, class}]++
		m.seconds[[2]string{route, r.Method}] += time.Since(start).Seconds()
		m.counts[[2]string{route, r.Method}]++
		m.mu.Unlock()
	})
}

func (m *Metrics) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var b strings.Builder
	m.mu.Lock()
	b.WriteString("# TYPE sandypay_http_requests_total counter\n")
	for _, k := range sortedKeys3(m.requests) {
		fmt.Fprintf(&b, "sandypay_http_requests_total{route=%q,method=%q,status=%q} %d\n", k[0], k[1], k[2], m.requests[k])
	}
	b.WriteString("# TYPE sandypay_http_request_duration_seconds summary\n")
	for _, k := range sortedKeys2(m.counts) {
		fmt.Fprintf(&b, "sandypay_http_request_duration_seconds_sum{route=%q,method=%q} %g\n", k[0], k[1], m.seconds[k])
		fmt.Fprintf(&b, "sandypay_http_request_duration_seconds_count{route=%q,method=%q} %d\n", k[0], k[1], m.counts[k])
	}
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	gauges, err := m.gauges(ctx)
	if err != nil {
		http.Error(w, "metrics unavailable", http.StatusServiceUnavailable)
		return
	}
	names := make([]string, 0, len(gauges))
	for name := range gauges {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		metric := name
		if i := strings.IndexByte(name, '{'); i >= 0 {
			metric = name[:i]
		}
		fmt.Fprintf(&b, "# TYPE %s gauge\n%s %g\n", metric, name, gauges[name])
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	_, _ = w.Write([]byte(b.String()))
}

func sortedKeys3(m map[[3]string]uint64) [][3]string {
	keys := make([][3]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return strings.Join(keys[i][:], "|") < strings.Join(keys[j][:], "|") })
	return keys
}

func sortedKeys2(m map[[2]string]uint64) [][2]string {
	keys := make([][2]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i][0]+keys[i][1] < keys[j][0]+keys[j][1] })
	return keys
}
