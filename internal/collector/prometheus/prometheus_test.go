package prometheus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"incidentcopilot/internal/core"
	"incidentcopilot/internal/store/memory"
	"incidentcopilot/internal/summarizer/deterministic"
)

var (
	from = time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	to   = from.Add(30 * time.Minute)
)

func generatorURL(expr string) string {
	return "http://prometheus.monitoring.svc:9090/graph?g0.expr=" + url.QueryEscape(expr) + "&g0.tab=1"
}

func incident(urls ...string) core.Incident {
	inc := core.Incident{ID: "inc-1"}
	for i, u := range urls {
		inc.Alerts = append(inc.Alerts, core.Alert{
			Status:       core.StatusFiring,
			Labels:       map[string]string{"alertname": fmt.Sprintf("Alert%d", i)},
			StartsAt:     from.Add(15 * time.Minute),
			GeneratorURL: u,
		})
	}
	return inc
}

type fakeSeries struct {
	metric map[string]string
	values []float64 // one sample per minute from `from`
}

// matrix renders a successful query_range response.
func matrix(ss ...fakeSeries) string {
	type res struct {
		Metric map[string]string `json:"metric"`
		Values [][2]any          `json:"values"`
	}
	out := []res{}
	for _, s := range ss {
		r := res{Metric: s.metric, Values: [][2]any{}}
		for i, v := range s.values {
			r.Values = append(r.Values, [2]any{from.Add(time.Duration(i) * time.Minute).Unix(), fmt.Sprint(v)})
		}
		out = append(out, r)
	}
	b, _ := json.Marshal(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": out}})
	return string(b)
}

// fakeProm answers query_range with body; the returned func lists the
// queries it got so far.
func fakeProm(t *testing.T, status int, body string) (*httptest.Server, func() []url.Values) {
	t.Helper()
	var mu sync.Mutex
	var got []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query_range" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		mu.Lock()
		got = append(got, r.Form)
		mu.Unlock()
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []url.Values {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
}

func TestCollectSeriesStats(t *testing.T) {
	expr := `sum(rate(http_requests_total{code=~"5.."}[1m])) / sum(rate(http_requests_total[1m]))`
	srv, queries := fakeProm(t, http.StatusOK, matrix(fakeSeries{
		metric: map[string]string{"service": "checkout"},
		values: []float64{0.01, 0.01, 0.01, 0.4, 0.9, 0.7, 0.05},
	}))

	ev, err := New(srv.URL+"/").Collect(context.Background(), incident(generatorURL(expr)), from, to)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(queries()) != 1 {
		t.Fatalf("queries = %d, want 1", len(queries()))
	}
	q := queries()[0]
	wantQuery := map[string]string{
		"query": expr,
		"start": fmt.Sprint(from.Unix()),
		"end":   fmt.Sprint(to.Unix()),
		"step":  "15", // 30m/120 = 15s
	}
	for k, want := range wantQuery {
		if got := q.Get(k); got != want {
			t.Errorf("query param %s = %q, want %q", k, got, want)
		}
	}

	if len(ev) != 1 {
		t.Fatalf("evidence = %d, want 1", len(ev))
	}
	e := ev[0]
	if e.Source != core.SourcePrometheus || e.Kind != "metric" {
		t.Errorf("source/kind = %s/%s", e.Source, e.Kind)
	}
	rise := from.Add(3 * time.Minute)
	if !e.Timestamp.Equal(rise) {
		t.Errorf("timestamp = %s, want rise %s", e.Timestamp, rise)
	}
	st := e.Data.([]Stats)[0]
	if st.Start != 0.01 || st.Peak != 0.9 || st.End != 0.05 {
		t.Errorf("start/peak/end = %v/%v/%v", st.Start, st.Peak, st.End)
	}
	if !st.PeakAt.Equal(from.Add(4*time.Minute)) || !st.EndAt.Equal(from.Add(6*time.Minute)) {
		t.Errorf("peakAt/endAt = %s/%s", st.PeakAt, st.EndAt)
	}
	for _, want := range []string{
		expr,
		`{service="checkout"}`,
		"start 0.01 at 2026-12-16T10:00:00Z",
		"peak 0.9 at 2026-12-16T10:04:00Z",
		"end 0.05 at 2026-12-16T10:06:00Z",
		"started rising at 2026-12-16T10:03:00Z",
	} {
		if !strings.Contains(e.Summary, want) {
			t.Errorf("summary misses %q:\n%s", want, e.Summary)
		}
	}
}

func TestStats(t *testing.T) {
	tests := []struct {
		name     string
		values   []float64
		wantRise int // minute index; -1 for no rise
	}{
		{"step up", []float64{1, 1, 5, 5}, 2},
		{"gradual climb ignores noise below 10%", []float64{10, 10.5, 25, 60, 110}, 2},
		{"flat", []float64{3, 3, 3}, -1},
		{"falling", []float64{5, 4, 1}, -1},
		{"single sample", []float64{7}, -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var s series
			for i, v := range tt.values {
				s.samples = append(s.samples, sample{t: from.Add(time.Duration(i) * time.Minute), v: v})
			}
			st := stats(s)
			switch {
			case tt.wantRise < 0 && st.RiseAt != nil:
				t.Errorf("riseAt = %s, want none", st.RiseAt)
			case tt.wantRise >= 0 && (st.RiseAt == nil || !st.RiseAt.Equal(from.Add(time.Duration(tt.wantRise)*time.Minute))):
				t.Errorf("riseAt = %v, want minute %d", st.RiseAt, tt.wantRise)
			}
		})
	}
}

func TestCollectWithoutSeriesIsEvidence(t *testing.T) {
	tests := []struct {
		name        string
		url         string
		wantQueries int
		wantText    string
	}{
		{"no generatorURL", "", 0, "no PromQL expression"},
		{"generatorURL without expression", "http://prometheus:9090/graph", 0, "no PromQL expression"},
		{"no series returned", generatorURL(`up{job="none"}`), 1, "returned no series"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, queries := fakeProm(t, http.StatusOK, matrix())
			ev, err := New(srv.URL).Collect(context.Background(), incident(tt.url), from, to)
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if len(queries()) != tt.wantQueries {
				t.Errorf("queries = %d, want %d", len(queries()), tt.wantQueries)
			}
			if len(ev) != 1 || ev[0].Kind != "metric_unavailable" || !strings.Contains(ev[0].Summary, tt.wantText) {
				t.Fatalf("evidence = %+v, want one metric_unavailable mentioning %q", ev, tt.wantText)
			}
		})
	}
}

