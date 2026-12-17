package app

import (
	"os"
	"strings"
)

// Config is the Copilot configuration, read from environment variables.
// Only ListenAddr has a default; every other value is optional.
type Config struct {
	ListenAddr      string // LISTEN_ADDR, default ":8080"
	PrometheusURL   string // PROMETHEUS_URL
	LokiURL         string // LOKI_URL
	LLMProvider     string // LLM_PROVIDER: "openai", "anthropic" or "" (pick by keys)
	OpenAIAPIKey    string // OPENAI_API_KEY (secret: never log it)
	AnthropicAPIKey string // ANTHROPIC_API_KEY (secret: never log it)
	LLMModel        string // LLM_MODEL
	ReportLanguage  string // REPORT_LANGUAGE
	SlackWebhookURL string // SLACK_WEBHOOK_URL (secret: never log it)
	PublicURL       string // PUBLIC_URL, base URL used in links to the UI
	Kubeconfig      string // KUBECONFIG, used only outside a cluster
}

// ConfigFromEnv reads Config from the environment.
func ConfigFromEnv() Config {
	c := Config{
		ListenAddr:      os.Getenv("LISTEN_ADDR"),
		PrometheusURL:   os.Getenv("PROMETHEUS_URL"),
		LokiURL:         os.Getenv("LOKI_URL"),
		LLMProvider:     strings.ToLower(strings.TrimSpace(os.Getenv("LLM_PROVIDER"))),
		OpenAIAPIKey:    os.Getenv("OPENAI_API_KEY"),
		AnthropicAPIKey: os.Getenv("ANTHROPIC_API_KEY"),
		LLMModel:        os.Getenv("LLM_MODEL"),
		ReportLanguage:  os.Getenv("REPORT_LANGUAGE"),
		SlackWebhookURL: os.Getenv("SLACK_WEBHOOK_URL"),
		PublicURL:       os.Getenv("PUBLIC_URL"),
		Kubeconfig:      os.Getenv("KUBECONFIG"),
	}
	if c.ListenAddr == "" {
		c.ListenAddr = ":8080"
	}
	return c
}

// LogAttrs returns the configuration safe to log: secrets only as "set or not".
func (c Config) LogAttrs() []any {
	return []any{
		"listenAddr", c.ListenAddr,
		"prometheusURL", c.PrometheusURL,
		"lokiURL", c.LokiURL,
		"llmProvider", c.LLMProvider,
		"openaiKeySet", c.OpenAIAPIKey != "",
		"anthropicKeySet", c.AnthropicAPIKey != "",
		"llmModel", c.LLMModel,
		"reportLanguage", c.ReportLanguage,
		"slackWebhookSet", c.SlackWebhookURL != "",
		"publicURL", c.PublicURL,
		"kubeconfig", c.Kubeconfig,
	}
}
