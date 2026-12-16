package memory

import (
	"context"
	"errors"
	"testing"
	"time"

	"incidentcopilot/internal/core"
)

func TestStore(t *testing.T) {
	ctx := context.Background()
	s := New()
	base := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	for id, start := range map[string]time.Time{"old": base, "mid": base.Add(time.Minute), "new": base.Add(2 * time.Minute)} {
		if err := s.Save(ctx, core.Incident{ID: id, StartedAt: start}); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		limit int
		want  []string
	}{
		{0, []string{"new", "mid", "old"}},
		{2, []string{"new", "mid"}},
	}
	for _, tt := range tests {
		got, err := s.List(ctx, tt.limit)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(tt.want) {
			t.Fatalf("List(%d) returned %d incidents", tt.limit, len(got))
		}
		for i := range got {
			if got[i].ID != tt.want[i] {
				t.Errorf("List(%d)[%d] = %s, want %s", tt.limit, i, got[i].ID, tt.want[i])
			}
		}
	}

	if _, err := s.Get(ctx, "missing"); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("Get(missing) error = %v, want ErrNotFound", err)
	}

	inc, _ := s.Get(ctx, "old")
	inc.Errors = append(inc.Errors, core.PipelineError{Message: "x"})
	if again, _ := s.Get(ctx, "old"); len(again.Errors) != 0 {
		t.Error("mutating a returned incident changed the stored one")
	}
}