func TestCollectManySeriesRespectsLimit(t *testing.T) {
	var ss []fakeSeries
	for i := range 300 {
		ss = append(ss, fakeSeries{
			metric: map[string]string{"pod": fmt.Sprintf("checkout-%03d-%s", i, strings.Repeat("x", 30))},
			values: []float64{0, float64(i), 0},
		})
	}
	srv, _ := fakeProm(t, http.StatusOK, matrix(ss...))

	ev, err := New(srv.URL).Collect(context.Background(), incident(generatorURL("up")), from, to)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	s := ev[0].Summary
	if len(s) > MaxSummaryBytes {
		t.Errorf("summary is %d bytes, max %d", len(s), MaxSummaryBytes)
	}
	for _, want := range []string{"300 series", "checkout-299-", "checkout-298-", "more series with lower peaks omitted"} {
		if !strings.Contains(s, want) {
			t.Errorf("summary misses %q", want)
		}
	}
	if strings.Contains(s, "checkout-000-") {
		t.Error("summary shows the lowest-peak series")
	}
	if got := len(ev[0].Data.([]Stats)); got != 300 {
		t.Errorf("data has %d series, want 300", got)
	}
}

func TestCollectDeduplicatesExpressions(t *testing.T) {
	srv, queries := fakeProm(t, http.StatusOK, matrix(fakeSeries{values: []float64{1, 2}}))
	u := generatorURL("up")
	ev, err := New(srv.URL).Collect(context.Background(), incident(u, u), from, to)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(queries()) != 1 || len(ev) != 1 {
		t.Errorf("queries = %d, evidence = %d, want 1 and 1", len(queries()), len(ev))
	}
}

func TestCollectPrometheusUnavailable(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close() // connection refused

	srv500, _ := fakeProm(t, http.StatusInternalServerError, "boom")
	srv400, _ := fakeProm(t, http.StatusBadRequest, `{"status":"error","errorType":"bad_data","error":"parse error"}`)

	tests := []struct {
		name     string
		url      string
		wantText string
	}{
		{"connection refused", closed.URL, "query_range"},
		{"500", srv500.URL, "500"},
		{"400 with prometheus error", srv400.URL, "parse error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ev, err := New(tt.url).Collect(context.Background(), incident(generatorURL("up"), ""), from, to)
			if err == nil || !strings.Contains(err.Error(), tt.wantText) || !strings.Contains(err.Error(), "Alert0") {
				t.Fatalf("err = %v, want one mentioning Alert0 and %q", err, tt.wantText)
			}
			// The alert without expression still yields its evidence.
			if len(ev) != 1 || ev[0].Kind != "metric_unavailable" {
				t.Errorf("evidence = %+v", ev)
			}
		})
	}
}

