package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"incidentcopilot/internal/app"
	"incidentcopilot/internal/core"
)

func newApp(t *testing.T) (*app.App, *httptest.Server) {
	t.Helper()
	// Zero Config: no optional variable set.
	return newAppWith(t, app.Config{})
}

func newAppWith(t *testing.T, cfg app.Config) (*app.App, *httptest.Server) {
	t.Helper()
	// Keep the Kubernetes collector off even when the tests run in a pod.
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	a := app.New(cfg, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	srv := httptest.NewServer(a.Mux)
	t.Cleanup(func() {
		srv.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := a.Service.Shutdown(ctx); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})
	return a, srv
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../../testdata/alertmanager/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func post(t *testing.T, srv *httptest.Server, body string) *http.Response {
	t.Helper()
	resp, err := http.Post(srv.URL+"/webhook/alertmanager", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func getJSON(t *testing.T, srv *httptest.Server, path string, v any) int {
	t.Helper()
	resp, err := http.Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if v != nil && resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
	}
	return resp.StatusCode
}

func wait(t *testing.T, a *app.App) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := a.Service.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestWebhookLifecycleWithDefaults(t *testing.T) {
	a, srv := newApp(t)

	if resp := post(t, srv, fixture(t, "firing.json")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("firing: status %d", resp.StatusCode)
	}
	wait(t, a)
	var list []core.Incident
	getJSON(t, srv, "/api/incidents", &list)
	if len(list) != 1 || list[0].Status != core.StatusFiring {
		t.Fatalf("after firing: %+v", list)
	}
	id := list[0].ID
	var inc core.Incident
	if code := getJSON(t, srv, "/api/incidents/"+id, &inc); code != http.StatusOK {
		t.Fatalf("get: status %d", code)
	}
	if len(inc.Analyses) != 1 || inc.Analyses[0].Mode != core.ModeTriage || inc.Analyses[0].LLM {
		t.Fatalf("triage analyses = %+v", inc.Analyses)
	}

	if resp := post(t, srv, fixture(t, "resolved.json")); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("resolved: status %d", resp.StatusCode)
	}
	wait(t, a)
	getJSON(t, srv, "/api/incidents/"+id, &inc)
	if inc.Status != core.StatusResolved || inc.EndedAt == nil || inc.EndedAt.IsZero() {
		t.Fatalf("after resolved: status %s endedAt %v", inc.Status, inc.EndedAt)
	}
	pm, _ := inc.LatestAnalysis()
	if pm.Mode != core.ModePostmortem || strings.TrimSpace(pm.PostmortemMarkdown) == "" {
		t.Fatalf("postmortem = %+v", pm)
	}
	if len(pm.Timeline) == 0 || !slices.IsSortedFunc(pm.Timeline, func(x, y core.TimelineEvent) int { return x.Timestamp.Compare(y.Timestamp) }) {
		t.Fatalf("timeline not sorted or empty: %+v", pm.Timeline)
	}

	other := strings.Replace(fixture(t, "firing.json"), "CheckoutHighErrorRate\\\"}", "Other\\\"}", 1)
	post(t, srv, other)
	wait(t, a)
	getJSON(t, srv, "/api/incidents", &list)
	if len(list) != 2 || list[0].ID == list[1].ID {
		t.Fatalf("different groupKey did not create a new incident: %+v", list)
	}
}

func TestHTTPErrors(t *testing.T) {
	_, srv := newApp(t)
	tests := []struct {
		name   string
		method string
		path   string
		body   string
		want   int
	}{
		{"healthz", http.MethodGet, "/healthz", "", http.StatusOK},
		{"unknown incident", http.MethodGet, "/api/incidents/nope", "", http.StatusNotFound},
		{"not JSON", http.MethodPost, "/webhook/alertmanager", "{not json", http.StatusBadRequest},
		{"missing groupKey", http.MethodPost, "/webhook/alertmanager", `{"version":"4","status":"firing","alerts":[{}]}`, http.StatusBadRequest},
		{"bad status", http.MethodPost, "/webhook/alertmanager", `{"version":"4","groupKey":"g","status":"weird","alerts":[{}]}`, http.StatusBadRequest},
		{"no alerts", http.MethodPost, "/webhook/alertmanager", `{"version":"4","groupKey":"g","status":"firing","alerts":[]}`, http.StatusBadRequest},
		{"ui index", http.MethodGet, "/", "", http.StatusOK},
		{"ui unknown incident", http.MethodGet, "/incidents/nope", "", http.StatusNotFound},
		{"still healthy", http.MethodGet, "/healthz", "", http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(tt.method, srv.URL+tt.path, strings.NewReader(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != tt.want {
				t.Fatalf("status %d, want %d", resp.StatusCode, tt.want)
			}
		})
	}
}

func TestSlackNotifications(t *testing.T) {
	tests := []struct {
		name      string
		status    int
		wantPosts int // for open + resolve
		wantErrs  int // slack errors recorded on the incident
	}{
		{"slack ok", http.StatusOK, 2, 0},
		{"slack 500: retried once, error recorded", http.StatusInternalServerError, 4, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			var bodies []string
			slack := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				mu.Lock()
				bodies = append(bodies, string(b))
				mu.Unlock()
				w.WriteHeader(tt.status)
			}))
			defer slack.Close()
			a, srv := newAppWith(t, app.Config{SlackWebhookURL: slack.URL, PublicURL: "http://copilot.test"})

			post(t, srv, fixture(t, "firing.json"))
			wait(t, a)
			post(t, srv, fixture(t, "resolved.json"))
			wait(t, a)

			var list []core.Incident
			getJSON(t, srv, "/api/incidents", &list)
			if len(list) != 1 || list[0].Status != core.StatusResolved || len(list[0].Analyses) != 2 {
				t.Fatalf("pipeline did not complete: %+v", list)
			}
			inc := list[0]
			slackErrs := 0
			for _, e := range inc.Errors {
				if e.Stage == core.StageNotifier && e.Component == "slack" {
					slackErrs++
				}
			}
			if slackErrs != tt.wantErrs {
				t.Errorf("slack errors on incident = %d, want %d: %+v", slackErrs, tt.wantErrs, inc.Errors)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(bodies) != tt.wantPosts {
				t.Fatalf("slack posts = %d, want %d", len(bodies), tt.wantPosts)
			}
			link := "http://copilot.test/incidents/" + inc.ID
			open, resolved := bodies[0], bodies[len(bodies)-1]
			for _, w := range []string{"Incident: CheckoutHighErrorRate", "critical", "Triage", "Probable cause", link} {
				if !strings.Contains(open, w) {
					t.Errorf("open message misses %q: %s", w, open)
				}
			}
			for _, w := range []string{"Resolved: CheckoutHighErrorRate", "Duration", "Postmortem summary", link} {
				if !strings.Contains(resolved, w) {
					t.Errorf("resolve message misses %q: %s", w, resolved)
				}
			}
		})
	}
}

