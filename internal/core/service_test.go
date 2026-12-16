package core_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"incidentcopilot/internal/core"
	"incidentcopilot/internal/store/memory"
	"incidentcopilot/internal/summarizer/deterministic"
)

var (
	t0 = time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	t1 = t0.Add(20 * time.Minute)
)

func msg(groupKey string, status core.Status, alertnames ...string) core.AlertmanagerMessage {
	m := core.AlertmanagerMessage{Version: "4", GroupKey: groupKey, Status: status, CommonLabels: map[string]string{"service": "checkout"}}
	for _, n := range alertnames {
		a := core.AlertmanagerAlert{Status: status, Labels: map[string]string{"alertname": n}, StartsAt: t0}
		if status == core.StatusResolved {
			a.EndsAt = t1
		}
		m.Alerts = append(m.Alerts, a)
	}
	return m
}

type fakeCollector struct {
	name     string
	evidence []core.Evidence
	err      error
	block    bool // wait for ctx to be done
	ignore   bool // block without honouring ctx (until release is closed)
	release  chan struct{}

	mu       sync.Mutex
	from, to time.Time
}

func (c *fakeCollector) Name() string { return c.name }

func (c *fakeCollector) Collect(ctx context.Context, _ core.Incident, from, to time.Time) ([]core.Evidence, error) {
	c.mu.Lock()
	c.from, c.to = from, to
	c.mu.Unlock()
	switch {
	case c.ignore:
		<-c.release
		return nil, nil
	case c.block:
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return c.evidence, c.err
}

type fakeSummarizer struct{ err error }

func (s fakeSummarizer) Summarize(_ context.Context, _ core.Incident, ev []core.Evidence, mode core.Mode) (core.Analysis, error) {
	if s.err != nil {
		return core.Analysis{}, s.err
	}
	return core.Analysis{Mode: mode, Summary: "fake", Model: "fake-llm", LLM: true}, nil
}

type fakeNotifier struct {
	name string
	err  error

	mu    sync.Mutex
	calls []core.Analysis
}

func (n *fakeNotifier) Name() string { return n.name }

func (n *fakeNotifier) Notify(_ context.Context, inc core.Incident, a core.Analysis) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if latest, _ := inc.LatestAnalysis(); latest.GeneratedAt != a.GeneratedAt || latest.Mode != a.Mode {
		return errors.New("incident does not carry the analysis")
	}
	n.calls = append(n.calls, a)
	return n.err
}

func newService(t *testing.T, cfg core.Config) *core.Service {
	t.Helper()
	if cfg.Store == nil {
		cfg.Store = memory.New()
	}
	if cfg.Summarizer == nil {
		cfg.Summarizer = deterministic.Summarizer{}
	}
	cfg.Fallback = deterministic.Summarizer{}
	cfg.Logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	svc := core.NewService(cfg)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := svc.Shutdown(ctx); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})
	return svc
}

func handle(t *testing.T, svc *core.Service, m core.AlertmanagerMessage) string {
	t.Helper()
	id, err := svc.Handle(context.Background(), m)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	return id
}

func get(t *testing.T, svc *core.Service, id string) core.Incident {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := svc.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	inc, err := svc.Store().Get(ctx, id)
	if err != nil {
		t.Fatalf("Get(%s): %v", id, err)
	}
	return inc
}

func TestLifecycle(t *testing.T) {
	svc := newService(t, core.Config{})

	id := handle(t, svc, msg("g1", core.StatusFiring, "A"))
	inc := get(t, svc, id)
	if inc.Status != core.StatusFiring || inc.EndedAt != nil || !inc.StartedAt.Equal(t0) || len(inc.Alerts) != 1 {
		t.Fatalf("after firing: %+v", inc)
	}

	if again := handle(t, svc, msg("g1", core.StatusFiring, "A", "B")); again != id {
		t.Fatalf("second firing opened %s, want update of %s", again, id)
	}
	if inc = get(t, svc, id); len(inc.Alerts) != 2 || len(inc.Analyses) != 1 {
		t.Fatalf("after update: %d alerts, %d analyses; want 2, 1", len(inc.Alerts), len(inc.Analyses))
	}

	other := handle(t, svc, msg("g2", core.StatusFiring, "C"))
	if other == "" || other == id {
		t.Fatalf("other groupKey got id %q (first %q)", other, id)
	}

	if closed := handle(t, svc, msg("g1", core.StatusResolved, "A", "B")); closed != id {
		t.Fatalf("resolved closed %q, want %q", closed, id)
	}
	inc = get(t, svc, id)
	if inc.Status != core.StatusResolved || inc.EndedAt == nil || !inc.EndedAt.Equal(t1) {
		t.Fatalf("after resolved: status %s endedAt %v", inc.Status, inc.EndedAt)
	}
	if got := get(t, svc, other); got.Status != core.StatusFiring {
		t.Fatalf("other incident status %s, want firing", got.Status)
	}

	if ignored := handle(t, svc, msg("unknown", core.StatusResolved, "X")); ignored != "" {
		t.Fatalf("resolved without open incident returned %q", ignored)
	}
	if reopened := handle(t, svc, msg("g1", core.StatusFiring, "A")); reopened == id {
		t.Fatal("firing after resolved reused the closed incident")
	}

	if _, err := svc.Handle(context.Background(), core.AlertmanagerMessage{Version: "4", Status: core.StatusFiring}); err == nil {
		t.Fatal("Handle accepted an invalid message")
	}
}

