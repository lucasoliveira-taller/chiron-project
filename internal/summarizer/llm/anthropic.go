package llm

import (
	"context"
	"errors"
	"log/slog"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

type anthropicProvider struct{ client anthropic.Client }

// NewAnthropic returns a Summarizer calling the Claude Messages API with a
// JSON schema output format. An empty model selects DefaultAnthropicModel.
// SDK retries are off: Summarize bounds the attempts.
func NewAnthropic(apiKey, model, language string, log *slog.Logger) *Summarizer {
	return newAnthropic(apiKey, model, language, log)
}

// newAnthropic takes extra options for tests (fake server and its client).
func newAnthropic(apiKey, model, language string, log *slog.Logger, extra ...option.RequestOption) *Summarizer {
	opts := append([]option.RequestOption{option.WithAPIKey(apiKey), option.WithMaxRetries(0)}, extra...)
	if model == "" {
		model = DefaultAnthropicModel
	}
	return newSummarizer(anthropicProvider{client: anthropic.NewClient(opts...)}, model, language, log)
}

func (anthropicProvider) name() string { return "anthropic" }

func (p anthropicProvider) complete(ctx context.Context, model, system, user string, schema map[string]any) (string, Usage, error) {
	resp, err := p.client.Messages.New(ctx, anthropic.MessageNewParams{
		Model:        anthropic.Model(model),
		MaxTokens:    maxTokens,
		System:       []anthropic.TextBlockParam{{Text: system}},
		Messages:     []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(user))},
		OutputConfig: anthropic.OutputConfigParam{Format: anthropic.JSONOutputFormatParam{Schema: schema}},
	})
	if err != nil {
		var apiErr *anthropic.Error
		if errors.As(err, &apiErr) {
			return "", Usage{}, callError(ctx, "anthropic messages", apiErr.StatusCode, err)
		}
		return "", Usage{}, callError(ctx, "anthropic messages", 0, err)
	}
	var b strings.Builder
	for _, block := range resp.Content {
		if block.Type == "text" {
			b.WriteString(block.Text)
		}
	}
	return b.String(), Usage{InputTokens: resp.Usage.InputTokens, OutputTokens: resp.Usage.OutputTokens}, nil
}
