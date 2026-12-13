package openai

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"

	sdk "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"

	"github.com/TongTong313/merakcode/internal/engine/messages"
	"github.com/TongTong313/merakcode/internal/engine/providers"
)

// Defaults for the official OpenAI endpoint.
const (
	DefaultBaseURL   = "https://api.openai.com/v1"
	DefaultModel     = "gpt-6.2-sol"
	DefaultAPIKeyEnv = "OPENAI_API_KEY"
)

// Config configures a streaming client for the official OpenAI API.
type Config struct {
	APIKey                 string // Required.
	BaseURL                string // Empty uses DefaultBaseURL.
	DefaultModel           string // Empty uses DefaultModel.
	ExtraHeaders           map[string]string
	UseMaxCompletionTokens bool // Selects max_completion_tokens instead of max_tokens.
	HTTPClient             *http.Client
	MaxRetries             *int // Nil keeps the SDK default. Zero disables retries.
}

// Client implements providers.Provider over the OpenAI Chat Completions protocol.
type Client struct {
	completions            sdk.ChatCompletionService
	apiKey                 string
	defaultModel           string
	useMaxCompletionTokens bool
}

// NewClient constructs a streaming client from explicit connection settings.
func NewClient(config Config) (*Client, error) {
	apiKey := strings.TrimSpace(config.APIKey)
	if apiKey == "" {
		return nil, fmt.Errorf("openai: api key is required")
	}
	// Configure the service directly to avoid inheriting the host's OpenAI credentials.
	baseURL := cmp.Or(strings.TrimSpace(config.BaseURL), DefaultBaseURL)
	options := []option.RequestOption{
		option.WithEnvironmentProduction(),
		option.WithAPIKey(apiKey),
		option.WithBaseURL(strings.TrimRight(baseURL, "/") + "/"),
	}
	for headerKey, headerValue := range config.ExtraHeaders {
		if strings.TrimSpace(headerKey) != "" {
			options = append(options, option.WithHeader(headerKey, headerValue))
		}
	}
	if config.HTTPClient != nil {
		options = append(options, option.WithHTTPClient(config.HTTPClient))
	}
	if config.MaxRetries != nil {
		if *config.MaxRetries < 0 {
			return nil, fmt.Errorf("openai: max retries must be non-negative")
		}
		options = append(options, option.WithMaxRetries(*config.MaxRetries))
	}
	return &Client{
		completions:            sdk.NewChatCompletionService(options...),
		apiKey:                 apiKey,
		defaultModel:           cmp.Or(strings.TrimSpace(config.DefaultModel), DefaultModel),
		useMaxCompletionTokens: config.UseMaxCompletionTokens,
	}, nil
}

// Stream implements providers.Provider over OpenAI Chat Completions SSE streaming.
func (c *Client) Stream(ctx context.Context, request providers.Request, onEvent providers.StreamFunc) (messages.Message, error) {
	params, err := toOpenAIRequest(request, c.defaultModel, c.useMaxCompletionTokens)
	if err != nil {
		return messages.Message{}, err
	}
	// Request token usage in the final SSE chunk for context budget tracking.
	params.StreamOptions = sdk.ChatCompletionStreamOptionsParam{
		IncludeUsage: sdk.Bool(true),
	}

	stream := c.completions.NewStreaming(ctx, params)
	defer stream.Close()

	var accumulator sdk.ChatCompletionAccumulator
	var reasoning strings.Builder
	emit := func(event providers.StreamEvent) error {
		// A single buffered chunk can contain several events after the caller cancels.
		if err := ctx.Err(); err != nil {
			return err
		}
		if onEvent == nil {
			return nil
		}
		return onEvent(event)
	}
	for stream.Next() {
		chunk := stream.Current()
		if !accumulator.AddChunk(chunk) {
			return messages.Message{}, fmt.Errorf("openai: failed to accumulate stream chunk")
		}
		// Only choice zero contributes deltas to the returned reply.
		for _, choice := range chunk.Choices {
			if choice.Index != 0 {
				continue
			}
			if delta := extractReasoningDelta(choice.Delta.JSON.ExtraFields); delta != "" {
				reasoning.WriteString(delta)
				if err := emit(providers.StreamEvent{
					Type: providers.EventReasoningDelta,
					Text: delta,
				}); err != nil {
					return messages.Message{}, err
				}
			}
			if delta := choice.Delta.Content; delta != "" {
				if err := emit(providers.StreamEvent{
					Type: providers.EventTextDelta,
					Text: delta,
				}); err != nil {
					return messages.Message{}, err
				}
			}
		}
	}
	if err := stream.Err(); err != nil {
		return messages.Message{}, fmt.Errorf("openai: stream failed: %w", sanitizeError(err, c.apiKey))
	}
	message := fromOpenAIResponse(&accumulator, reasoning.String())
	// Emit a separate usage copy before the final done event.
	if message.Usage != nil {
		usageCopy := *message.Usage
		if err := emit(providers.StreamEvent{
			Type:  providers.EventUsage,
			Usage: &usageCopy,
		}); err != nil {
			return messages.Message{}, err
		}
	}
	var finishReason string
	if len(accumulator.Choices) > 0 {
		finishReason = accumulator.Choices[0].FinishReason
	}
	if err := emit(providers.StreamEvent{
		Type:         providers.EventDone,
		FinishReason: finishReason,
	}); err != nil {
		return messages.Message{}, err
	}
	return message, nil
}
