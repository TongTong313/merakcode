package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/TongTong313/merakcode/internal/engine/tools"
)

// TodoStatus represents the progress of a checklist item.
type TodoStatus string

// TodoPending, TodoInProgress and TodoCompleted are the supported checklist states.
const (
	TodoPending    TodoStatus = "pending"
	TodoInProgress TodoStatus = "in_progress"
	TodoCompleted  TodoStatus = "completed"
)

// Valid reports whether s is a supported status.
func (s TodoStatus) Valid() bool {
	return s == TodoPending || s == TodoInProgress || s == TodoCompleted
}

// TodoItem describes one step in a session's checklist.
type TodoItem struct {
	Content string     `json:"content"`
	Status  TodoStatus `json:"status"`
}

// TodoStore reads or replaces the entire checklist for one session.
type TodoStore interface {
	Get(ctx context.Context) ([]TodoItem, error)
	Set(ctx context.Context, items []TodoItem) error
}

// MemoryTodoStore keeps a session's checklist safe for concurrent use.
type MemoryTodoStore struct {
	mu    sync.RWMutex
	items []TodoItem
}

var _ TodoStore = (*MemoryTodoStore)(nil)

// NewMemoryTodoStore creates an empty checklist.
func NewMemoryTodoStore() *MemoryTodoStore {
	return &MemoryTodoStore{}
}

// Get returns a copy that callers can modify independently.
func (s *MemoryTodoStore) Get(ctx context.Context) ([]TodoItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.items), nil
}

// Set replaces the entire checklist with a private copy.
func (s *MemoryTodoStore) Set(ctx context.Context, items []TodoItem) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Copy before locking so readers only wait for the replacement.
	cloned := slices.Clone(items)
	s.mu.Lock()
	s.items = cloned
	s.mu.Unlock()
	return nil
}

type todoArgs struct {
	Action string     `json:"action"`
	Items  []TodoItem `json:"items"`
}

// TodoTool reads and replaces a session's checklist.
type TodoTool struct {
	store TodoStore
}

var _ tools.Tool = (*TodoTool)(nil)

// NewTodoTool binds the checklist tool to a session store and rejects a nil store.
func NewTodoTool(store TodoStore) (*TodoTool, error) {
	if store == nil {
		return nil, errors.New("builtin: todo store is required")
	}
	return &TodoTool{store: store}, nil
}

// Definition describes the checklist actions and their arguments.
func (td *TodoTool) Definition() tools.Definition {
	return tools.Definition{
		Name: "todo",
		Description: "Read or replace the session task checklist to track multi-step work. " +
			"Use action=\"read\" to inspect items, or action=\"write\" with the full items array to replace the list.",
		Parameters: json.RawMessage(`{
  "type": "object",
  "properties": {
    "action": {
      "type": "string",
      "enum": ["read", "write"],
      "description": "Checklist operation: read returns the current list; write replaces it with items."
    },
    "items": {
      "type": "array",
      "description": "Full replacement checklist required when action is write. Pass [] to clear the list.",
      "items": {
        "type": "object",
        "properties": {
          "content": { "type": "string", "description": "Non-empty description of the step." },
          "status": { "type": "string", "enum": ["pending", "in_progress", "completed"] }
        },
        "required": ["content", "status"],
        "additionalProperties": false
      }
    }
  },
  "required": ["action"],
  "additionalProperties": false
}`),
	}
}

// Execute reads the checklist or replaces it with the supplied items.
func (td *TodoTool) Execute(ctx context.Context, args json.RawMessage) (tools.Result, error) {
	if err := ctx.Err(); err != nil {
		return tools.Result{}, err
	}
	input, err := tools.DecodeArgs[todoArgs](args)
	if err != nil {
		return tools.ErrorResult("%v", err), nil
	}
	switch strings.TrimSpace(input.Action) {
	case "read":
		items, err := td.store.Get(ctx)
		if err != nil {
			return todoStoreError(ctx, "read", err)
		}
		return tools.TextResult(formatTodoList(items)), nil
	case "write":
		// Missing and null items decode to nil. Only an explicit [] clears the list.
		if input.Items == nil {
			return tools.ErrorResult("items is required when action is \"write\""), nil
		}
		// Validate the entire request before replacing the stored checklist.
		if err := normalizeTodoItems(input.Items); err != nil {
			return tools.ErrorResult("%v", err), nil
		}
		if err := td.store.Set(ctx, input.Items); err != nil {
			return todoStoreError(ctx, "save", err)
		}
		return tools.TextResult(formatTodoList(input.Items)), nil
	default:
		return tools.ErrorResult("invalid action %q; must be \"read\" or \"write\"", input.Action), nil
	}
}

// todoStoreError propagates cancellation to stop the loop and reports other failures to the model.
func todoStoreError(ctx context.Context, operation string, err error) (tools.Result, error) {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return tools.Result{}, ctxErr
	}
	return tools.ErrorResult("%s todo list: %v", operation, err), nil
}

// normalizeTodoItems trims and validates the request's own slice in place.
func normalizeTodoItems(items []TodoItem) error {
	for i := range items {
		item := &items[i]
		item.Content = strings.TrimSpace(item.Content)
		item.Status = TodoStatus(strings.TrimSpace(string(item.Status)))

		if item.Content == "" {
			return fmt.Errorf("todo item %d: content must not be empty", i+1)
		}
		if !item.Status.Valid() {
			return fmt.Errorf("todo item %d: invalid status %q; must be \"pending\", \"in_progress\", or \"completed\"", i+1, item.Status)
		}
	}
	return nil
}

// formatTodoList numbers the steps in their original order.
func formatTodoList(items []TodoItem) string {
	if len(items) == 0 {
		return "(todo list is empty)"
	}
	var builder strings.Builder
	for i, item := range items {
		if i > 0 {
			builder.WriteByte('\n')
		}
		fmt.Fprintf(&builder, "%d. [%s] %s", i+1, item.Status, item.Content)
	}
	return builder.String()
}
