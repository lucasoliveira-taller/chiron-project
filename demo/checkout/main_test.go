package main

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newTestServer(t *testing.T) (*httptest.Server, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	ts := httptest.NewServer(newServer(slog.New(slog.NewJSONHandler(&logs, nil))).routes())
	t.Cleanup(ts.Close)
	return ts, &logs
}

func do(t *testing.T, method, url string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func TestErrorsThenReset(t *testing.T) {
	ts, logs := newTestServer(t)

	if code, _ := do(t, "GET", ts.URL+"/checkout"); code != 200 {
		t.Fatalf("healthy checkout: got %d, want 200", code)
	}
	if code, _ := do(t, "POST", ts.URL+"/chaos/errors?rate=1&duration=1m"); code != 200 {
		t.Fatalf("chaos/errors: got %d", code)
	}
	if code, _ := do(t, "GET", ts.URL+"/checkout"); code != 500 {
		t.Fatalf("checkout under errors: got %d, want 500", code)
	}
	if !strings.Contains(logs.String(), `"level":"ERROR"`) {
		t.Errorf("no ERROR log line for a 5xx; logs:\n%s", logs)
	}
	do(t, "POST", ts.URL+"/chaos/reset")
	if code, _ := do(t, "GET", ts.URL+"/checkout"); code != 200 {
		t.Fatalf("checkout after reset: got %d, want 200", code)
	}
}

func TestLatency(t *testing.T) {
	ts, _ := newTestServer(t)
	do(t, "POST", ts.URL+"/chaos/latency?ms=300&duration=1m")
	start := time.Now()
	do(t, "GET", ts.URL+"/checkout")
	if d := time.Since(start); d < 300*time.Millisecond {
		t.Fatalf("checkout took %s, want >= 300ms", d)
	}
}

func TestBadParams(t *testing.T) {
	ts, _ := newTestServer(t)
	for _, u := range []string{"/chaos/errors?rate=2", "/chaos/errors?duration=x", "/chaos/latency?ms=-1"} {
		if code, _ := do(t, "POST", ts.URL+u); code != 400 {
			t.Errorf("%s: got %d, want 400", u, code)
		}
	}
}

func TestMetrics(t *testing.T) {
	ts, _ := newTestServer(t)
	do(t, "POST", ts.URL+"/chaos/errors?rate=1&duration=1m")
	do(t, "GET", ts.URL+"/checkout")
	do(t, "POST", ts.URL+"/chaos/reset")
	do(t, "GET", ts.URL+"/checkout")

	_, body := do(t, "GET", ts.URL+"/metrics")
	for _, want := range []string{
		`http_requests_total{code="200"} 1`,
		`http_requests_total{code="500"} 1`,
		`http_request_duration_seconds_bucket{le="+Inf"} 2`,
		`http_request_duration_seconds_count 2`,
		"# TYPE http_request_duration_seconds histogram",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics missing %q; got:\n%s", want, body)
		}
	}
}
