package siliconflow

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

// Defaults for the official SiliconFlow endpoint.
const (
	DefaultBaseURL   = "https://api.siliconflow.cn/v1"
	DefaultModel     = "deepseek-ai/DeepSeek-V4-Flash"
	DefaultAPIKeyEnv = "SILICONFLOW_API_KEY"
)

// Config configures a streaming client for SiliconFlow.
type Config struct {
	APIKey       string // Required.
	BaseURL      string // Empty uses DefaultBaseURL.
	DefaultModel string // Empty uses the provider default.
	ExtraHeaders map[string]string

	HTTPClient *http.Client
	MaxRetries *int // nil keeps the SDK default. Zero disables retries.
}

// Client implements providers.Provider for SiliconFlow.
type Client struct {
	apiKey       string
	defaultModel string
	completions  sdk.ChatCompletionService
}

// NewClient constructs a streaming client from explicit connection settings.
func NewClient(config Config) (*Client, error) {
	baseURL := cmp.Or(strings.TrimSpace(config.BaseURL), DefaultBaseURL)
	apiKey := strings.TrimSpace(config.APIKey)
	if apiKey == "" {
		return nil, fmt.Errorf("siliconflow: api key is required")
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
			return nil, fmt.Errorf("siliconflow: max retries must be non-negative")
		}
		options = append(options, option.WithMaxRetries(*config.MaxRetries))
	}
	return &Client{
		completions:  sdk.NewChatCompletionService(options...),
		apiKey:       apiKey,
		defaultModel: cmp.Or(strings.TrimSpace(config.DefaultModel), DefaultModel),
	}, nil
}

// Stream implements providers.Provider using the streaming Chat Completions API.
func (c *Client) Stream(ctx context.Context, request providers.Request, onEvent providers.StreamFunc) (messages.Message, error) {
	params, err := toSiliconFlowRequest(request, c.defaultModel)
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
			return messages.Message{}, fmt.Errorf("siliconflow: failed to accumulate stream chunk")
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
		return messages.Message{}, fmt.Errorf("siliconflow: stream failed: %w", sanitizeError(err, c.apiKey))
	}
	message := fromSiliconFlowResponse(&accumulator, reasoning.String())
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
