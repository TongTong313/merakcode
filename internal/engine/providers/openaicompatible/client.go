package openaicompatible

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	sdk "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"

	"github.com/TongTong313/merakcode/internal/engine/messages"
	"github.com/TongTong313/merakcode/internal/engine/providers"
)

// Config configures a streaming client for a user-configured OpenAI-compatible endpoint.
type Config struct {
	APIKey                 string // Required unless AllowEmptyAPIKey is true.
	BaseURL                string // Required.
	DefaultModel           string // Optional if each request specifies a model.
	ExtraHeaders           map[string]string
	AllowEmptyAPIKey       bool // Allow local endpoints without credentials.
	DisableIncludeUsage    bool // Omit stream_options for gateways that reject it.
	UseMaxCompletionTokens bool // Send max_completion_tokens in place of max_tokens.
	HTTPClient             *http.Client
	MaxRetries             *int // nil keeps the SDK default. Zero disables retries.
}

// Client implements providers.Provider for a user-configured OpenAI-compatible endpoint.
type Client struct {
	disableIncludeUsage    bool
	useMaxCompletionTokens bool
	apiKey                 string
	defaultModel           string
	completions            sdk.ChatCompletionService
}

// NewClient constructs a streaming client from explicit connection settings.
func NewClient(config Config) (*Client, error) {
	baseURL := strings.TrimSpace(config.BaseURL)
	apiKey := strings.TrimSpace(config.APIKey)
	if baseURL == "" {
		return nil, fmt.Errorf("openaicompatible: base url is required")
	}
	if apiKey == "" && !config.AllowEmptyAPIKey {
		return nil, fmt.Errorf("openaicompatible: api key is required")
	}
	// Use explicit settings so host OpenAI credentials cannot reach another endpoint.
	options := []option.RequestOption{
		option.WithEnvironmentProduction(),
		option.WithAPIKey(apiKey),
		option.WithBaseURL(strings.TrimRight(baseURL, "/") + "/"),
	}
	for name, value := range config.ExtraHeaders {
		if strings.TrimSpace(name) != "" {
			options = append(options, option.WithHeader(name, value))
		}
	}
	if config.HTTPClient != nil {
		options = append(options, option.WithHTTPClient(config.HTTPClient))
	}
	if config.MaxRetries != nil {
		if *config.MaxRetries < 0 {
			return nil, fmt.Errorf("openaicompatible: max retries must be non-negative")
		}
		options = append(options, option.WithMaxRetries(*config.MaxRetries))
	}
	return &Client{
		completions:            sdk.NewChatCompletionService(options...),
		apiKey:                 apiKey,
		defaultModel:           strings.TrimSpace(config.DefaultModel),
		disableIncludeUsage:    config.DisableIncludeUsage,
		useMaxCompletionTokens: config.UseMaxCompletionTokens,
	}, nil
}

// Stream implements providers.Provider using the streaming Chat Completions API.
func (c *Client) Stream(ctx context.Context, request providers.Request, onEvent providers.StreamFunc) (messages.Message, error) {
	params, err := toOpenAICompatibleRequest(request, c.defaultModel, c.useMaxCompletionTokens)
	if err != nil {
		return messages.Message{}, err
	}
	// Request token usage in the final SSE chunk for context budget tracking.
	if !c.disableIncludeUsage {
		params.StreamOptions = sdk.ChatCompletionStreamOptionsParam{
			IncludeUsage: sdk.Bool(true),
		}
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
			return messages.Message{}, fmt.Errorf("openaicompatible: failed to accumulate stream chunk")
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
		return messages.Message{}, fmt.Errorf("openaicompatible: stream failed: %w", sanitizeError(err, c.apiKey))
	}
	message := fromOpenAICompatibleResponse(&accumulator, reasoning.String())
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
