package openai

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

// Config configures an OpenAI or OpenAI-compatible streaming client.
type Config struct {
	APIKey                 string
	BaseURL                string // Optional: e.g. Bailian, SiliconFlow, DeepSeek, Ollama, or custom relay
	DefaultModel           string
	ExtraHeaders           map[string]string // Optional: extra HTTP headers for compatible gateways
	AllowEmptyAPIKey       bool              // Optional: true for local endpoints like Ollama/vLLM without auth
	DisableIncludeUsage    bool              // Optional: true for legacy relays that reject stream_options
	UseMaxCompletionTokens bool              // Optional: true sends max_completion_tokens instead of max_tokens
	HTTPClient             *http.Client      // Optional: nil uses SDK default
	MaxRetries             *int              // Optional: nil keeps SDK default; pointer to 0 disables retries
}

// Client implements providers.Provider over the OpenAI Chat Completions protocol.
type Client struct {
	completions            sdk.ChatCompletionService
	apiKey                 string
	defaultModel           string
	disableIncludeUsage    bool
	useMaxCompletionTokens bool
}

// NewClient validates config and returns a configured Client (APIKey is required unless AllowEmptyAPIKey is true).
func NewClient(config Config) (*Client, error) {
	apiKey := strings.TrimSpace(config.APIKey)
	if apiKey == "" && !config.AllowEmptyAPIKey {
		return nil, fmt.Errorf("openai: api key is required")
	}
	// Use explicit gateway settings. The top-level SDK client also imports credentials
	// from OPENAI_CUSTOM_HEADERS, which could belong to a different provider.
	options := []option.RequestOption{option.WithEnvironmentProduction(), option.WithAPIKey(apiKey)}
	if baseURL := strings.TrimSpace(config.BaseURL); baseURL != "" {
		options = append(options, option.WithBaseURL(strings.TrimRight(baseURL, "/")+"/"))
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
		defaultModel:           config.DefaultModel,
		disableIncludeUsage:    config.DisableIncludeUsage,
		useMaxCompletionTokens: config.UseMaxCompletionTokens,
	}, nil
}

// Stream implements providers.Provider over OpenAI Chat Completions SSE streaming.
func (c *Client) Stream(ctx context.Context, request providers.Request, onEvent providers.StreamFunc) (messages.Message, error) {
	params, err := buildParams(request, c.defaultModel, c.useMaxCompletionTokens)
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
			return messages.Message{}, fmt.Errorf("openai: failed to accumulate stream chunk")
		}
		for _, choice := range chunk.Choices {
			if choice.Index != 0 {
				continue
			}
			if delta := extractReasoningDelta(choice.Delta.JSON.ExtraFields); delta != "" {
				reasoning.WriteString(delta)
				if err := emit(providers.StreamEvent{Type: providers.EventReasoningDelta, Text: delta}); err != nil {
					return messages.Message{}, err
				}
			}
			if delta := choice.Delta.Content; delta != "" {
				if err := emit(providers.StreamEvent{Type: providers.EventTextDelta, Text: delta}); err != nil {
					return messages.Message{}, err
				}
			}
		}
	}
	if err := stream.Err(); err != nil {
		return messages.Message{}, fmt.Errorf("openai: stream failed: %w", sanitizeError(err, c.apiKey))
	}
	message := buildAssistantMessage(&accumulator, reasoning.String())
	if message.Usage != nil {
		usageCopy := *message.Usage
		if err := emit(providers.StreamEvent{Type: providers.EventUsage, Usage: &usageCopy}); err != nil {
			return messages.Message{}, err
		}
	}
	var finishReason string
	if len(accumulator.Choices) > 0 {
		finishReason = accumulator.Choices[0].FinishReason
	}
	if err := emit(providers.StreamEvent{Type: providers.EventDone, FinishReason: finishReason}); err != nil {
		return messages.Message{}, err
	}
	return message, nil
}
