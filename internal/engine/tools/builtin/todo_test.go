package builtin_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/TongTong313/merakcode/internal/engine/tools"
	"github.com/TongTong313/merakcode/internal/engine/tools/builtin"
)

const readTodo = `{"action":"read"}`

func newTodo(t *testing.T, store builtin.TodoStore) *builtin.TodoTool {
	t.Helper()
	tool, err := builtin.NewTodoTool(store)
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

func requireTodoOutput(t *testing.T, tool *builtin.TodoTool, args, want string) {
	t.Helper()
	result, err := tool.Execute(t.Context(), json.RawMessage(args))
	if err != nil || result.IsError || result.Output != want {
		t.Fatalf("%s: got %+v, %v, want %q", args, result, err, want)
	}
}

func requireTodoUnchangedOnError(t *testing.T, args string, terms ...string) {
	t.Helper()
	tool := newTodo(t, builtin.NewMemoryTodoStore())
	const seed = `{"action":"write","items":[{"content":"keep","status":"pending"}]}`
	const want = "1. [pending] keep"
	requireTodoOutput(t, tool, seed, want)

	result, err := tool.Execute(t.Context(), json.RawMessage(args))
	if err != nil || !result.IsError || result.Output == "" {
		t.Fatalf("%s: expected a recoverable error, got %+v, %v", args, result, err)
	}
	for _, term := range terms {
		if !strings.Contains(result.Output, term) {
			t.Errorf("%s: missing %q in %q", args, term, result.Output)
		}
	}
	requireTodoOutput(t, tool, readTodo, want)
}

func TestTodoWriteThenRead(t *testing.T) {
	tool := newTodo(t, builtin.NewMemoryTodoStore())
	const args = `{"action":"write","items":[{"content":"write tests","status":"pending"}]}`
	const want = "1. [pending] write tests"
	requireTodoOutput(t, tool, args, want)
	requireTodoOutput(t, tool, readTodo, want)
}

func TestTodoWriteReplacesWholeList(t *testing.T) {
	tool := newTodo(t, builtin.NewMemoryTodoStore())
	const first = `{"action":"write","items":[
		{"content":"A","status":"pending"},
		{"content":"B","status":"in_progress"}
	]}`
	const second = `{"action":"write","items":[
		{"content":"B","status":"in_progress"},
		{"content":"C","status":"completed"}
	]}`
	const want = "1. [in_progress] B\n2. [completed] C"
	requireTodoOutput(t, tool, first, "1. [pending] A\n2. [in_progress] B")
	requireTodoOutput(t, tool, second, want)
	requireTodoOutput(t, tool, readTodo, want)
}

func TestTodoReadEmptyList(t *testing.T) {
	tool := newTodo(t, builtin.NewMemoryTodoStore())
	requireTodoOutput(t, tool, readTodo, "(todo list is empty)")
}

func TestTodoWriteRequiresItems(t *testing.T) {
	requireTodoUnchangedOnError(t, `{"action":"write"}`)
	requireTodoUnchangedOnError(t, `{"action":"write","items":null}`)
}

func TestTodoWriteEmptyArrayClearsList(t *testing.T) {
	tool := newTodo(t, builtin.NewMemoryTodoStore())
	const seed = `{"action":"write","items":[{"content":"keep","status":"pending"}]}`
	requireTodoOutput(t, tool, seed, "1. [pending] keep")
	requireTodoOutput(t, tool, `{"action":"write","items":[]}`, "(todo list is empty)")
	requireTodoOutput(t, tool, readTodo, "(todo list is empty)")
}

func TestTodoRejectsInvalidAction(t *testing.T) {
	requireTodoUnchangedOnError(t, `{"action":"delete"}`)
	requireTodoUnchangedOnError(t, `{"action":"  "}`)
	requireTodoUnchangedOnError(t, `{}`)
}

func TestTodoTrimsWhitespace(t *testing.T) {
	tool := newTodo(t, builtin.NewMemoryTodoStore())
	const args = `{"action":" write ","items":[{"content":"  write tests\t","status":" pending "}]}`
	const want = "1. [pending] write tests"
	requireTodoOutput(t, tool, args, want)
	requireTodoOutput(t, tool, `{"action":" read "}`, want)
}

func TestTodoRejectsEmptyContent(t *testing.T) {
	for _, args := range []string{
		`{"action":"write","items":[{"content":"new","status":"pending"},{"content":"","status":"completed"}]}`,
		`{"action":"write","items":[{"content":"new","status":"pending"},{"content":"   ","status":"pending"}]}`,
	} {
		requireTodoUnchangedOnError(t, args, "item 2", "content")
	}
}

func TestTodoStatusValidation(t *testing.T) {
	for _, status := range []builtin.TodoStatus{"pending", "in_progress", "completed"} {
		if !status.Valid() {
			t.Errorf("rejected valid status %q", status)
		}
	}
	for _, status := range []builtin.TodoStatus{"done", "", "PENDING"} {
		if status.Valid() {
			t.Errorf("accepted invalid status %q", status)
		}
	}

	const args = `{"action":"write","items":[
		{"content":"new","status":"in_progress"},
		{"content":"finish","status":"done"}
	]}`
	requireTodoUnchangedOnError(t, args, "item 2", "done", "pending", "in_progress", "completed")
}

func TestMemoryTodoStoreIsolatesCopies(t *testing.T) {
	store := builtin.NewMemoryTodoStore()
	ctx := t.Context()
	want := builtin.TodoItem{
		Content: "keep",
		Status:  builtin.TodoPending,
	}
	items := []builtin.TodoItem{want}
	if err := store.Set(ctx, items); err != nil {
		t.Fatal(err)
	}
	items[0].Content = "changed after Set"
	got, err := store.Get(ctx)
	if err != nil || len(got) != 1 || got[0] != want {
		t.Fatalf("after changing Set input: %v, %v", got, err)
	}
	got[0].Status = builtin.TodoCompleted
	got, err = store.Get(ctx)
	if err != nil || len(got) != 1 || got[0] != want {
		t.Fatalf("after changing Get output: %v, %v", got, err)
	}
}

func TestMemoryTodoStoreConcurrentSnapshots(t *testing.T) {
	store := builtin.NewMemoryTodoStore()
	ctx := t.Context()
	first := []builtin.TodoItem{
		{Content: "A", Status: builtin.TodoPending},
		{Content: "B", Status: builtin.TodoInProgress},
	}
	second := []builtin.TodoItem{
		{Content: "C", Status: builtin.TodoCompleted},
	}
	if err := store.Set(ctx, first); err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	var workers sync.WaitGroup
	for _, items := range [][]builtin.TodoItem{first, second} {
		workers.Go(func() {
			<-start
			for range 1000 {
				if err := store.Set(ctx, items); err != nil {
					t.Errorf("Set: %v", err)
					return
				}
			}
		})
	}
	for range 2 {
		workers.Go(func() {
			<-start
			for range 1000 {
				got, err := store.Get(ctx)
				if err != nil || (!slices.Equal(got, first) && !slices.Equal(got, second)) {
					t.Errorf("incomplete snapshot (%d items), error: %v", len(got), err)
					return
				}
			}
		})
	}
	close(start)
	workers.Wait()
}

type customTodoStore struct {
	items []builtin.TodoItem
}

func (s *customTodoStore) Get(context.Context) ([]builtin.TodoItem, error) {
	return s.items, nil
}

func (s *customTodoStore) Set(_ context.Context, items []builtin.TodoItem) error {
	s.items = items
	return nil
}

func TestTodoUsesInjectedStore(t *testing.T) {
	store := &customTodoStore{}
	tool := newTodo(t, store)

	ctx := t.Context()
	const args = `{"action":"write","items":[{"content":" A ","status":" pending "}]}`
	requireTodoOutput(t, tool, args, "1. [pending] A")
	want := []builtin.TodoItem{{Content: "A", Status: builtin.TodoPending}}
	if got, err := store.Get(ctx); err != nil || !slices.Equal(got, want) {
		t.Fatalf("store received %v, %v, want %v", got, err, want)
	}

	// Change the store directly to verify that read fetches the latest list.
	if err := store.Set(ctx, []builtin.TodoItem{{Content: "B", Status: builtin.TodoCompleted}}); err != nil {
		t.Fatal(err)
	}
	requireTodoOutput(t, tool, readTodo, "1. [completed] B")
}

type failingTodoStore func(context.Context) error

func (fail failingTodoStore) Get(ctx context.Context) ([]builtin.TodoItem, error) {
	return nil, fail(ctx)
}

func (fail failingTodoStore) Set(ctx context.Context, _ []builtin.TodoItem) error {
	return fail(ctx)
}

func TestTodoStoreErrorsAreRecoverable(t *testing.T) {
	store := failingTodoStore(func(context.Context) error {
		return errors.New("store unavailable")
	})
	tool := newTodo(t, store)

	for _, args := range []string{readTodo, `{"action":"write","items":[]}`} {
		result, err := tool.Execute(t.Context(), json.RawMessage(args))
		if err != nil || !result.IsError || !strings.Contains(result.Output, "store unavailable") {
			t.Errorf("%s: got %+v, %v", args, result, err)
		}
	}
}

func TestTodoCancellation(t *testing.T) {
	t.Run("before execution", func(t *testing.T) {
		tool := newTodo(t, builtin.NewMemoryTodoStore())
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		// Cancellation takes precedence even over an invalid action.
		result, err := tool.Execute(ctx, json.RawMessage(`{"action":"invalid"}`))
		if !errors.Is(err, context.Canceled) || result != (tools.Result{}) {
			t.Fatalf("canceled Execute: %+v, %v", result, err)
		}
	})

	t.Run("before memory access", func(t *testing.T) {
		store := builtin.NewMemoryTodoStore()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if items, err := store.Get(ctx); !errors.Is(err, context.Canceled) || items != nil {
			t.Errorf("canceled Get: %v, %v", items, err)
		}
		input := []builtin.TodoItem{{Content: "skip", Status: builtin.TodoPending}}
		if err := store.Set(ctx, input); !errors.Is(err, context.Canceled) {
			t.Errorf("canceled Set: %v", err)
		}
		if items, err := store.Get(t.Context()); err != nil || len(items) != 0 {
			t.Errorf("after canceled Set: %v, %v", items, err)
		}
	})

	for _, args := range []string{readTodo, `{"action":"write","items":[]}`} {
		t.Run("during "+args, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			store := failingTodoStore(func(callCtx context.Context) error {
				if callCtx.Err() != nil {
					t.Fatal("already canceled before store access")
				}
				cancel()
				if !errors.Is(callCtx.Err(), context.Canceled) {
					t.Fatal("store did not receive cancellation")
				}
				return errors.New("interrupted I/O")
			})
			tool := newTodo(t, store)
			result, err := tool.Execute(ctx, json.RawMessage(args))
			if !errors.Is(err, context.Canceled) || result != (tools.Result{}) {
				t.Fatalf("interrupted Execute: %+v, %v", result, err)
			}
		})
	}
}

