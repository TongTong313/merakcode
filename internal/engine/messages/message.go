package messages

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Role identifies the sender of a message in a conversation.
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// PartType discriminates the payload carried by a Part.
type PartType string

const (
	PartText       PartType = "text"
	PartReasoning  PartType = "reasoning"
	PartToolCall   PartType = "tool_call"
	PartToolResult PartType = "tool_result"
	PartSummary    PartType = "summary"
)

// Part represents one typed content block inside a Message.
type Part struct {
	Type       PartType    `json:"type"`
	Text       string      `json:"text,omitempty"`
	ToolCall   *ToolCall   `json:"tool_call,omitempty"`
	ToolResult *ToolResult `json:"tool_result,omitempty"`
}

// ToolCall represents a model request to invoke a named tool with JSON arguments.
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// ToolResult represents the outcome of executing a ToolCall.
type ToolResult struct {
	ToolCallID string `json:"tool_call_id"`
	Name       string `json:"name"`
	Content    string `json:"content"`
	IsError    bool   `json:"is_error,omitempty"`
}

// Usage tracks token counts reported by a model provider.
type Usage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	TotalTokens  int `json:"total_tokens"`
}

// Message is the vendor-neutral conversation unit used across the entire engine.
type Message struct {
	ID        string    `json:"id"`
	SessionID string    `json:"session_id,omitempty"`
	TaskID    string    `json:"task_id,omitempty"`
	Role      Role      `json:"role"`
	Parts     []Part    `json:"parts"`
	Usage     *Usage    `json:"usage,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// NewID generates a UUIDv7 with an optional prefix such as "msg" or "task".
func NewID(prefix string) string {
	id := uuid.Must(uuid.NewV7()).String()
	if prefix = strings.TrimSpace(prefix); prefix != "" {
		return prefix + "_" + id
	}
	return id
}

func NewUserText(text string) Message {
	return newMessage(RoleUser, []Part{
		{
			Type: PartText,
			Text: text,
		},
	})
}

func NewToolResults(results ...ToolResult) Message {
	parts := make([]Part, len(results))
	for i, result := range results {
		parts[i] = Part{
			Type:       PartToolResult,
			ToolResult: &result,
		}
	}
	return newMessage(RoleTool, parts)
}

// NewSummary records a history summary as user-role content for model providers.
func NewSummary(text string) Message {
	return newMessage(RoleUser, []Part{
		{
			Type: PartSummary,
			Text: text,
		},
	})
}

func newMessage(role Role, parts []Part) Message {
	return Message{
		ID:        NewID("msg"),
		Role:      role,
		Parts:     parts,
		CreatedAt: time.Now().UTC(),
	}
}

// TextContent joins text and summary parts in order, excluding reasoning.
func (m Message) TextContent() string {
	var text strings.Builder
	for _, part := range m.Parts {
		if part.Type == PartText || part.Type == PartSummary {
			text.WriteString(part.Text)
		}
	}
	return text.String()
}

// ToolCalls returns independent copies of the tool requests in message order.
func (m Message) ToolCalls() []ToolCall {
	var calls []ToolCall
	for _, part := range m.Parts {
		if part.Type == PartToolCall && part.ToolCall != nil {
			calls = append(calls, cloneToolCall(*part.ToolCall))
		}
	}
	return calls
}

// Clone copies all mutable fields so callers can safely edit their own message.
func (m Message) Clone() Message {
	if m.Usage != nil {
		usage := *m.Usage
		m.Usage = &usage
	}
	m.Parts = slices.Clone(m.Parts)
	for i := range m.Parts {
		part := &m.Parts[i]
		if part.ToolCall != nil {
			call := cloneToolCall(*part.ToolCall)
			part.ToolCall = &call
		}
		if part.ToolResult != nil {
			result := *part.ToolResult
			part.ToolResult = &result
		}
	}
	return m
}

func cloneToolCall(call ToolCall) ToolCall {
	call.Arguments = slices.Clone(call.Arguments)
	return call
}
