// Package deterministic is a core.Summarizer that needs no LLM. It builds the
// timeline from alerts and evidence and renders the postmortem from a
// template. It is the default summarizer and the fallback of the LLM one.
package deterministic

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"incidentcopilot/internal/core"
)

// Model is the Analysis.Model value of this summarizer.
const Model = "deterministic"

// Summarizer implements core.Summarizer.
type Summarizer struct{}

// Summarize implements core.Summarizer. It never fails.
func (Summarizer) Summarize(_ context.Context, inc core.Incident, evidence []core.Evidence, mode core.Mode) (core.Analysis, error) {
	a := core.Analysis{
		Mode:          mode,
		Summary:       summary(inc, evidence),
		ProbableCause: probableCause(inc, evidence),
		Timeline:      timeline(inc, evidence),
		Model:         Model,
		LLM:           false,
		GeneratedAt:   time.Now().UTC(),
	}
	if mode == core.ModePostmortem {
		a.PostmortemMarkdown = postmortem(inc, evidence, a)
	}
	return a, nil
}

func alertName(a core.Alert) string {
	if n := a.Labels["alertname"]; n != "" {
		return n
	}
	return "alert"
}

func title(inc core.Incident) string {
	if n := inc.CommonLabels["alertname"]; n != "" {
		return n
	}
	if len(inc.Alerts) > 0 {
		return alertName(inc.Alerts[0])
	}
	return inc.GroupKey
}

func summary(inc core.Incident, evidence []core.Evidence) string {
	firing := 0
	for _, a := range inc.Alerts {
		if a.Status == core.StatusFiring {
			firing++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %d alert(s), %d firing, status %s since %s.", title(inc), len(inc.Alerts), firing, inc.Status, inc.StartedAt.UTC().Format(time.RFC3339))
	for _, a := range inc.Alerts {
		if s := a.Annotations["summary"]; s != "" {
			fmt.Fprintf(&b, " %s", s)
			break
		}
	}
	fmt.Fprintf(&b, " %d evidence item(s) collected.", len(evidence))
	return b.String()
}

// probableCause states what the alert itself says; without an LLM there is no
// correlation, so it points at the earliest evidence to look at.
func probableCause(inc core.Incident, evidence []core.Evidence) string {
	var b strings.Builder
	b.WriteString("Not determined automatically (no LLM).")
	for _, a := range inc.Alerts {
		if d := a.Annotations["description"]; d != "" {
			fmt.Fprintf(&b, " Alert description: %s", d)
			break
		}
	}
	if len(evidence) > 0 {
		first := slices.MinFunc(evidence, func(x, y core.Evidence) int { return x.Timestamp.Compare(y.Timestamp) })
		fmt.Fprintf(&b, " Earliest evidence: [%s] %s.", first.Source, first.Title)
	}
	return b.String()
}

func timeline(inc core.Incident, evidence []core.Evidence) []core.TimelineEvent {
	events := []core.TimelineEvent{}
	for _, a := range inc.Alerts {
		events = append(events, core.TimelineEvent{Timestamp: a.StartsAt, Source: "alertmanager", Description: alertName(a) + " started firing"})
		if a.Status == core.StatusResolved && !a.EndsAt.IsZero() {
			events = append(events, core.TimelineEvent{Timestamp: a.EndsAt, Source: "alertmanager", Description: alertName(a) + " resolved"})
		}
	}
	for _, e := range evidence {
		events = append(events, core.TimelineEvent{Timestamp: e.Timestamp, Source: string(e.Source), Description: e.Title})
	}
	slices.SortStableFunc(events, func(x, y core.TimelineEvent) int { return x.Timestamp.Compare(y.Timestamp) })
	return events
}

func postmortem(inc core.Incident, evidence []core.Evidence, a core.Analysis) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Postmortem: %s\n\n", title(inc))
	fmt.Fprintf(&b, "- **Incident:** `%s`\n- **Status:** %s\n- **Started:** %s\n", inc.ID, inc.Status, inc.StartedAt.UTC().Format(time.RFC3339))
	if inc.EndedAt != nil {
		fmt.Fprintf(&b, "- **Ended:** %s\n- **Duration:** %s\n", inc.EndedAt.UTC().Format(time.RFC3339), inc.EndedAt.Sub(inc.StartedAt).Round(time.Second))
	}
	fmt.Fprintf(&b, "\n## Summary\n\n%s\n\n## Probable cause\n\n%s\n\n## Timeline\n\n", a.Summary, a.ProbableCause)
	for _, e := range a.Timeline {
		fmt.Fprintf(&b, "- %s · %s · %s\n", e.Timestamp.UTC().Format(time.RFC3339), e.Source, e.Description)
	}
	b.WriteString("\n## Alerts\n\n")
	for _, al := range inc.Alerts {
		fmt.Fprintf(&b, "- **%s** (%s) %s\n", alertName(al), al.Status, al.Annotations["summary"])
	}
	b.WriteString("\n## Evidence\n\n")
	if len(evidence) == 0 {
		b.WriteString("No evidence collected.\n")
	}
	for _, e := range evidence {
		fmt.Fprintf(&b, "- **[%s/%s] %s:** %s\n", e.Source, e.Kind, e.Title, e.Summary)
	}
	if len(inc.Errors) > 0 {
		b.WriteString("\n## Pipeline errors\n\n")
		for _, pe := range inc.Errors {
			fmt.Fprintf(&b, "- %s %s: %s\n", pe.Stage, pe.Component, pe.Message)
		}
	}
	b.WriteString("\n## Action items\n\n- [ ] Confirm the root cause.\n- [ ] Add follow-ups to prevent recurrence.\n")
	return b.String()
}