func TestNewTodoToolRequiresStore(t *testing.T) {
	if tool, err := builtin.NewTodoTool(nil); err == nil || tool != nil {
		t.Fatalf("nil store: %v, %v", tool, err)
	}
}

func TestTodoRejectsInvalidJSONArguments(t *testing.T) {
	requireTodoUnchangedOnError(t, `{"action":`)
	requireTodoUnchangedOnError(t, `[]`)
}

func TestTodoThroughPool(t *testing.T) {
	tool := newTodo(t, builtin.NewMemoryTodoStore())
	pool := tools.NewPool()
	if err := pool.Register(tool); err != nil {
		t.Fatal(err)
	}
	definition := tool.Definition()
	if definition.Name != "todo" {
		t.Fatalf("name = %q", definition.Name)
	}
	for _, term := range []string{"read", "write", "full items array"} {
		if !strings.Contains(definition.Description, term) {
			t.Errorf("description missing %q", term)
		}
	}

	type schema struct {
		Type                 string
		Properties           map[string]schema
		Items                *schema
		Required             []string
		Enum                 []string
		AdditionalProperties *bool
	}
	var root schema
	if err := json.Unmarshal(definition.Parameters, &root); err != nil {
		t.Fatal(err)
	}
	if root.Type != "object" || len(root.Properties) != 2 || !slices.Equal(root.Required, []string{"action"}) ||
		root.AdditionalProperties == nil || *root.AdditionalProperties {
		t.Fatalf("unexpected todo schema: %s", definition.Parameters)
	}
	action := root.Properties["action"]
	if action.Type != "string" || !slices.Equal(action.Enum, []string{"read", "write"}) {
		t.Errorf("unexpected action schema: %+v", action)
	}
	items := root.Properties["items"]
	if items.Type != "array" || items.Items == nil {
		t.Fatalf("expected an array of todo items: %+v", items)
	}
	item := items.Items
	if item.Type != "object" || len(item.Properties) != 2 || !slices.Equal(item.Required, []string{"content", "status"}) ||
		item.AdditionalProperties == nil || *item.AdditionalProperties {
		t.Fatalf("unexpected todo item schema: %s", definition.Parameters)
	}
	if content := item.Properties["content"]; content.Type != "string" {
		t.Errorf("unexpected content schema: %+v", content)
	}
	status := item.Properties["status"]
	if status.Type != "string" || !slices.Equal(status.Enum, []string{"pending", "in_progress", "completed"}) {
		t.Errorf("unexpected status schema: %+v", status)
	}

	for _, args := range []string{
		`{"action":"write","items":[{"content":"test","status":"in_progress"}]}`,
		readTodo,
	} {
		result, err := pool.Execute(t.Context(), "todo", json.RawMessage(args))
		if err != nil || result != tools.TextResult("1. [in_progress] test") {
			t.Errorf("pool.Execute %s: %+v, %v", args, result, err)
		}
	}
}
