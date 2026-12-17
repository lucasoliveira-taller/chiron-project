package llm

import (
	"context"
	"errors"
	"log/slog"

	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/shared"
)

type openAIProvider struct{ client openai.Client }

// NewOpenAI returns a Summarizer calling the OpenAI Chat Completions API with
// a strict JSON schema. An empty model selects DefaultOpenAIModel. SDK retries
// are off: Summarize bounds the attempts.
func NewOpenAI(apiKey, model, language string, log *slog.Logger) *Summarizer {
	return newOpenAI(apiKey, model, language, log)
}

// newOpenAI takes extra options for tests (fake server and its client).
func newOpenAI(apiKey, model, language string, log *slog.Logger, extra ...option.RequestOption) *Summarizer {
	opts := append([]option.RequestOption{option.WithAPIKey(apiKey), option.WithMaxRetries(0)}, extra...)
	if model == "" {
		model = DefaultOpenAIModel
	}
	return newSummarizer(openAIProvider{client: openai.NewClient(opts...)}, model, language, log)
}

func (openAIProvider) name() string { return "openai" }

func (p openAIProvider) complete(ctx context.Context, model, system, user string, schema map[string]any) (string, Usage, error) {
	resp, err := p.client.Chat.Completions.New(ctx, openai.ChatCompletionNewParams{
		Model:               shared.ChatModel(model),
		MaxCompletionTokens: openai.Int(maxTokens),
		Messages:            []openai.ChatCompletionMessageParamUnion{openai.SystemMessage(system), openai.UserMessage(user)},
		ResponseFormat: openai.ChatCompletionNewParamsResponseFormatUnion{
			OfJSONSchema: &shared.ResponseFormatJSONSchemaParam{JSONSchema: shared.ResponseFormatJSONSchemaJSONSchemaParam{
				Name: "incident_analysis", Strict: openai.Bool(true), Schema: schema,
			}},
		},
	})
	if err != nil {
		var apiErr *openai.Error
		if errors.As(err, &apiErr) {
			return "", Usage{}, callError(ctx, "openai chat completion", apiErr.StatusCode, err)
		}
		return "", Usage{}, callError(ctx, "openai chat completion", 0, err)
	}
	usage := Usage{InputTokens: resp.Usage.PromptTokens, OutputTokens: resp.Usage.CompletionTokens}
	if len(resp.Choices) == 0 {
		return "", usage, nil // empty answer: rejected by validation
	}
	return resp.Choices[0].Message.Content, usage, nil
}
