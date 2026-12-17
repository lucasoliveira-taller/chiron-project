package loki_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"incidentcopilot/internal/collector/loki"
	"incidentcopilot/internal/core"
)

var (
	// from is in a non-UTC zone to check that the summary is rendered in UTC.
	from = time.Date(2026, 12, 16, 11, 0, 0, 0, time.FixedZone("BRT", -3*3600))
	to   = from.Add(30 * time.Minute)
)

// value is one Loki [timestamp, line] pair, offset from `from`.
type value struct {
	at   time.Duration
	line string
}

// fakeLoki serves /loki/api/v1/query_range with the given streams and records
// the last query parameters.
type fakeLoki struct {
	mu      sync.Mutex
	params  url.Values
	calls   int
	status  int
	streams [][]value
}

func (f *fakeLoki) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.params = r.URL.Query()
	f.calls++
	f.mu.Unlock()
	if r.URL.Path != "/loki/api/v1/query_range" {
		http.NotFound(w, r)
		return
	}
	if f.status != 0 {
		http.Error(w, "loki exploded", f.status)
		return
	}
	type stream struct {
		Stream map[string]string `json:"stream"`
		Values [][2]string       `json:"values"`
	}
	resp := struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string   `json:"resultType"`
			Result     []stream `json:"result"`
		} `json:"data"`
	}{Status: "success"}
	resp.Data.ResultType = "streams"
	resp.Data.Result = []stream{}
	for i, vs := range f.streams {
		s := stream{Stream: map[string]string{"namespace": "shop", "pod": fmt.Sprintf("checkout-%d", i)}}
		for _, v := range vs {
			s.Values = append(s.Values, [2]string{strconv.FormatInt(from.Add(v.at).UnixNano(), 10), v.line})
		}
		resp.Data.Result = append(resp.Data.Result, s)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (f *fakeLoki) last() (url.Values, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.params, f.calls
}

func newLoki(t *testing.T, f *fakeLoki) loki.Collector {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return loki.Collector{URL: srv.URL + "/", Client: srv.Client()}
}

func checkoutIncident() core.Incident {
	return core.Incident{ID: "inc-1", CommonLabels: map[string]string{"namespace": "shop", "service": "checkout"}}
}

func slogLine(at time.Duration, orderID string, n int) value {
	return value{at, fmt.Sprintf(`{"time":"%s","level":"ERROR","msg":"checkout failed","order_id":"%s","error":"payment %d failed"}`,
		from.Add(at).UTC().Format(time.RFC3339Nano), orderID, n)}
}

func plainLine(at time.Duration, conn int) value {
	return value{at, fmt.Sprintf("%s WARN db timeout after %dms conn=%d", from.Add(at).UTC().Format(time.RFC3339), 100+conn, conn)}
}

func TestCollectDeduplicates(t *testing.T) {
	t.Parallel()
	f := &fakeLoki{streams: [][]value{
		{ // stream 0: out of order, its earliest slog line is at +5m
			slogLine(9*time.Minute, "7c9e6679-7425-40de-944b-e07fc1f90ae7", 123),
			slogLine(5*time.Minute, "f47ac10b-58cc-4372-a567-0e02b2c3d479", 456),
			plainLine(8*time.Minute, 17),
		},
		{ // stream 1: holds the earliest slog line (+2m) and plain line (+4m)
			slogLine(7*time.Minute, "550e8400-e29b-41d4-a716-446655440000", 789),
			slogLine(2*time.Minute, "6ba7b810-9dad-11d1-80b4-00c04fd430c8", 42),
			plainLine(4*time.Minute, 3),
		},
	}}
	evs, err := newLoki(t, f).Collect(context.Background(), checkoutIncident(), from, to)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(evs) != 1 {
		t.Fatalf("got %d evidences, want 1", len(evs))
	}
	ev := evs[0]
	if ev.Source != core.SourceLoki || ev.Kind != "log_lines" {
		t.Errorf("Source/Kind = %q/%q, want loki/log_lines", ev.Source, ev.Kind)
	}
	entries, ok := ev.Data.([]loki.Entry)
	if !ok {
		t.Fatalf("Data is %T, want []loki.Entry", ev.Data)
	}
	want := []loki.Entry{
		{Message: "ERROR checkout failed error=payment 42 failed", Count: 4, FirstSeen: from.Add(2 * time.Minute).UTC()},
		{Message: plainLine(4*time.Minute, 3).line, Count: 2, FirstSeen: from.Add(4 * time.Minute).UTC()},
	}
	if len(entries) != len(want) {
		t.Fatalf("got %d entries %+v, want %d", len(entries), entries, len(want))
	}
	for i, w := range want {
		g := entries[i]
		if g.Message != w.Message || g.Count != w.Count || !g.FirstSeen.Equal(w.FirstSeen) {
			t.Errorf("entry %d = %+v, want %+v", i, g, w)
		}
	}
	if !ev.Timestamp.Equal(from.Add(2 * time.Minute)) {
		t.Errorf("Timestamp = %v, want earliest line %v", ev.Timestamp, from.Add(2*time.Minute))
	}
	for _, s := range []string{
		from.UTC().Format(time.RFC3339),                      // 2026-12-16T14:00:00Z
		to.UTC().Format(time.RFC3339),                        // window end
		from.Add(2 * time.Minute).UTC().Format(time.RFC3339), // first seen
		"4x", "2x",
	} {
		if !strings.Contains(ev.Summary, s) {
			t.Errorf("Summary missing %q:\n%s", s, ev.Summary)
		}
	}
	if strings.Contains(ev.Summary, "-03:00") {
		t.Errorf("Summary has non-UTC timestamps:\n%s", ev.Summary)
	}
}

func TestCollectBoundsOutput(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("lorem ipsum dolor sit amet ", 40) // > maxMessageBytes
	var vs []value
	for i := range 200 {
		// Distinct after normalization: the discriminator has no digits.
		id := string(rune('g'+i/20)) + string(rune('g'+i%20))
		vs = append(vs, value{time.Duration(i) * time.Second, "ERROR failure kind " + id + " " + long})
	}
	f := &fakeLoki{streams: [][]value{vs}}
	evs, err := newLoki(t, f).Collect(context.Background(), checkoutIncident(), from, to)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(evs) != 1 {
		t.Fatalf("got %d evidences, want 1", len(evs))
	}
	entries, _ := evs[0].Data.([]loki.Entry)
	if len(entries) == 0 || len(entries) > loki.MaxEntries {
		t.Errorf("len(Data) = %d, want 1..%d", len(entries), loki.MaxEntries)
	}
	if n := len(evs[0].Summary); n > loki.MaxSummaryBytes {
		t.Errorf("len(Summary) = %d, want <= %d", n, loki.MaxSummaryBytes)
	}
	if !strings.Contains(evs[0].Summary, "200 distinct messages") || !strings.Contains(evs[0].Summary, "more messages") {
		t.Errorf("Summary should report the dropped messages:\n%s", evs[0].Summary)
	}
}

func TestCollectQuery(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		inc     core.Incident
		want    []string
		wantErr bool
	}{
		{
			name: "service in common labels",
			inc:  checkoutIncident(),
			want: []string{`namespace="shop"`, `app="checkout"`},
		},
		{
			name: "pod in alert labels",
			inc: core.Incident{
				CommonLabels: map[string]string{"namespace": "shop", "service": "checkout"},
				Alerts:       []core.Alert{{Labels: map[string]string{"pod": "checkout-7d9f-abcde"}}},
			},
			want: []string{`namespace="shop"`, `pod="checkout-7d9f-abcde"`},
		},
		{
			name: "all labels from alerts",
			inc: core.Incident{Alerts: []core.Alert{
				{Labels: map[string]string{"alertname": "Other"}},
				{Labels: map[string]string{"namespace": "shop", "service": "checkout"}},
			}},
			want: []string{`namespace="shop"`, `app="checkout"`},
		},
		{
			name:    "no namespace",
			inc:     core.Incident{CommonLabels: map[string]string{"service": "checkout"}},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeLoki{}
			_, err := newLoki(t, f).Collect(context.Background(), tt.inc, from, to)
			params, calls := f.last()
			if tt.wantErr {
				if err == nil {
					t.Fatal("Collect: want error, got nil")
				}
				if calls != 0 {
					t.Errorf("Loki called %d times, want 0", calls)
				}
				return
			}
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			q := params.Get("query")
			for _, s := range append(tt.want, "|~") {
				if !strings.Contains(q, s) {
					t.Errorf("query %q missing %q", q, s)
				}
			}
			if got, want := params.Get("start"), strconv.FormatInt(from.UnixNano(), 10); got != want {
				t.Errorf("start = %s, want %s", got, want)
			}
			if got, want := params.Get("end"), strconv.FormatInt(to.UnixNano(), 10); got != want {
				t.Errorf("end = %s, want %s", got, want)
			}
		})
	}
}

