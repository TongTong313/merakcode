package providers

import (
	"context"
	"encoding/json"

	"github.com/TongTong313/merakcode/internal/engine/messages"
)

// ToolSpec describes a tool schema passed to an LLM without coupling providers to the tools package.
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"` // JSON Schema object; empty defaults to {"type":"object","properties":{}}
}

// Request carries a vendor-neutral model invocation payload.
type Request struct {
	Model        string // Empty falls back to the Provider's DefaultModel
	SystemPrompt string
	Messages     []messages.Message
	Tools        []ToolSpec
	MaxTokens    int      // <= 0 leaves output limit unset
	Temperature  *float64 // nil uses provider default
}

// EventType identifies the kind of incremental update emitted during streaming.
type EventType string

const (
	EventTextDelta      EventType = "text_delta"
	EventReasoningDelta EventType = "reasoning_delta"
	EventUsage          EventType = "usage"
	EventDone           EventType = "done"
)

// StreamEvent represents one incremental update emitted during streaming.
type StreamEvent struct {
	Type         EventType
	Text         string          // Set for EventTextDelta and EventReasoningDelta
	Usage        *messages.Usage // Set for EventUsage (cloned copy)
	FinishReason string          // Set for EventDone
}

// StreamFunc receives streaming events synchronously. Returning a non-nil error aborts the stream.
type StreamFunc func(event StreamEvent) error

// Provider streams a model response and returns the fully assembled assistant Message.
type Provider interface {
	// Stream sends request under ctx and calls onEvent (if non-nil) for each delta.
	// Returns the assembled assistant Message, or an error on failure, cancellation, or callback abort.
	Stream(ctx context.Context, request Request, onEvent StreamFunc) (messages.Message, error)
}