func TestCollectSendsExpressionUnchanged(t *testing.T) {
	// Repeated spaces inside label values and regexes are part of the
	// selector; only the ends of the expression are trimmed.
	expr := `sum(rate(http_requests_total{msg="a  b", path=~"/api  /.*"}[1m]))` + "\n  > 0.1"
	srv, queries := fakeProm(t, http.StatusOK, matrix())

	if _, err := New(srv.URL).Collect(context.Background(), incident(generatorURL("\n  "+expr+"\n")), from, to); err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if got := queries(); len(got) != 1 || got[0].Get("query") != expr {
		t.Errorf("queries = %v, want exactly %q", got, expr)
	}
}

func TestCollectLongInputWithoutExpressionRespectsLimit(t *testing.T) {
	inc := incident("http://prometheus:9090/graph?g0.tab=1&note=" + url.QueryEscape(strings.Repeat("é", 6000)))
	inc.Alerts[0].Labels["alertname"] = strings.Repeat("ã", 3000)

	ev, err := New("http://unused").Collect(context.Background(), inc, from, to)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	s := ev[0].Summary
	if len(s) > MaxSummaryBytes || !utf8.ValidString(s) {
		t.Errorf("summary is %d bytes (max %d), valid UTF-8 = %v", len(s), MaxSummaryBytes, utf8.ValidString(s))
	}
}

func TestCollectWithoutExpressionOmitsGeneratorURL(t *testing.T) {
	secrets := []string{"alice", "s3cr3t", "tok-123", "frag-456", "prometheus.internal"}
	inc := incident("http://alice:s3cr3t@prometheus.internal:9090/graph?g0.tab=1&token=tok-123#frag-456")
	inc.Alerts[0].Labels["alertname"] = "HighErrorRate"

	ev, err := New("http://unused").Collect(context.Background(), inc, from, to)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(ev) != 1 || ev[0].Kind != "metric_unavailable" {
		t.Fatalf("got %+v, want one metric_unavailable evidence", ev)
	}
	b, err := json.Marshal(ev[0])
	if err != nil {
		t.Fatalf("marshal evidence: %v", err)
	}
	for _, s := range secrets {
		if strings.Contains(string(b), s) {
			t.Errorf("evidence contains %q: %s", s, b)
		}
	}
	s := ev[0].Summary
	if !strings.Contains(s, "HighErrorRate") || !strings.Contains(s, "no PromQL expression") {
		t.Errorf("summary does not explain the missing expression: %q", s)
	}
	if len(s) > MaxSummaryBytes || !utf8.ValidString(s) {
		t.Errorf("summary is %d bytes (max %d), valid UTF-8 = %v", len(s), MaxSummaryBytes, utf8.ValidString(s))
	}
}

func TestCollectEmptyAndNonFiniteSeries(t *testing.T) {
	tests := []struct {
		name          string
		values        []float64
		want, notWant string
	}{
		{"series without samples", nil, "1 series had no samples", "NaN"},
		{"series with only non-finite values", []float64{math.NaN(), math.Inf(1)}, "1 series had only NaN/±Inf values", "had no samples"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _ := fakeProm(t, http.StatusOK, matrix(fakeSeries{metric: map[string]string{"pod": "a"}, values: tt.values}))
			ev, err := New(srv.URL).Collect(context.Background(), incident(generatorURL("x")), from, to)
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			s := ev[0].Summary
			if ev[0].Kind != "metric_unavailable" || !strings.Contains(s, tt.want) || strings.Contains(s, tt.notWant) {
				t.Errorf("kind %s, summary:\n%s\nwant %q and not %q", ev[0].Kind, s, tt.want, tt.notWant)
			}
		})
	}
}