func TestCollectNoLines(t *testing.T) {
	t.Parallel()
	evs, err := newLoki(t, &fakeLoki{}).Collect(context.Background(), checkoutIncident(), from, to)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if len(evs) != 1 {
		t.Fatalf("got %d evidences, want 1", len(evs))
	}
	ev := evs[0]
	if ev.Source != core.SourceLoki || !strings.HasPrefix(ev.Title, "No error logs") {
		t.Errorf("Source/Title = %q/%q, want loki/No error logs...", ev.Source, ev.Title)
	}
	if !strings.Contains(ev.Summary, "no error/warn log lines") || !strings.Contains(ev.Summary, from.UTC().Format(time.RFC3339)) {
		t.Errorf("Summary = %q", ev.Summary)
	}
}

func TestCollectLokiUnavailable(t *testing.T) {
	t.Parallel()
	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()

	tests := []struct {
		name    string
		c       func(t *testing.T) loki.Collector
		wantMsg string
	}{
		{
			name:    "connection refused",
			c:       func(*testing.T) loki.Collector { return loki.Collector{URL: closedURL} },
			wantMsg: "query loki",
		},
		{
			name: "500",
			c: func(t *testing.T) loki.Collector {
				return newLoki(t, &fakeLoki{status: http.StatusInternalServerError})
			},
			wantMsg: "500",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			evs, err := tt.c(t).Collect(ctx, checkoutIncident(), from, to)
			if err == nil {
				t.Fatal("Collect: want error, got nil")
			}
			if len(evs) != 0 {
				t.Errorf("got %d evidences, want 0", len(evs))
			}
			if !strings.Contains(err.Error(), tt.wantMsg) {
				t.Errorf("error %q does not contain %q", err, tt.wantMsg)
			}
		})
	}
}
