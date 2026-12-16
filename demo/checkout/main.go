// Command checkout is the demo service of the Incident Copilot environment.
// It serves a fake checkout endpoint, exposes Prometheus metrics, logs JSON
// to stdout and has endpoints that inject failures on demand.
// It uses only the standard library, so the module needs no go.sum.
package main

import (
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"sort"
	"strconv"
	"sync"
	"time"
)

var latencyBuckets = []float64{0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5}

type server struct {
	log *slog.Logger

	mu           sync.Mutex
	errorRate    float64
	errorsUntil  time.Time
	extraLatency time.Duration
	latencyUntil time.Time

	requests     map[int]uint64 // by status code
	bucketCounts []uint64       // non-cumulative, one per latencyBuckets entry
	durationSum  float64
	durationN    uint64
}

func newServer(log *slog.Logger) *server {
	return &server{log: log, requests: map[int]uint64{}, bucketCounts: make([]uint64, len(latencyBuckets))}
}

func (s *server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /checkout", s.checkout)
	mux.HandleFunc("GET /metrics", s.metrics)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	mux.HandleFunc("POST /chaos/errors", s.chaosErrors)
	mux.HandleFunc("POST /chaos/latency", s.chaosLatency)
	mux.HandleFunc("POST /chaos/oom", s.chaosOOM)
	mux.HandleFunc("POST /chaos/reset", s.chaosReset)
	return mux
}

func (s *server) checkout(w http.ResponseWriter, _ *http.Request) {
	start := time.Now()
	s.mu.Lock()
	now := time.Now()
	var extra time.Duration
	if now.Before(s.latencyUntil) {
		extra = s.extraLatency
	}
	fail := now.Before(s.errorsUntil) && rand.Float64() < s.errorRate
	s.mu.Unlock()

	time.Sleep(time.Duration(20+rand.IntN(40))*time.Millisecond + extra)

	code := http.StatusOK
	if fail {
		code = http.StatusInternalServerError
	}
	w.WriteHeader(code)
	elapsed := time.Since(start)
	s.observe(code, elapsed.Seconds())

	attrs := []any{"path", "/checkout", "code", code, "duration_ms", elapsed.Milliseconds()}
	if fail {
		s.log.Error("checkout failed: payment provider returned an error", attrs...)
		fmt.Fprintln(w, `{"status":"error"}`)
		return
	}
	s.log.Info("checkout completed", attrs...)
	fmt.Fprintln(w, `{"status":"ok"}`)
}

func (s *server) observe(code int, seconds float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests[code]++
	s.durationSum += seconds
	s.durationN++
	for i, le := range latencyBuckets {
		if seconds <= le {
			s.bucketCounts[i]++
			break
		}
	}
}

// metrics writes the Prometheus text exposition format.
func (s *server) metrics(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")

	fmt.Fprintln(w, "# HELP http_requests_total Requests to /checkout by status code.")
	fmt.Fprintln(w, "# TYPE http_requests_total counter")
	codes := make([]int, 0, len(s.requests))
	for c := range s.requests {
		codes = append(codes, c)
	}
	sort.Ints(codes)
	for _, c := range codes {
		fmt.Fprintf(w, "http_requests_total{code=\"%d\"} %d\n", c, s.requests[c])
	}

	fmt.Fprintln(w, "# HELP http_request_duration_seconds Latency of /checkout requests.")
	fmt.Fprintln(w, "# TYPE http_request_duration_seconds histogram")
	var cumulative uint64
	for i, le := range latencyBuckets {
		cumulative += s.bucketCounts[i]
		fmt.Fprintf(w, "http_request_duration_seconds_bucket{le=\"%s\"} %d\n", strconv.FormatFloat(le, 'g', -1, 64), cumulative)
	}
	fmt.Fprintf(w, "http_request_duration_seconds_bucket{le=\"+Inf\"} %d\n", s.durationN)
	fmt.Fprintf(w, "http_request_duration_seconds_sum %g\n", s.durationSum)
	fmt.Fprintf(w, "http_request_duration_seconds_count %d\n", s.durationN)
}

func durationParam(r *http.Request) (time.Duration, error) {
	v := r.URL.Query().Get("duration")
	if v == "" {
		return 10 * time.Minute, nil
	}
	return time.ParseDuration(v)
}

// POST /chaos/errors?rate=0.5&duration=10m
func (s *server) chaosErrors(w http.ResponseWriter, r *http.Request) {
	rate := 0.5
	if v := r.URL.Query().Get("rate"); v != "" {
		var err error
		if rate, err = strconv.ParseFloat(v, 64); err != nil || rate < 0 || rate > 1 {
			http.Error(w, "rate must be a number between 0 and 1", http.StatusBadRequest)
			return
		}
	}
	d, err := durationParam(r)
	if err != nil {
		http.Error(w, "invalid duration", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.errorRate, s.errorsUntil = rate, time.Now().Add(d)
	s.mu.Unlock()
	s.log.Warn("chaos: error injection enabled", "rate", rate, "duration", d.String())
	fmt.Fprintf(w, "errors: rate=%g for %s\n", rate, d)
}

// POST /chaos/latency?ms=1500&duration=10m
func (s *server) chaosLatency(w http.ResponseWriter, r *http.Request) {
	ms := 1500
	if v := r.URL.Query().Get("ms"); v != "" {
		var err error
		if ms, err = strconv.Atoi(v); err != nil || ms < 0 {
			http.Error(w, "ms must be a non-negative integer", http.StatusBadRequest)
			return
		}
	}
	d, err := durationParam(r)
	if err != nil {
		http.Error(w, "invalid duration", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.extraLatency, s.latencyUntil = time.Duration(ms)*time.Millisecond, time.Now().Add(d)
	s.mu.Unlock()
	s.log.Warn("chaos: latency injection enabled", "extra_ms", ms, "duration", d.String())
	fmt.Fprintf(w, "latency: +%dms for %s\n", ms, d)
}

// POST /chaos/oom: allocate and keep memory until the container hits its limit.
func (s *server) chaosOOM(w http.ResponseWriter, _ *http.Request) {
	s.log.Warn("chaos: memory leak started")
	go func() {
		var leaked [][]byte
		for {
			b := make([]byte, 1<<20)
			for i := 0; i < len(b); i += 4096 {
				b[i] = 1 // touch every page so it is resident
			}
			leaked = append(leaked, b)
			s.log.Warn("chaos: leaking memory", "leaked_mib", len(leaked))
			time.Sleep(100 * time.Millisecond)
		}
	}()
	fmt.Fprintln(w, "oom: leaking 10 MiB/s until the container is OOMKilled")
}

// POST /chaos/reset: stop error and latency injection.
func (s *server) chaosReset(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	s.errorsUntil, s.latencyUntil = time.Time{}, time.Time{}
	s.mu.Unlock()
	s.log.Info("chaos: reset")
	fmt.Fprintln(w, "reset")
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	addr := ":8080"
	log.Info("checkout listening", "addr", addr)
	if err := http.ListenAndServe(addr, newServer(log).routes()); err != nil {
		log.Error("server stopped", "error", err.Error())
		os.Exit(1)
	}
}