func TestPipeline(t *testing.T) {
	ev := core.Evidence{Source: core.SourceKubernetes, Kind: "k8s_event", Title: "pod restarted", Timestamp: t0.Add(-time.Minute), Summary: "BackOff"}
	tests := []struct {
		name       string
		summarizer core.Summarizer
		wantModel  string
		wantErrors map[string]core.Stage // component -> stage
	}{
		{
			name:       "summarizer ok",
			summarizer: fakeSummarizer{},
			wantModel:  "fake-llm",
			wantErrors: map[string]core.Stage{"broken": core.StageCollector, "slow": core.StageCollector, "stuck": core.StageCollector, "failing": core.StageNotifier},
		},
		{
			name:       "summarizer fails, fallback used",
			summarizer: fakeSummarizer{err: errors.New("model timeout")},
			wantModel:  deterministic.Model,
			wantErrors: map[string]core.Stage{"broken": core.StageCollector, "slow": core.StageCollector, "stuck": core.StageCollector, "failing": core.StageNotifier, "summarizer": core.StageSummarizer},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stuck := &fakeCollector{name: "stuck", ignore: true, release: make(chan struct{})}
			defer close(stuck.release)
			ok := &fakeCollector{name: "ok", evidence: []core.Evidence{ev}}
			recorder := &fakeNotifier{name: "recorder"}
			svc := newService(t, core.Config{
				Collectors: []core.Collector{
					ok,
					&fakeCollector{name: "broken", err: errors.New("prometheus unreachable")},
					&fakeCollector{name: "slow", block: true},
					stuck,
				},
				Summarizer:       tt.summarizer,
				Notifiers:        []core.Notifier{&fakeNotifier{name: "failing", err: errors.New("slack 500")}, recorder},
				CollectorTimeout: 50 * time.Millisecond,
			})

			before := time.Now()
			id := handle(t, svc, msg("g", core.StatusFiring, "A"))
			inc := get(t, svc, id)

			if len(inc.Analyses) != 1 || inc.Analyses[0].Mode != core.ModeTriage || inc.Analyses[0].Model != tt.wantModel {
				t.Fatalf("analyses = %+v; want one triage by %s", inc.Analyses, tt.wantModel)
			}
			if len(inc.Evidence) != 1 || inc.Evidence[0].Title != ev.Title {
				t.Errorf("evidence = %+v", inc.Evidence)
			}
			got := map[string]core.Stage{}
			for _, e := range inc.Errors {
				got[e.Component] = e.Stage
			}
			if len(got) != len(tt.wantErrors) || len(inc.Errors) != len(tt.wantErrors) {
				t.Errorf("errors = %+v; want components %v", inc.Errors, tt.wantErrors)
			}
			for c, st := range tt.wantErrors {
				if got[c] != st {
					t.Errorf("error for %s: stage %q, want %q", c, got[c], st)
				}
			}
			for _, e := range inc.Errors {
				if e.Component == "slow" && !strings.Contains(e.Message, "timed out") {
					t.Errorf("slow collector error %q does not say it timed out", e.Message)
				}
			}
			if len(recorder.calls) != 1 || recorder.calls[0].Mode != core.ModeTriage {
				t.Errorf("recorder notifier calls = %+v", recorder.calls)
			}
			ok.mu.Lock()
			if !ok.from.Equal(t0.Add(-core.LookBack)) || ok.to.Before(before) {
				t.Errorf("triage window [%v, %v]; want [%v, now]", ok.from, ok.to, t0.Add(-core.LookBack))
			}
			ok.mu.Unlock()

			handle(t, svc, msg("g", core.StatusResolved, "A"))
			inc = get(t, svc, id)
			if len(inc.Analyses) != 2 || inc.Analyses[1].Mode != core.ModePostmortem {
				t.Fatalf("analyses after resolve = %+v", inc.Analyses)
			}
			ok.mu.Lock()
			if !ok.from.Equal(t0.Add(-core.LookBack)) || !ok.to.Equal(t1) {
				t.Errorf("postmortem window [%v, %v]; want [%v, %v]", ok.from, ok.to, t0.Add(-core.LookBack), t1)
			}
			ok.mu.Unlock()
			if len(recorder.calls) != 2 || recorder.calls[1].Mode != core.ModePostmortem {
				t.Errorf("recorder notifier calls = %+v", recorder.calls)
			}
		})
	}
}
