// Package app is the single assembly point of the Copilot: it chooses the
// collectors, summarizer and notifiers from the configuration and builds the
// HTTP handler. New implementations are registered here, not in core.
package app

import (
	"log/slog"
	"net/http"

	"incidentcopilot/internal/collector/k8s"
	"incidentcopilot/internal/collector/loki"
	"incidentcopilot/internal/collector/prometheus"
	"incidentcopilot/internal/core"
	"incidentcopilot/internal/notifier/lognotifier"
	"incidentcopilot/internal/notifier/slack"
	"incidentcopilot/internal/server"
	"incidentcopilot/internal/store/memory"
	"incidentcopilot/internal/summarizer/deterministic"
	"incidentcopilot/internal/summarizer/llm"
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
	collectors := newCollectors(cfg)
	if client, err := k8s.NewClient(cfg.Kubeconfig); err != nil {
		log.Warn("kubernetes collector disabled", "error", err)
	} else {
		collectors = append(collectors, k8s.Collector{Client: client})
	}

	fallback := deterministic.Summarizer{}
	summarizer := newSummarizer(cfg, log)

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

// newSummarizer returns the LLM summarizer of the chosen provider, or the
// deterministic one, which makes no API call.
func newSummarizer(cfg Config, log *slog.Logger) core.Summarizer {
	switch chooseProvider(cfg, log) {
	case "openai":
		return llm.NewOpenAI(cfg.OpenAIAPIKey, cfg.LLMModel, cfg.ReportLanguage, log)
	case "anthropic":
		return llm.NewAnthropic(cfg.AnthropicAPIKey, cfg.LLMModel, cfg.ReportLanguage, log)
	}
	return deterministic.Summarizer{}
}

// chooseProvider returns the LLM provider to use, or "" for the deterministic
// summarizer. LLM_PROVIDER wins; without it OpenAI is preferred to Anthropic,
// by which key is set. A provider named without its key, or an unknown one,
// selects the deterministic summarizer with a warning.
func chooseProvider(cfg Config, log *slog.Logger) string {
	keys := map[string]string{"openai": cfg.OpenAIAPIKey, "anthropic": cfg.AnthropicAPIKey}
	switch {
	case cfg.LLMProvider == "" && cfg.OpenAIAPIKey != "":
		return "openai"
	case cfg.LLMProvider == "" && cfg.AnthropicAPIKey != "":
		return "anthropic"
	case cfg.LLMProvider == "":
		log.Info("no LLM API key set: using the deterministic summarizer")
		return ""
	}
	key, known := keys[cfg.LLMProvider]
	if !known {
		log.Warn("unknown LLM_PROVIDER: using the deterministic summarizer", "llmProvider", cfg.LLMProvider)
		return ""
	}
	if key == "" {
		log.Warn("LLM_PROVIDER is set but its API key is missing: using the deterministic summarizer", "llmProvider", cfg.LLMProvider)
		return ""
	}
	return cfg.LLMProvider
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
