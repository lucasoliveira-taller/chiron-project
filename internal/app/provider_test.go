package app

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"incidentcopilot/internal/summarizer/deterministic"
	"incidentcopilot/internal/summarizer/llm"
)

func TestChooseProvider(t *testing.T) {
	const oKey, aKey = "sk-openai-secret", "sk-ant-secret"
	cases := []struct {
		name               string
		provider, oai, ant string
		want               string
		wantWarn           bool
	}{
		{"no key", "", "", "", "", false},
		{"openai key only", "", oKey, "", "openai", false},
		{"anthropic key only", "", "", aKey, "anthropic", false},
		{"both keys prefer openai", "", oKey, aKey, "openai", false},
		{"LLM_PROVIDER wins over key order", "anthropic", oKey, aKey, "anthropic", false},
		{"LLM_PROVIDER=openai", "openai", oKey, aKey, "openai", false},
		{"LLM_PROVIDER without its key", "anthropic", oKey, "", "", true},
		{"LLM_PROVIDER=openai without its key", "openai", "", aKey, "", true},
		{"unknown LLM_PROVIDER", "gemini", oKey, aKey, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			log := slog.New(slog.NewJSONHandler(&logs, nil))
			cfg := Config{LLMProvider: tc.provider, OpenAIAPIKey: tc.oai, AnthropicAPIKey: tc.ant}
			s := newSummarizer(cfg, log)
			got := ""
			if l, ok := s.(*llm.Summarizer); ok {
				got = l.Provider()
			} else if _, ok := s.(deterministic.Summarizer); !ok {
				t.Fatalf("summarizer = %T", s)
			}
			if got != tc.want {
				t.Errorf("provider = %q, want %q", got, tc.want)
			}
			if warned := strings.Contains(logs.String(), `"level":"WARN"`); warned != tc.wantWarn {
				t.Errorf("warning logged = %v, want %v: %s", warned, tc.wantWarn, logs.String())
			}
			if strings.Contains(logs.String(), oKey) || strings.Contains(logs.String(), aKey) {
				t.Errorf("log contains an API key: %s", logs.String())
			}
		})
	}
}
