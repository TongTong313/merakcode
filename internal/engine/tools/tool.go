package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
)

// Definition describes a tool and the JSON Schema for its arguments.
type Definition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// Result carries tool output back to the model. IsError marks a recoverable failure.
type Result struct {
	Output  string
	IsError bool
}

// Tool describes and executes an operation the model can request.
type Tool interface {
	Definition() Definition
	// Execute returns a recoverable failure in Result. A non-nil error stops the agent loop.
	Execute(ctx context.Context, args json.RawMessage) (Result, error)
}

// TextResult returns successful tool output.
func TextResult(output string) Result {
	return Result{
		Output: output,
	}
}

// ErrorResult formats a recoverable failure for the model.
func ErrorResult(format string, args ...any) Result {
	return Result{
		Output:  fmt.Sprintf(format, args...),
		IsError: true,
	}
}

// DecodeArgs decodes one JSON object into T. Blank input means {}, and errors return the zero value of T.
func DecodeArgs[T any](raw json.RawMessage) (T, error) {
	var zero, target T
	parameters := bytes.TrimSpace(raw)
	if len(parameters) == 0 {
		parameters = []byte("{}")
	}
	if parameters[0] != '{' {
		return zero, fmt.Errorf("tool arguments must be a JSON object")
	}
	// Unmarshal checks the entire input and rejects trailing values or garbage.
	if err := json.Unmarshal(parameters, &target); err != nil {
		return zero, fmt.Errorf("invalid tool arguments: %w", err)
	}
	return target, nil
}
