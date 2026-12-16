// Package app is the single assembly point of the Copilot: it chooses the
// collectors, summarizer and notifiers from the configuration and builds the
// HTTP handler. New implementations are registered here, not in core.
package app

import (
	"log/slog"
	"net/http"

	"incidentcopilot/internal/collector/loki"
	"incidentcopilot/internal/core"
	"incidentcopilot/internal/notifier/lognotifier"
	"incidentcopilot/internal/notifier/slack"
	"incidentcopilot/internal/server"
	"incidentcopilot/internal/store/memory"
	"incidentcopilot/internal/summarizer/deterministic"
	"incidentcopilot/internal/ui"
)

// App is an assembled Copilot.
type App struct {
	Service *core.Service
	// Mux serves the core routes. Additional routes (e.g. the UI) are
	// registered on it, here in New or by the caller before serving.
	Mux *http.ServeMux
}

// New assembles the Copilot from cfg.
func New(cfg Config, log *slog.Logger) *App {
	var collectors []core.Collector
	// Collectors (work order 3) are registered here, e.g. when
	// cfg.PrometheusURL / cfg.LokiURL are set and for Kubernetes in-cluster.
	if cfg.LokiURL != "" {
		collectors = append(collectors, loki.Collector{URL: cfg.LokiURL})
	}

	fallback := deterministic.Summarizer{}
	var summarizer core.Summarizer = fallback
	// The LLM summarizer (work order 4) replaces summarizer here when
	// cfg.AnthropicAPIKey is set.

	notifiers := []core.Notifier{lognotifier.Notifier{Logger: log}}
	if cfg.SlackWebhookURL != "" {
		notifiers = append(notifiers, slack.New(cfg.SlackWebhookURL, cfg.PublicURL, log))
	}

	svc := core.NewService(core.Config{
		Store:      memory.New(),
		Collectors: collectors,
		Summarizer: summarizer,
		Fallback:   fallback,
		Notifiers:  notifiers,
		Logger:     log,
	})
	mux := http.NewServeMux()
	server.Register(mux, svc, log)
	ui.Register(mux, svc.Store(), log)
	return &App{Service: svc, Mux: mux}
}
