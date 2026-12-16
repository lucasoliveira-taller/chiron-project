// Package lognotifier is a core.Notifier that writes the analysis to the log.
package lognotifier

import (
	"context"
	"log/slog"

	"incidentcopilot/internal/core"
)

// Notifier logs every notification at info level.
type Notifier struct {
	Logger *slog.Logger
}

// Name implements core.Notifier.
func (n Notifier) Name() string { return "log" }

// Notify implements core.Notifier.
func (n Notifier) Notify(ctx context.Context, inc core.Incident, a core.Analysis) error {
	n.Logger.InfoContext(ctx, "incident notification",
		"incident", inc.ID,
		"status", inc.Status,
		"alertname", inc.CommonLabels["alertname"],
		"mode", a.Mode,
		"model", a.Model,
		"summary", a.Summary,
		"probableCause", a.ProbableCause,
		"evidence", len(inc.Evidence),
		"errors", len(inc.Errors),
	)
	return nil
}
