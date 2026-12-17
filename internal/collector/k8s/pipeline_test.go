package k8s_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"incidentcopilot/internal/collector/k8s"
	"incidentcopilot/internal/core"
	"incidentcopilot/internal/store/memory"
	"incidentcopilot/internal/summarizer/deterministic"
)

// okCollector stands for another collector that succeeds.
type okCollector struct{}

func (okCollector) Name() string { return "prometheus" }

func (okCollector) Collect(context.Context, core.Incident, time.Time, time.Time) ([]core.Evidence, error) {
	return []core.Evidence{{Source: core.SourcePrometheus, Kind: "metric", Title: "5xx ratio", Timestamp: time.Now().UTC(), Summary: "12% 5xx"}}, nil
}

// TestPipelineIsolatesKubernetesErrors runs the real core pipeline with the
// Kubernetes collector failing on every API call and another collector
// succeeding.
func TestPipelineIsolatesKubernetesErrors(t *testing.T) {
	tests := []struct {
		name    string
		err     error
		wantMsg string
	}{
		{"forbidden", apierrors.NewForbidden(schema.GroupResource{Resource: "events"}, "", errors.New("no RBAC")), "forbidden"},
		{"API unreachable", errors.New("dial tcp 10.96.0.1:443: connect: connection refused"), "connection refused"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := fake.NewClientset()
			client.PrependReactor("*", "*", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, tt.err
			})
			svc := core.NewService(core.Config{
				Store:      memory.New(),
				Collectors: []core.Collector{k8s.Collector{Client: client}, okCollector{}},
				Summarizer: deterministic.Summarizer{},
				Fallback:   deterministic.Summarizer{},
				Logger:     slog.New(slog.NewJSONHandler(io.Discard, nil)),
			})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if err := svc.Shutdown(ctx); err != nil {
					t.Errorf("shutdown: %v", err)
				}
			})

			id, err := svc.Handle(ctx, core.AlertmanagerMessage{
				Version: "4", GroupKey: "g", Status: core.StatusFiring,
				Alerts: []core.AlertmanagerAlert{{
					Status:   core.StatusFiring,
					Labels:   map[string]string{"alertname": "PodRestarting", "namespace": "demo", "pod": "checkout-abc"},
					StartsAt: time.Now().UTC(),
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

			if len(inc.Errors) != 1 {
				t.Fatalf("errors = %+v, want one from the kubernetes collector", inc.Errors)
			}
			e := inc.Errors[0]
			if e.Stage != core.StageCollector || e.Component != "kubernetes" || !strings.Contains(e.Message, tt.wantMsg) || !strings.Contains(e.Message, "namespace demo") {
				t.Errorf("error = %+v", e)
			}
			if len(inc.Evidence) != 1 || inc.Evidence[0].Source != core.SourcePrometheus {
				t.Errorf("evidence = %+v, want the other collector's evidence kept", inc.Evidence)
			}
			if a, ok := inc.LatestAnalysis(); !ok || a.Mode != core.ModeTriage {
				t.Errorf("analysis = %+v, %v; want a triage analysis", a, ok)
			}
		})
	}
}
