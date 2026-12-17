// Package app is the single assembly point of the Copilot: it chooses the
// collectors, summarizer and notifiers from the configuration and builds the
// HTTP handler. New implementations are registered here, not in core.
package app

import (
	"log/slog"
	"net/http"

	"incidentcopilot/internal/collector/loki"
	"incidentcopilot/internal/collector/prometheus"
	"incidentcopilot/internal/core"
	"incidentcopilot/internal/notifier/lognotifier"
	"incidentcopilot/internal/server"
	"incidentcopilot/internal/store/memory"
	"incidentcopilot/internal/summarizer/deterministic"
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
	collectors := newCollectors(cfg)

	fallback := deterministic.Summarizer{}
	var summarizer core.Summarizer = fallback
	// The LLM summarizer (work order 4) replaces summarizer here when
	// cfg.AnthropicAPIKey is set.

	notifiers := []core.Notifier{lognotifier.Notifier{Logger: log}}
	// The Slack notifier (work order 5) is appended here when
	// cfg.SlackWebhookURL is set.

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
	return &App{Service: svc, Mux: mux}
}

// newCollectors returns the collectors enabled by cfg, each registered only
// when its configuration is set (the Kubernetes collector goes here too).
func newCollectors(cfg Config) []core.Collector {
	var collectors []core.Collector
	if cfg.LokiURL != "" {
		collectors = append(collectors, loki.Collector{URL: cfg.LokiURL})
	}
	if cfg.PrometheusURL != "" {
		collectors = append(collectors, prometheus.New(cfg.PrometheusURL))
	}
	return collectors
}
