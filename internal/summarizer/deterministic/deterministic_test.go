package deterministic

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"incidentcopilot/internal/core"
)

func TestSummarize(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	end := t0.Add(20 * time.Minute)
	inc := core.Incident{
		ID: "i1", Status: core.StatusResolved, StartedAt: t0, EndedAt: &end,
		CommonLabels: map[string]string{"alertname": "CheckoutDown"},
		Alerts: []core.Alert{{
			Status: core.StatusResolved, Labels: map[string]string{"alertname": "CheckoutDown"},
			Annotations: map[string]string{"summary": "checkout down", "description": "no ready pods"},
			StartsAt:    t0, EndsAt: end,
		}},
	}
	evidence := []core.Evidence{
		{Source: core.SourceLoki, Kind: "log_lines", Title: "panic in handler", Timestamp: t0.Add(time.Minute)},
		{Source: core.SourceKubernetes, Kind: "k8s_event", Title: "deployment rolled out", Timestamp: t0.Add(-5 * time.Minute)},
	}

	tests := []struct {
		mode         core.Mode
		wantMarkdown bool
	}{
		{core.ModeTriage, false},
		{core.ModePostmortem, true},
	}
	for _, tt := range tests {
		t.Run(string(tt.mode), func(t *testing.T) {
			a, err := Summarizer{}.Summarize(context.Background(), inc, evidence, tt.mode)
			if err != nil {
				t.Fatal(err)
			}
			if a.Mode != tt.mode || a.Model != Model || a.LLM || a.GeneratedAt.IsZero() || a.Summary == "" || a.ProbableCause == "" {
				t.Fatalf("analysis = %+v", a)
			}
			if len(a.Timeline) != 4 {
				t.Fatalf("timeline has %d events, want 4 (start, end, 2 evidence)", len(a.Timeline))
			}
			if !slices.IsSortedFunc(a.Timeline, func(x, y core.TimelineEvent) int { return x.Timestamp.Compare(y.Timestamp) }) {
				t.Errorf("timeline not sorted: %+v", a.Timeline)
			}
			if a.Timeline[0].Description != "deployment rolled out" {
				t.Errorf("first event = %q", a.Timeline[0].Description)
			}
			if got := a.PostmortemMarkdown != ""; got != tt.wantMarkdown {
				t.Fatalf("markdown present = %v, want %v", got, tt.wantMarkdown)
			}
			if tt.wantMarkdown && !strings.Contains(a.PostmortemMarkdown, "# Postmortem: CheckoutDown") {
				t.Errorf("markdown missing title:\n%s", a.PostmortemMarkdown)
			}
		})
	}
}