func TestCollectNonFiniteValues(t *testing.T) {
	inf := math.Inf(1)
	srv, _ := fakeProm(t, http.StatusOK, matrix(
		fakeSeries{metric: map[string]string{"pod": "a"}, values: []float64{1, inf, math.NaN(), 5, math.Inf(-1), 2}},
		fakeSeries{metric: map[string]string{"pod": "b"}, values: []float64{inf, inf}},
	))

	ev, err := New(srv.URL).Collect(context.Background(), incident(generatorURL("x")), from, to)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if _, err := json.Marshal(ev); err != nil {
		t.Fatalf("evidence does not marshal to JSON: %v", err)
	}
	all := ev[0].Data.([]Stats)
	if len(all) != 1 {
		t.Fatalf("stats = %+v, want only pod a", all)
	}
	if st := all[0]; st.Start != 1 || st.Peak != 5 || st.End != 2 || st.Samples != 3 || st.NonFinite != 3 {
		t.Errorf("stats = %+v", st)
	}
	for _, want := range []string{"3 NaN/±Inf samples ignored", "1 series had only NaN/±Inf values"} {
		if !strings.Contains(ev[0].Summary, want) {
			t.Errorf("summary misses %q:\n%s", want, ev[0].Summary)
		}
	}
}

func TestCollectBadResponse(t *testing.T) {
	tests := []struct {
		name, body, wantText string
	}{
		{"invalid JSON", "{", "decode response"},
		{"error status", `{"status":"error","error":"boom"}`, "boom"},
		{"vector result", `{"status":"success","data":{"resultType":"vector","result":[]}}`, "unexpected result type"},
		{"malformed sample", `{"status":"success","data":{"resultType":"matrix","result":[{"metric":{},"values":[["x","1"]]}]}}`, "malformed sample"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _ := fakeProm(t, http.StatusOK, tt.body)
			_, err := New(srv.URL).Collect(context.Background(), incident(generatorURL("up")), from, to)
			if err == nil || !strings.Contains(err.Error(), tt.wantText) {
				t.Errorf("err = %v, want one mentioning %q", err, tt.wantText)
			}
		})
	}
}

func TestCollectHonoursContext(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer srv.Close()
	defer close(release) // runs before srv.Close, which waits for the handler
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := New(srv.URL).Collect(ctx, incident(generatorURL("up")), from, to)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", err)
	}
}

// okCollector stands for the Loki and Kubernetes collectors.
type okCollector struct{}

func (okCollector) Name() string { return "other" }
func (okCollector) Collect(context.Context, core.Incident, time.Time, time.Time) ([]core.Evidence, error) {
	return []core.Evidence{{Source: core.SourceLoki, Kind: "log_lines", Title: "other evidence"}}, nil
}

// TestPipelineIsolatesPrometheusFailure runs the real core pipeline: a failing
// Prometheus is recorded as a collector error and the other collectors'
// evidence, the analysis and the notification still happen.
func TestPipelineIsolatesPrometheusFailure(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	srv500, _ := fakeProm(t, http.StatusInternalServerError, "boom")

	tests := []struct {
		name, url, wantText string
	}{
		{"connection refused", closed.URL, "query_range"},
		{"500", srv500.URL, "500"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := core.NewService(core.Config{
				Store:      memory.New(),
				Collectors: []core.Collector{New(tt.url), okCollector{}},
				Summarizer: deterministic.Summarizer{},
				Fallback:   deterministic.Summarizer{},
				Logger:     slog.New(slog.NewJSONHandler(io.Discard, nil)),
			})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			defer svc.Shutdown(ctx)

			id, err := svc.Handle(ctx, core.AlertmanagerMessage{
				Version: "4", GroupKey: "g", Status: core.StatusFiring,
				Alerts: []core.AlertmanagerAlert{{
					Status: core.StatusFiring, Labels: map[string]string{"alertname": "CheckoutHighErrorRate"},
					StartsAt: time.Now().Add(-time.Minute), GeneratorURL: generatorURL("up > 0"),
				}},
			})
			if err != nil {
				t.Fatalf("Handle: %v", err)
			}
			if err := svc.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			inc, err := svc.Store().Get(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if len(inc.Evidence) != 1 || inc.Evidence[0].Title != "other evidence" {
				t.Errorf("evidence = %+v, want the other collector's", inc.Evidence)
			}
			if len(inc.Errors) != 1 || inc.Errors[0].Stage != core.StageCollector || inc.Errors[0].Component != "prometheus" ||
				!strings.Contains(inc.Errors[0].Message, tt.wantText) {
				t.Errorf("errors = %+v, want one prometheus collector error mentioning %q", inc.Errors, tt.wantText)
			}
			if len(inc.Analyses) != 1 {
				t.Errorf("analyses = %d, want 1", len(inc.Analyses))
			}
			if _, err := json.Marshal(inc); err != nil {
				t.Errorf("incident does not marshal: %v", err)
			}
		})
	}
}
