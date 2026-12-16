// Package memory is an in-memory core.Store. Incidents are lost on restart.
package memory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"incidentcopilot/internal/core"
)

// Store keeps incidents in a map. The zero value is not usable; use New.
type Store struct {
	mu        sync.RWMutex
	incidents map[string]core.Incident
}

// New returns an empty Store.
func New() *Store {
	return &Store{incidents: map[string]core.Incident{}}
}

// Save implements core.Store.
func (s *Store) Save(_ context.Context, inc core.Incident) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.incidents[inc.ID] = clone(inc)
	return nil
}

// Get implements core.Store.
func (s *Store) Get(_ context.Context, id string) (core.Incident, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	inc, ok := s.incidents[id]
	if !ok {
		return core.Incident{}, fmt.Errorf("get %q: %w", id, core.ErrNotFound)
	}
	return clone(inc), nil
}

// List implements core.Store: most recently started first.
func (s *Store) List(_ context.Context, limit int) ([]core.Incident, error) {
	s.mu.RLock()
	out := make([]core.Incident, 0, len(s.incidents))
	for _, inc := range s.incidents {
		out = append(out, clone(inc))
	}
	s.mu.RUnlock()
	slices.SortFunc(out, func(a, b core.Incident) int {
		if c := b.StartedAt.Compare(a.StartedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// clone copies the slices a caller could append to. Maps and the elements
// themselves are never mutated in place by the service.
func clone(inc core.Incident) core.Incident {
	inc.Alerts = slices.Clone(inc.Alerts)
	inc.Evidence = slices.Clone(inc.Evidence)
	inc.Analyses = slices.Clone(inc.Analyses)
	inc.Errors = slices.Clone(inc.Errors)
	return inc
}