func TestLokiCollectorRegisteredOnlyWithLokiURL(t *testing.T) {
	var hits atomic.Int32
	loki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write([]byte(`{"status":"success","data":{"resultType":"streams","result":[]}}`))
	}))
	defer loki.Close()

	tests := []struct {
		name     string
		lokiURL  string
		wantLoki bool
	}{
		{"without LOKI_URL", "", false},
		{"with LOKI_URL", loki.URL, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("KUBERNETES_SERVICE_HOST", "") // keep the Kubernetes collector off
			hits.Store(0)
			a := app.New(app.Config{LokiURL: tt.lokiURL}, slog.New(slog.NewJSONHandler(io.Discard, nil)))
			srv := httptest.NewServer(a.Mux)
			defer srv.Close()
			post(t, srv, fixture(t, "firing.json"))
			wait(t, a)
			var list []core.Incident
			getJSON(t, srv, "/api/incidents", &list)
			if len(list) != 1 {
				t.Fatalf("incidents = %+v", list)
			}
			got := slices.ContainsFunc(list[0].Evidence, func(e core.Evidence) bool { return e.Source == core.SourceLoki })
			if got != tt.wantLoki || (hits.Load() > 0) != tt.wantLoki {
				t.Fatalf("loki evidence = %v, loki hits = %d, want %v", got, hits.Load(), tt.wantLoki)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := a.Service.Shutdown(ctx); err != nil {
				t.Errorf("shutdown: %v", err)
			}
		})
	}
}

// TestKubernetesCollectorRegistration checks that the Kubernetes collector is
// registered only with cluster access. The fake API server denies every call,
// so a registered collector shows up as a recorded "kubernetes" error while
// the analysis still completes.
func TestKubernetesCollectorRegistration(t *testing.T) {
	var hits atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,"message":"events is forbidden: User \"test\" cannot list resource \"events\""}`))
	}))
	defer api.Close()

	dir := t.TempDir()
	valid := filepath.Join(dir, "valid")
	invalid := filepath.Join(dir, "invalid")
	kubeconfig := "apiVersion: v1\nkind: Config\nclusters:\n- name: t\n  cluster:\n    server: " + api.URL +
		"\ncontexts:\n- name: t\n  context:\n    cluster: t\n    user: t\ncurrent-context: t\nusers:\n- name: t\n  user: {}\n"
	if err := os.WriteFile(valid, []byte(kubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(invalid, []byte("not: [valid"), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name         string
		kubeconfig   string
		wantRegister bool
	}{
		{"outside the cluster without KUBECONFIG", "", false},
		{"invalid KUBECONFIG", invalid, false},
		{"valid KUBECONFIG", valid, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("KUBERNETES_SERVICE_HOST", "")
			hits.Store(0)
			var logs bytes.Buffer
			a := app.New(app.Config{Kubeconfig: tt.kubeconfig}, slog.New(slog.NewJSONHandler(&logs, nil)))
			srv := httptest.NewServer(a.Mux)
			defer srv.Close()
			post(t, srv, fixture(t, "firing.json"))
			wait(t, a)
			var list []core.Incident
			getJSON(t, srv, "/api/incidents", &list)
			if len(list) != 1 {
				t.Fatalf("incidents = %+v", list)
			}
			inc := list[0]
			gotErr := slices.ContainsFunc(inc.Errors, func(e core.PipelineError) bool {
				return e.Component == "kubernetes" && strings.Contains(e.Message, "forbidden")
			})
			if gotErr != tt.wantRegister || (hits.Load() > 0) != tt.wantRegister {
				t.Fatalf("kubernetes error recorded = %v, API hits = %d, want registered %v; errors %+v", gotErr, hits.Load(), tt.wantRegister, inc.Errors)
			}
			if disabled := strings.Contains(logs.String(), "kubernetes collector disabled"); disabled == tt.wantRegister {
				t.Errorf("disabled log = %v, want %v", disabled, !tt.wantRegister)
			}
			if _, ok := inc.LatestAnalysis(); !ok {
				t.Errorf("no analysis: the pipeline must complete despite the collector error")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := a.Service.Shutdown(ctx); err != nil {
				t.Errorf("shutdown: %v", err)
			}
		})
	}
}
