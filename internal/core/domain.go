// Package core holds the Incident Copilot domain model and the contracts that
// collectors, summarizers, notifiers and stores implement, plus the Service
// that drives the incident lifecycle and the analysis pipeline.
//
// The contracts in this file are shared by several work orders built in
// parallel (collectors, LLM summarizer, UI/Slack). Do not change their
// signatures, fields or semantics without agreement: add a new implementation
// and register it at the assembly point (internal/app) instead.
package core

import (
	"context"
	"errors"
	"time"
)

// Status is the state of an incident or of an alert.
type Status string

const (
	StatusFiring   Status = "firing"
	StatusResolved Status = "resolved"
)

// Alert is one Alertmanager alert as it was last seen in the incident's group.
type Alert struct {
	Status       Status            `json:"status"`
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	StartsAt     time.Time         `json:"startsAt"`
	EndsAt       time.Time         `json:"endsAt"` // zero while firing
	GeneratorURL string            `json:"generatorURL"`
	Fingerprint  string            `json:"fingerprint"`
}

// Incident is one Alertmanager group (groupKey) from its first firing
// notification until it is resolved. A firing notification for a groupKey
// whose previous incident is already resolved opens a new incident.
type Incident struct {
	ID           string            `json:"id"`
	GroupKey     string            `json:"groupKey"`
	Status       Status            `json:"status"`
	Alerts       []Alert           `json:"alerts"`       // replaced by every notification for the group
	CommonLabels map[string]string `json:"commonLabels"` // labels shared by all alerts of the group
	StartedAt    time.Time         `json:"startedAt"`    // earliest alert startsAt
	EndedAt      *time.Time        `json:"endedAt,omitempty"`
	// Evidence is the result of the latest collection: the postmortem
	// collection replaces the triage one.
	Evidence []Evidence `json:"evidence"`
	// Analyses in the order they were produced; the last one is the most recent.
	Analyses []Analysis `json:"analyses"`
	// Errors are failures of pipeline stages. They never stop the pipeline.
	Errors []PipelineError `json:"errors"`
}

// LatestAnalysis returns the most recent analysis, if any.
func (i Incident) LatestAnalysis() (Analysis, bool) {
	if len(i.Analyses) == 0 {
		return Analysis{}, false
	}
	return i.Analyses[len(i.Analyses)-1], true
}

// Stage names the pipeline step a PipelineError comes from.
type Stage string

const (
	StageCollector  Stage = "collector"
	StageSummarizer Stage = "summarizer"
	StageNotifier   Stage = "notifier"
)

// PipelineError records the failure of one collector, summarizer or notifier.
type PipelineError struct {
	Time      time.Time `json:"time"`
	Stage     Stage     `json:"stage"`
	Component string    `json:"component"` // Name() of the collector/notifier, or the summarizer
	Message   string    `json:"message"`
}

// EvidenceSource is the system a piece of evidence was gathered from.
type EvidenceSource string

const (
	SourcePrometheus EvidenceSource = "prometheus"
	SourceLoki       EvidenceSource = "loki"
	SourceKubernetes EvidenceSource = "kubernetes"
)

// Evidence is one fact gathered about an incident.
type Evidence struct {
	Source EvidenceSource `json:"source"`
	// Kind is a short machine-friendly type within the source, e.g.
	// "metric", "log_lines", "k8s_event", "pod_status", "rollout".
	Kind      string    `json:"kind"`
	Title     string    `json:"title"`
	Timestamp time.Time `json:"timestamp"` // when the observed fact happened
	// Summary is plain text readable by a human and fed to the LLM. Keep it
	// short: it is the part of the evidence the summarizer relies on.
	Summary string `json:"summary"`
	// Data is optional raw data (query result, log lines...). It must
	// marshal to JSON and is not sent to the LLM as is.
	Data any `json:"data,omitempty"`
}

// Collector gathers evidence about an incident in a time window.
//
// Collectors run in parallel, each with its own timeout (10 s); they must
// honour ctx. A returned error is recorded on the incident and the pipeline
// goes on; evidence returned together with an error is kept.
type Collector interface {
	Name() string
	Collect(ctx context.Context, inc Incident, from, to time.Time) ([]Evidence, error)
}

// Mode selects which analysis a Summarizer produces.
type Mode string

const (
	// ModeTriage runs when an incident opens: what is happening and why.
	ModeTriage Mode = "triage"
	// ModePostmortem runs when an incident resolves; PostmortemMarkdown is required.
	ModePostmortem Mode = "postmortem"
)

// TimelineEvent is one entry of an analysis timeline.
type TimelineEvent struct {
	Timestamp   time.Time `json:"timestamp"`
	Source      string    `json:"source"` // "alertmanager" or an EvidenceSource
	Description string    `json:"description"`
}

// Analysis is the output of a Summarizer.
type Analysis struct {
	Mode          Mode            `json:"mode"`
	Summary       string          `json:"summary"`
	ProbableCause string          `json:"probableCause"`
	Timeline      []TimelineEvent `json:"timeline"` // sorted by Timestamp
	// PostmortemMarkdown is filled in postmortem mode; may be empty in triage.
	PostmortemMarkdown string    `json:"postmortemMarkdown,omitempty"`
	Model              string    `json:"model"` // model id, or "deterministic"
	LLM                bool      `json:"llm"`   // false for the deterministic summarizer
	GeneratedAt        time.Time `json:"generatedAt"`
}

// Summarizer analyses an incident and its evidence.
//
// On error the pipeline records it and falls back to the deterministic
// summarizer, so an LLM summarizer may simply return its error.
type Summarizer interface {
	Summarize(ctx context.Context, inc Incident, evidence []Evidence, mode Mode) (Analysis, error)
}

// Notifier announces an incident. inc already contains analysis as its last
// element of Analyses; analysis is passed separately for convenience.
// A returned error is recorded on the incident and other notifiers still run.
type Notifier interface {
	Name() string
	Notify(ctx context.Context, inc Incident, analysis Analysis) error
}

// ErrNotFound is returned by Store.Get when no incident has the given id.
var ErrNotFound = errors.New("incident not found")

// Store persists incidents. Implementations must be safe for concurrent use
// and must not share mutable state with callers (copy on Save and on reads).
type Store interface {
	// Save creates or replaces the incident with inc.ID.
	Save(ctx context.Context, inc Incident) error
	// Get returns the incident with id, or an error wrapping ErrNotFound.
	Get(ctx context.Context, id string) (Incident, error)
	// List returns up to limit incidents, most recently started first.
	// limit <= 0 means no limit.
	List(ctx context.Context, limit int) ([]Incident, error)
}
