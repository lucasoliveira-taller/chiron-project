package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

const (
	// LookBack is how far before the incident start collectors look.
	LookBack = 15 * time.Minute
	// DefaultCollectorTimeout bounds each collector.
	DefaultCollectorTimeout = 10 * time.Second
)

// Config wires a Service. Store, Summarizer and Fallback are required.
type Config struct {
	Store      Store
	Collectors []Collector
	Summarizer Summarizer
	// Fallback runs when Summarizer fails; it should be the deterministic summarizer.
	Fallback  Summarizer
	Notifiers []Notifier
	Logger    *slog.Logger
	// CollectorTimeout defaults to DefaultCollectorTimeout.
	CollectorTimeout time.Duration
}

// Service applies Alertmanager notifications to incidents and runs the
// analysis pipeline asynchronously.
type Service struct {
	cfg Config
	log *slog.Logger

	mu   sync.Mutex        // serialises read-modify-write of incidents
	open map[string]string // groupKey -> id of the open incident

	ctx    context.Context // cancelled by Shutdown; parent of every pipeline run
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewService returns a Service. Call Shutdown to stop running pipelines.
func NewService(cfg Config) *Service {
	if cfg.CollectorTimeout <= 0 {
		cfg.CollectorTimeout = DefaultCollectorTimeout
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Service{cfg: cfg, log: cfg.Logger, open: map[string]string{}, ctx: ctx, cancel: cancel}
}

// Store returns the store the service writes to.
func (s *Service) Store() Store { return s.cfg.Store }

// Handle applies a validated Alertmanager notification and returns the id of
// the affected incident. The pipeline, when triggered, runs in the background.
// A resolved notification for a group without an open incident is ignored
// and returns "".
func (s *Service) Handle(ctx context.Context, msg AlertmanagerMessage) (string, error) {
	if err := msg.Validate(); err != nil {
		return "", fmt.Errorf("invalid alertmanager message: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	id, isOpen := s.open[msg.GroupKey]
	var inc Incident
	if isOpen {
		var err error
		if inc, err = s.cfg.Store.Get(ctx, id); err != nil {
			return "", fmt.Errorf("load incident %s: %w", id, err)
		}
	} else if msg.Status == StatusResolved {
		s.log.Warn("resolved notification without open incident", "groupKey", msg.GroupKey)
		return "", nil
	}

	alerts := msg.alerts()
	opened := !isOpen
	if opened {
		inc = Incident{
			ID: newID(), GroupKey: msg.GroupKey, Status: StatusFiring, StartedAt: earliestStart(alerts),
			Evidence: []Evidence{}, Analyses: []Analysis{}, Errors: []PipelineError{}, // [] rather than null in JSON
		}
	}
	inc.Alerts = alerts
	inc.CommonLabels = msg.CommonLabels
	if msg.Status == StatusResolved {
		end := latestEnd(alerts)
		inc.Status = StatusResolved
		inc.EndedAt = &end
	}
	if err := s.cfg.Store.Save(ctx, inc); err != nil {
		return "", fmt.Errorf("save incident %s: %w", inc.ID, err)
	}

	switch {
	case opened:
		s.open[inc.GroupKey] = inc.ID
		s.log.Info("incident opened", "incident", inc.ID, "groupKey", inc.GroupKey, "alerts", len(alerts))
		s.startPipeline(inc.ID, ModeTriage)
	case inc.Status == StatusResolved:
		delete(s.open, inc.GroupKey)
		s.log.Info("incident resolved", "incident", inc.ID, "groupKey", inc.GroupKey)
		s.startPipeline(inc.ID, ModePostmortem)
	default:
		s.log.Info("incident updated", "incident", inc.ID, "alerts", len(alerts))
	}
	return inc.ID, nil
}

// Shutdown cancels running pipelines and waits for them, or for ctx.
func (s *Service) Shutdown(ctx context.Context) error {
	s.cancel()
	return s.Wait(ctx)
}

// Wait blocks until every started pipeline has finished, or ctx is done.
func (s *Service) Wait(ctx context.Context) error {
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for pipelines: %w", ctx.Err())
	}
}

func (s *Service) startPipeline(id string, mode Mode) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		if err := s.runPipeline(s.ctx, id, mode); err != nil {
			s.log.Error("pipeline failed", "incident", id, "mode", mode, "error", err)
		}
	}()
}

// runPipeline collects evidence, analyses it and notifies. Stage failures are
// recorded on the incident; only store failures abort it.
func (s *Service) runPipeline(ctx context.Context, id string, mode Mode) error {
	inc, err := s.cfg.Store.Get(ctx, id)
	if err != nil {
		return fmt.Errorf("load incident: %w", err)
	}
	from, to := inc.StartedAt.Add(-LookBack), time.Now().UTC()
	if mode == ModePostmortem && inc.EndedAt != nil {
		to = *inc.EndedAt
	}

	evidence, errs := s.collect(ctx, inc, from, to)
	inc.Evidence = evidence

	analysis, err := s.cfg.Summarizer.Summarize(ctx, inc, evidence, mode)
	if err != nil {
		errs = append(errs, s.stageError(inc.ID, StageSummarizer, "summarizer", err))
		if analysis, err = s.cfg.Fallback.Summarize(ctx, inc, evidence, mode); err != nil {
			errs = append(errs, s.stageError(inc.ID, StageSummarizer, "fallback", err))
		}
	}

	analysed := err == nil
	inc, err = s.update(ctx, id, func(cur *Incident) {
		cur.Evidence = evidence
		if analysed {
			cur.Analyses = append(cur.Analyses, analysis)
		}
		cur.Errors = append(cur.Errors, errs...)
	})
	if err != nil {
		return err
	}
	latest, ok := inc.LatestAnalysis()
	if !ok {
		return nil // nothing to announce; errors are already recorded
	}

	errs = nil
	for _, n := range s.cfg.Notifiers {
		if err := n.Notify(ctx, inc, latest); err != nil {
			errs = append(errs, s.stageError(inc.ID, StageNotifier, n.Name(), err))
		}
	}
	if len(errs) > 0 {
		if _, err := s.update(ctx, id, func(cur *Incident) { cur.Errors = append(cur.Errors, errs...) }); err != nil {
			return err
		}
	}
	return nil
}

type collectResult struct {
	evidence []Evidence
	err      error
}

// collect runs every collector in parallel, each bounded by CollectorTimeout.
// A collector that ignores its context is abandoned at the timeout.
func (s *Service) collect(ctx context.Context, inc Incident, from, to time.Time) ([]Evidence, []PipelineError) {
	results := make([]collectResult, len(s.cfg.Collectors))
	var wg sync.WaitGroup
	for i, c := range s.cfg.Collectors {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, s.cfg.CollectorTimeout)
			defer cancel()
			ch := make(chan collectResult, 1) // buffered: an abandoned collector can still send
			go func() {
				ev, err := c.Collect(cctx, inc, from, to)
				ch <- collectResult{ev, err}
			}()
			select {
			case results[i] = <-ch:
			case <-cctx.Done():
				results[i] = collectResult{err: cctx.Err()}
			}
			if errors.Is(results[i].err, context.DeadlineExceeded) {
				results[i].err = fmt.Errorf("timed out after %s: %w", s.cfg.CollectorTimeout, results[i].err)
			}
		}()
	}
	wg.Wait()

	evidence := []Evidence{}
	var errs []PipelineError
	for i, r := range results {
		evidence = append(evidence, r.evidence...)
		if r.err != nil {
			errs = append(errs, s.stageError(inc.ID, StageCollector, s.cfg.Collectors[i].Name(), r.err))
		}
	}
	return evidence, errs
}

