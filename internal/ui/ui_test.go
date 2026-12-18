package ui_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"incidentcopilot/internal/core"
	"incidentcopilot/internal/store/memory"
	"incidentcopilot/internal/ui"
)

const postmortemMD = "# Postmortem: HighErrorRate\n\n- **Status:** resolved\n\n## Summary\n\nErrors <b>spiked</b>.\n"

func newServer(t *testing.T, incs ...core.Incident) *httptest.Server {
	t.Helper()
	store := memory.New()
	for _, inc := range incs {
		if err := store.Save(context.Background(), inc); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	ui.Register(mux, store, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func get(t *testing.T, srv *httptest.Server, path string) (int, string, string) {
	t.Helper()
	resp, err := http.Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), string(b)
}

func incident(id, alertname string, started time.Time) core.Incident {
	return core.Incident{
		ID: id, GroupKey: "{}:{alertname=\"" + alertname + "\"}", Status: core.StatusFiring, StartedAt: started,
		CommonLabels: map[string]string{"alertname": alertname, "namespace": "demo", "severity": "critical"},
		Alerts: []core.Alert{{Status: core.StatusFiring, Labels: map[string]string{"alertname": alertname},
			Annotations: map[string]string{"summary": "checkout is failing"}, StartsAt: started}},
	}
}

// resolvedIncident has triage and postmortem analyses, evidence from two
// sources (one with a script tag in a log line) and a pipeline error.
func resolvedIncident() core.Incident {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	end := t0.Add(7 * time.Minute)
	inc := incident("abc123", "HighErrorRate", t0)
	inc.Status, inc.EndedAt = core.StatusResolved, &end
	inc.Evidence = []core.Evidence{
		{Source: core.SourceLoki, Kind: "log_lines", Title: "checkout errors", Timestamp: t0,
			Summary: `level=error msg="<script>alert(1)</script>"`},
		{Source: core.SourcePrometheus, Kind: "metric", Title: "5xx rate", Timestamp: t0, Summary: "rate 0.4/s"},
	}
	inc.Analyses = []core.Analysis{
		{Mode: core.ModeTriage, Summary: "Triage summary here", ProbableCause: "Bad deploy of checkout",
			Model: "claude-sonnet-5-5", LLM: true, GeneratedAt: t0,
			Timeline: []core.TimelineEvent{{Timestamp: t0, Source: "alertmanager", Description: "HighErrorRate fired"}}},
		{Mode: core.ModePostmortem, Summary: "Postmortem summary", ProbableCause: "Bad deploy",
			Model: "deterministic", GeneratedAt: end, PostmortemMarkdown: postmortemMD,
			Timeline: []core.TimelineEvent{{Timestamp: end, Source: "alertmanager", Description: "HighErrorRate resolved"}}},
	}
	inc.Errors = []core.PipelineError{{Time: end, Stage: core.StageNotifier, Component: "slack", Message: "status 500"}}
	return inc
}

func TestList(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		incs      []core.Incident
		wantOrder []string // substrings that must appear in this order
	}{
		{"empty", nil, []string{"No incidents yet"}},
		{"most recent first", []core.Incident{
			incident("old", "OldAlert", t0),
			incident("new", "NewAlert", t0.Add(time.Hour)),
			incident("mid", "MidAlert", t0.Add(time.Minute)),
		}, []string{"/incidents/new", "/incidents/mid", "/incidents/old"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, ctype, body := get(t, newServer(t, tt.incs...), "/")
			if code != http.StatusOK || !strings.HasPrefix(ctype, "text/html") {
				t.Fatalf("got %d %q", code, ctype)
			}
			if !strings.Contains(body, `http-equiv="refresh" content="10"`) {
				t.Error("missing 10 s auto refresh")
			}
			pos := 0
			for _, want := range tt.wantOrder {
				i := strings.Index(body[pos:], want)
				if i < 0 {
					t.Fatalf("%q missing or out of order", want)
				}
				pos += i
			}
			for _, inc := range tt.incs {
				for _, want := range []string{"demo", "critical", "firing"} {
					if !strings.Contains(body, want) {
						t.Errorf("list misses %q for %s", want, inc.ID)
					}
				}
			}
		})
	}
}

func TestListPages(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var incs []core.Incident
	for i := range 120 {
		incs = append(incs, incident(fmt.Sprintf("inc%03d", i), "Alert", t0.Add(time.Duration(i)*time.Minute)))
	}
	srv := newServer(t, incs...)
	tests := []struct {
		path      string
		first     string // most recent incident on the page
		rows      int
		prev, nxt bool
		distinct  bool // one of the real pages, counted in the "listed once" check
	}{
		{"/", "inc119", 50, false, true, true},
		{"/?page=2", "inc069", 50, true, true, true},
		{"/?page=3", "inc019", 20, true, false, true},
		// Invalid values fall back to the first page.
		{"/?page=99999999999999999999", "inc119", 50, false, true, false},
		{"/?page=abc", "inc119", 50, false, true, false},
		{"/?page=-3", "inc119", 50, false, true, false},
		{"/?page=0", "inc119", 50, false, true, false},
		{"/?page=1000001", "inc119", 50, false, true, false}, // above maxPage
	}
	seen := map[string]int{}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			_, _, body := get(t, srv, tt.path)
			rows := strings.Count(body, `<a href="/incidents/`)
			if rows != tt.rows || !strings.Contains(body, `/incidents/`+tt.first+`"`) {
				t.Errorf("rows = %d, want %d starting at %s", rows, tt.rows, tt.first)
			}
			if strings.Contains(body, "← Newer") != tt.prev || strings.Contains(body, "Older →") != tt.nxt {
				t.Errorf("navigation links: want newer=%v older=%v", tt.prev, tt.nxt)
			}
			if tt.distinct {
				for _, inc := range incs {
					if strings.Contains(body, `/incidents/`+inc.ID+`"`) {
						seen[inc.ID]++
					}
				}
			}
		})
	}
	for _, inc := range incs {
		if seen[inc.ID] != 1 {
			t.Errorf("%s listed %d times across pages, want once", inc.ID, seen[inc.ID])
		}
	}
}

