package openaicompatible

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	sdk "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/packages/respjson"

	"github.com/TongTong313/merakcode/internal/engine/messages"
	"github.com/TongTong313/merakcode/internal/engine/providers"
)

func buildParams(request providers.Request, defaultModel string, useMaxCompletionTokens bool) (sdk.ChatCompletionNewParams, error) {
	var params sdk.ChatCompletionNewParams
	model := cmp.Or(strings.TrimSpace(request.Model), defaultModel)
	if model == "" {
		return params, fmt.Errorf("openaicompatible: model is required")
	}
	params.Model = model
	if request.SystemPrompt != "" {
		params.Messages = append(params.Messages, sdk.SystemMessage(request.SystemPrompt))
	}
	for _, message := range request.Messages {
		converted, err := messageParams(message)
		if err != nil {
			return params, err
		}
		params.Messages = append(params.Messages, converted...)
	}
	for _, tool := range request.Tools {
		schema, err := toolSchema(tool)
		if err != nil {
			return params, err
		}
		params.Tools = append(params.Tools, sdk.ChatCompletionFunctionTool(sdk.FunctionDefinitionParam{
			Name:        tool.Name,
			Description: sdk.String(tool.Description),
			Parameters:  schema,
		}))
	}
	if request.MaxTokens > 0 {
		if useMaxCompletionTokens {
			params.MaxCompletionTokens = sdk.Int(int64(request.MaxTokens))
		} else {
			params.MaxTokens = sdk.Int(int64(request.MaxTokens))
		}
	}
	if request.Temperature != nil {
		params.Temperature = sdk.Float(*request.Temperature)
	}
	return params, nil
}

func toolSchema(tool providers.ToolSpec) (sdk.FunctionParameters, error) {
	if len(bytes.TrimSpace(tool.Parameters)) == 0 {
		return sdk.FunctionParameters{"type": "object", "properties": map[string]any{}}, nil
	}
	// Keep field values as raw JSON so even large integer constraints survive the round trip.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(tool.Parameters, &fields); err != nil {
		return nil, fmt.Errorf("openaicompatible: invalid parameters for tool %q: %w", tool.Name, err)
	}
	if fields == nil {
		return nil, fmt.Errorf("openaicompatible: parameters for tool %q must be an object", tool.Name)
	}
	schema := make(sdk.FunctionParameters, len(fields))
	for name, value := range fields {
		schema[name] = value
	}
	return schema, nil
}

// A tool-result message can expand into several wire messages, one per call ID.
func messageParams(message messages.Message) ([]sdk.ChatCompletionMessageParamUnion, error) {
	var converted sdk.ChatCompletionMessageParamUnion
	switch message.Role {
	case messages.RoleSystem:
		converted = sdk.SystemMessage(message.TextContent())
	case messages.RoleUser:
		text := message.TextContent()
		for _, part := range message.Parts {
			if part.Type == messages.PartSummary {
				text = "[Conversation Summary]\n" + text
				break
			}
		}
		converted = sdk.UserMessage(text)
	case messages.RoleAssistant:
		var assistant sdk.ChatCompletionAssistantMessageParam
		if text := message.TextContent(); text != "" {
			assistant.Content.OfString = sdk.String(text)
		}
		for _, call := range message.ToolCalls() {
			assistant.ToolCalls = append(assistant.ToolCalls, sdk.ChatCompletionMessageToolCallUnionParam{
				OfFunction: &sdk.ChatCompletionMessageFunctionToolCallParam{
					ID: call.ID,
					Function: sdk.ChatCompletionMessageFunctionToolCallFunctionParam{
						Name:      call.Name,
						Arguments: toolArguments(string(call.Arguments)),
					},
				},
			})
		}
		converted.OfAssistant = &assistant
	case messages.RoleTool:
		var results []sdk.ChatCompletionMessageParamUnion
		for _, part := range message.Parts {
			if part.Type != messages.PartToolResult {
				continue
			}
			result := part.ToolResult
			if result == nil || strings.TrimSpace(result.ToolCallID) == "" {
				return nil, fmt.Errorf("openaicompatible: tool result requires tool_call_id")
			}
			results = append(results, sdk.ToolMessage(result.Content, result.ToolCallID))
		}
		return results, nil
	default:
		return nil, fmt.Errorf("openaicompatible: unknown message role %q", message.Role)
	}
	return []sdk.ChatCompletionMessageParamUnion{converted}, nil
}

func toolArguments(raw string) string {
	if args := strings.TrimSpace(raw); args != "" {
		return args
	}
	return "{}"
}

// Gateways use either extension for reasoning, independently of text content.
func extractReasoningDelta(fields map[string]respjson.Field) string {
	for _, key := range []string{"reasoning_content", "reasoning"} {
		if field, ok := fields[key]; ok {
			var value string
			if err := json.Unmarshal([]byte(field.Raw()), &value); err == nil && value != "" {
				return value
			}
		}
	}
	return ""
}

func buildAssistantMessage(accumulator *sdk.ChatCompletionAccumulator, reasoning string) messages.Message {
	message := messages.Message{ID: messages.NewID("msg"), Role: messages.RoleAssistant, CreatedAt: time.Now().UTC()}
	if reasoning != "" {
		message.Parts = append(message.Parts, messages.Part{Type: messages.PartReasoning, Text: reasoning})
	}
	if len(accumulator.Choices) > 0 {
		reply := accumulator.Choices[0].Message
		if reply.Content != "" {
			message.Parts = append(message.Parts, messages.Part{Type: messages.PartText, Text: reply.Content})
		}
		for _, call := range reply.ToolCalls {
			message.Parts = append(message.Parts, messages.Part{Type: messages.PartToolCall, ToolCall: &messages.ToolCall{
				ID:        call.ID,
				Name:      call.Function.Name,
				Arguments: json.RawMessage(toolArguments(call.Function.Arguments)),
			}})
		}
	}
	usage := accumulator.Usage
	if usage.PromptTokens > 0 || usage.CompletionTokens > 0 || usage.TotalTokens > 0 {
		message.Usage = &messages.Usage{
			InputTokens:  int(usage.PromptTokens),
			OutputTokens: int(usage.CompletionTokens),
			TotalTokens:  int(usage.TotalTokens),
		}
	}
	return message
}

// Keep the original error chain unless it contains the configured key.
func sanitizeError(err error, apiKey string) error {
	if apiKey != "" && strings.Contains(err.Error(), apiKey) {
		return errors.New(strings.ReplaceAll(err.Error(), apiKey, "[REDACTED]"))
	}
	return err
}