func (s *Service) stageError(id string, stage Stage, component string, err error) PipelineError {
	s.log.Warn("pipeline stage failed", "incident", id, "stage", stage, "component", component, "error", err)
	return PipelineError{Time: time.Now().UTC(), Stage: stage, Component: component, Message: err.Error()}
}

// update applies fn to the stored incident and saves it, under the service lock.
func (s *Service) update(ctx context.Context, id string, fn func(*Incident)) (Incident, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inc, err := s.cfg.Store.Get(ctx, id)
	if err != nil {
		return Incident{}, fmt.Errorf("load incident: %w", err)
	}
	fn(&inc)
	if err := s.cfg.Store.Save(ctx, inc); err != nil {
		return Incident{}, fmt.Errorf("save incident: %w", err)
	}
	return inc, nil
}

func earliestStart(alerts []Alert) time.Time {
	var t time.Time
	for _, a := range alerts {
		if !a.StartsAt.IsZero() && (t.IsZero() || a.StartsAt.Before(t)) {
			t = a.StartsAt
		}
	}
	if t.IsZero() {
		return time.Now().UTC()
	}
	return t
}

func latestEnd(alerts []Alert) time.Time {
	var t time.Time
	for _, a := range alerts {
		if a.EndsAt.After(t) {
			t = a.EndsAt
		}
	}
	if t.IsZero() {
		return time.Now().UTC()
	}
	return t
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error
	return hex.EncodeToString(b)
}