func TestListPageAfterLast(t *testing.T) {
	srv := newServer(t, incident("only", "Alert", time.Now()))
	code, _, body := get(t, srv, "/?page=4")
	if code != http.StatusOK || !strings.Contains(body, "No incidents on this page") || !strings.Contains(body, "Back to the first page") {
		t.Fatalf("got %d: %s", code, body)
	}
}

// failingStore fails every read, to check the UI's error handling.
type failingStore struct{ core.Store }

func (failingStore) Get(context.Context, string) (core.Incident, error) {
	return core.Incident{}, errors.New("store down")
}

func (failingStore) List(context.Context, int) ([]core.Incident, error) {
	return nil, errors.New("store down")
}

func TestStoreErrors(t *testing.T) {
	mux := http.NewServeMux()
	ui.Register(mux, failingStore{}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for _, path := range []string{"/", "/incidents/x", "/incidents/x/postmortem.md"} {
		t.Run(path, func(t *testing.T) {
			code, _, body := get(t, srv, path)
			if code != http.StatusInternalServerError || strings.Contains(body, "store down") {
				t.Fatalf("got %d %q, want 500 without internal details", code, body)
			}
		})
	}
}

func TestDetail(t *testing.T) {
	openai := incident("oai", "OpenAIAlert", time.Now())
	openai.Analyses = []core.Analysis{{Mode: core.ModeTriage, Summary: "s", Model: "gpt-5.4-mini", LLM: true, GeneratedAt: time.Now()}}
	srv := newServer(t, resolvedIncident(), incident("fresh", "Fresh", time.Now()), openai)
	tests := []struct {
		name     string
		path     string
		wantCode int
		want     []string
		notWant  []string
	}{
		{"all sections", "/incidents/abc123", http.StatusOK, []string{
			`id="alerts"`, "checkout is failing",
			`id="triage"`, "Triage summary here", "Bad deploy of checkout",
			`id="timeline"`, "HighErrorRate resolved",
			`id="evidence"`, "<summary>loki (1)</summary>", "<summary>prometheus (1)</summary>", "5xx rate",
			`id="postmortem"`, "<h1>Postmortem: HighErrorRate</h1>", "<strong>Status:</strong>", "/incidents/abc123/postmortem.md",
			`id="errors"`, "status 500",
			"Deterministic (no LLM)", // latest analysis
			"LLM · Claude · claude-sonnet-5-5",
		}, nil},
		{"untrusted content is escaped", "/incidents/abc123", http.StatusOK,
			[]string{"&lt;script&gt;alert(1)&lt;/script&gt;", "&lt;b&gt;spiked&lt;/b&gt;"},
			[]string{"<script>", "<b>spiked"}},
		{"no analysis yet", "/incidents/fresh", http.StatusOK,
			[]string{"The triage is not ready yet", "No evidence collected", "postmortem is written when"}, nil},
		{"openai badge", "/incidents/oai", http.StatusOK,
			[]string{`<span class="badge llm">LLM · OpenAI · gpt-5.4-mini</span>`}, []string{"Deterministic (no LLM)"}},
		{"unknown id", "/incidents/nope", http.StatusNotFound, []string{"Incident not found"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, ctype, body := get(t, srv, tt.path)
			if code != tt.wantCode || !strings.HasPrefix(ctype, "text/html") {
				t.Fatalf("got %d %q, want %d text/html", code, ctype, tt.wantCode)
			}
			for _, w := range tt.want {
				if !strings.Contains(body, w) {
					t.Errorf("body misses %q", w)
				}
			}
			for _, w := range tt.notWant {
				if strings.Contains(body, w) {
					t.Errorf("body contains %q", w)
				}
			}
		})
	}
}

func TestPostmortemDownload(t *testing.T) {
	srv := newServer(t, resolvedIncident(), incident("fresh", "Fresh", time.Now()))
	tests := []struct {
		name      string
		path      string
		wantCode  int
		wantType  string
		wantBody  string
		substring bool
	}{
		{"resolved", "/incidents/abc123/postmortem.md", http.StatusOK, "text/markdown", postmortemMD, false},
		{"no postmortem yet", "/incidents/fresh/postmortem.md", http.StatusNotFound, "text/plain", "no postmortem yet", true},
		{"unknown id", "/incidents/nope/postmortem.md", http.StatusNotFound, "text/html", "Incident not found", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, ctype, body := get(t, srv, tt.path)
			if code != tt.wantCode || !strings.HasPrefix(ctype, tt.wantType) {
				t.Fatalf("got %d %q, want %d %s", code, ctype, tt.wantCode, tt.wantType)
			}
			if tt.substring && !strings.Contains(body, tt.wantBody) || !tt.substring && body != tt.wantBody {
				t.Errorf("body = %q, want %q", body, tt.wantBody)
			}
		})
	}
}
