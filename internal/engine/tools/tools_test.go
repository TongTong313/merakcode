package tools_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/TongTong313/merakcode/internal/engine/tools"
)

type stubTool struct {
	definition tools.Definition
	execute    func(context.Context, json.RawMessage) (tools.Result, error)
}

func (s stubTool) Definition() tools.Definition {
	return s.definition
}

func (s stubTool) Execute(ctx context.Context, args json.RawMessage) (tools.Result, error) {
	return s.execute(ctx, args)
}

func toolWithSchema(name, parameters string) stubTool {
	return stubTool{
		definition: tools.Definition{
			Name:       name,
			Parameters: json.RawMessage(parameters),
		},
	}
}

func TestPoolValidatesRegistrations(t *testing.T) {
	for _, test := range []struct {
		label string
		tool  tools.Tool
	}{
		{
			label: "blank name",
			tool:  toolWithSchema("  ", ""),
		},
		{
			label: "duplicate name",
			tool:  toolWithSchema(" echo ", ""),
		},
		{
			label: "invalid JSON",
			tool:  toolWithSchema("new", "{bad"),
		},
		{
			label: "null schema",
			tool:  toolWithSchema("new", "null"),
		},
		{
			label: "non-object schema",
			tool:  toolWithSchema("new", "[]"),
		},
		{
			label: "missing type",
			tool:  toolWithSchema("new", "{}"),
		},
		{
			label: "array type",
			tool:  toolWithSchema("new", `{"type":"array"}`),
		},
		{
			label: "properties array",
			tool:  toolWithSchema("new", `{"type":"object","properties":[]}`),
		},
		{
			label: "null properties",
			tool:  toolWithSchema("new", `{"type":"object","properties":null}`),
		},
		{
			label: "required string",
			tool:  toolWithSchema("new", `{"type":"object","required":"path"}`),
		},
		{
			label: "null required",
			tool:  toolWithSchema("new", `{"type":"object","required":null}`),
		},
		{
			label: "required number",
			tool:  toolWithSchema("new", `{"type":"object","required":[1]}`),
		},
		{
			label: "null required field",
			tool:  toolWithSchema("new", `{"type":"object","required":["path",null]}`),
		},
		{
			label: "blank required field",
			tool:  toolWithSchema("new", `{"type":"object","required":[" "]}`),
		},
		{
			label: "nil tool",
			tool:  nil,
		},
	} {
		t.Run(test.label, func(t *testing.T) {
			pool := tools.NewPool()
			if err := pool.Register(toolWithSchema("echo", "")); err != nil {
				t.Fatal(err)
			}
			if err := pool.Register(test.tool); err == nil {
				t.Fatal("Register() accepted an invalid tool")
			}
		})
	}
}

func TestPoolAcceptsEmptyRegistration(t *testing.T) {
	pool := tools.NewPool()
	if err := pool.Register(); err != nil || len(pool.Definitions()) != 0 {
		t.Fatalf("empty registration changed pool or returned %v", err)
	}
}

func TestPoolNormalizesParameters(t *testing.T) {
	const schema = `{"type":"object","properties":{"path":{}},"required":["path"]}`
	for _, test := range []struct {
		raw  string
		want string
	}{
		{
			raw:  "",
			want: `{"type":"object","properties":{}}`,
		},
		{
			raw:  " \t\n",
			want: `{"type":"object","properties":{}}`,
		},
		{
			raw:  " " + schema + " ",
			want: schema,
		},
	} {
		pool := tools.NewPool()
		if err := pool.Register(toolWithSchema(" echo ", test.raw)); err != nil {
			t.Fatal(err)
		}
		definitions := pool.Definitions()
		if len(definitions) != 1 || definitions[0].Name != "echo" || string(definitions[0].Parameters) != test.want {
			t.Fatalf("Definitions() = %+v, want echo with schema %s", definitions, test.want)
		}
	}
}

func TestPoolPreservesSchemaWithLargeNumbers(t *testing.T) {
	const schema = `{
		"type": "object",
		"properties": {"scale": {"type": "number", "maximum": 1e400}},
		"required": ["scale"]
	}`
	pool := tools.NewPool()
	if err := pool.Register(toolWithSchema("measure", schema)); err != nil {
		t.Fatal(err)
	}
	definitions := pool.Definitions()
	if len(definitions) != 1 || string(definitions[0].Parameters) != schema {
		t.Fatalf("expected original schema bytes, got %+v", definitions)
	}
}

func TestPoolRegistersWholeBatchOrNothing(t *testing.T) {
	for _, test := range []struct {
		label string
		last  tools.Tool
	}{
		{
			label: "duplicate within batch",
			last:  toolWithSchema(" new ", ""),
		},
		{
			label: "conflict with existing tool",
			last:  toolWithSchema("existing", ""),
		},
		{
			label: "invalid tool in batch",
			last:  nil,
		},
		{
			label: "typed nil tool pointer",
			last:  (*stubTool)(nil),
		},
	} {
		t.Run(test.label, func(t *testing.T) {
			pool := tools.NewPool()
			existing := toolWithSchema("existing", "")
			existing.execute = func(context.Context, json.RawMessage) (tools.Result, error) {
				return tools.TextResult("still available"), nil
			}
			if err := pool.Register(existing); err != nil {
				t.Fatal(err)
			}
			before := pool.Definitions()
			if err := pool.Register(toolWithSchema("new", ""), test.last); err == nil {
				t.Fatal("Register() accepted a conflicting or invalid batch")
			}
			if got := pool.Definitions(); !reflect.DeepEqual(got, before) {
				t.Fatalf("failed registration changed the pool: %+v", got)
			}
			wantResult := tools.Result{
				Output: "still available",
			}
			if result, err := pool.Execute(t.Context(), "existing", nil); err != nil || result != wantResult {
				t.Fatalf("existing tool after failed registration = %+v, %v", result, err)
			}
		})
	}
}

func TestConcurrentRegistrationsWithSharedName(t *testing.T) {
	pool := tools.NewPool()
	type registration struct {
		name string
		err  error
	}
	start := make(chan struct{})
	results := make(chan registration, 2)
	for _, name := range []string{
		"first",
		"second",
	} {
		go func() {
			<-start
			results <- registration{
				name: name,
				err:  pool.Register(toolWithSchema(name, ""), toolWithSchema("shared", "")),
			}
		}()
	}
	close(start)
	var winners []string
	for range 2 {
		if result := <-results; result.err == nil {
			winners = append(winners, result.name)
		}
	}
	if len(winners) != 1 {
		t.Fatalf("expected one successful registration, got %v", winners)
	}
	definitions := pool.Definitions()
	if len(definitions) != 2 {
		t.Fatalf("expected only the winning batch, got %+v", definitions)
	}
	for _, definition := range definitions {
		if definition.Name != "shared" && definition.Name != winners[0] {
			t.Fatalf("found tool from the rejected batch: %q", definition.Name)
		}
	}
}

func TestPoolReturnsSortedIndependentDefinitions(t *testing.T) {
	const schema = `{"type":"object","properties":{"path":{}}}`
	read := toolWithSchema(" read ", schema)
	pool := tools.NewPool()
	if err := pool.Register(toolWithSchema("write", ""), &read, toolWithSchema("edit", "")); err != nil {
		t.Fatal(err)
	}

	// Neither the tool nor a menu consumer owns the pool's stored definition.
	read.definition.Name = "changed"
	read.definition.Parameters[0] = '!'
	for _, definition := range pool.Definitions() {
		if definition.Name == "read" {
			if string(definition.Parameters) != schema {
				t.Errorf("registered schema changed with its source: %s", definition.Parameters)
			}
			definition.Parameters[0] = '?'
		}
	}
	definitions := pool.Definitions()
	var names []string
	for _, definition := range definitions {
		names = append(names, definition.Name)
		if definition.Name == "read" && string(definition.Parameters) != schema {
			t.Errorf("editing the returned menu changed the stored schema: %s", definition.Parameters)
		}
	}
	wantNames := []string{
		"edit",
		"read",
		"write",
	}
	if !reflect.DeepEqual(names, wantNames) {
		t.Fatalf("menu names in order = %v", names)
	}
}

func TestPoolExecuteReportsUnknownTool(t *testing.T) {
	result, err := tools.NewPool().Execute(t.Context(), " missing ", nil)
	if err != nil || !result.IsError || !strings.Contains(result.Output, "missing") {
		t.Fatalf("expected a recoverable error naming the missing tool, got %+v, %v", result, err)
	}
}

func TestPoolExecuteForwardsToolOutcome(t *testing.T) {
	pool := tools.NewPool()
	echo := toolWithSchema("echo", "")
	echo.execute = func(ctx context.Context, args json.RawMessage) (tools.Result, error) {
		if err := ctx.Err(); err != nil {
			return tools.Result{}, err
		}
		return tools.Result{
			Output:  "missing path",
			IsError: true,
		}, nil
	}
	if err := pool.Register(echo); err != nil {
		t.Fatal(err)
	}
	wantResult := tools.Result{
		Output:  "missing path",
		IsError: true,
	}
	result, err := pool.Execute(t.Context(), " echo ", nil)
	if err != nil || result != wantResult {
		t.Fatalf("recoverable tool failure = %+v, %v", result, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	result, err = pool.Execute(ctx, "echo", nil)
	if result != (tools.Result{}) || err != context.Canceled {
		t.Fatalf("canceled call = %+v, %v", result, err)
	}
}

func TestDecodeArgsReturnsObjectOrCleanZero(t *testing.T) {
	type arguments struct {
		Path  string `json:"path"`
		Count int    `json:"count"`
	}
	for _, test := range []struct {
		label     string
		raw       json.RawMessage
		want      arguments
		wantError bool
	}{
		{
			label: "object",
			raw:   json.RawMessage(` {"path":"file.txt","count":2} `),
			want: arguments{
				Path:  "file.txt",
				Count: 2,
			},
		},
		{
			label: "nil",
		},
		{
			label: "blank",
			raw:   json.RawMessage(" \r\n\t"),
		},
		{
			label:     "array",
			raw:       json.RawMessage(`[]`),
			wantError: true,
		},
		{
			label:     "string",
			raw:       json.RawMessage(`"file.txt"`),
			wantError: true,
		},
		{
			label:     "null",
			raw:       json.RawMessage(`null`),
			wantError: true,
		},
		{
			label:     "malformed",
			raw:       json.RawMessage(`{bad`),
			wantError: true,
		},
		{
			label:     "wrong type after valid field",
			raw:       json.RawMessage(`{"path":"file.txt","count":"two"}`),
			wantError: true,
		},
		{
			label:     "trailing object",
			raw:       json.RawMessage(`{"path":"file.txt"}{}`),
			wantError: true,
		},
		{
			label:     "trailing garbage",
			raw:       json.RawMessage(`{"path":"file.txt"}!`),
			wantError: true,
		},
	} {
		t.Run(test.label, func(t *testing.T) {
			got, err := tools.DecodeArgs[arguments](test.raw)
			if (err != nil) != test.wantError || got != test.want {
				t.Fatalf("DecodeArgs(%s) = %+v, %v; want %+v, error=%t", test.raw, got, err, test.want, test.wantError)
			}
		})
	}

	// An empty object decoded into a map is initialized, unlike the map's nil zero value.
	fields, err := tools.DecodeArgs[map[string]string](nil)
	if err != nil || fields == nil || len(fields) != 0 {
		t.Fatalf("DecodeArgs(nil) = %#v, %v; want an empty object", fields, err)
	}
}

func TestPoolDispatchesRegisteredTool(t *testing.T) {
	definition := tools.Definition{
		Name:        "echo",
		Description: "Echo the arguments",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}}}`),
	}
	echo := stubTool{
		definition: definition,
		execute: func(ctx context.Context, args json.RawMessage) (tools.Result, error) {
			if ctx != t.Context() {
				t.Fatal("tool received a different context")
			}
			return tools.TextResult(string(args)), nil
		},
	}
	pool := tools.NewPool()
	if err := pool.Register(echo); err != nil {
		t.Fatal(err)
	}
	wantDefinitions := []tools.Definition{
		definition,
	}
	if got := pool.Definitions(); !reflect.DeepEqual(got, wantDefinitions) {
		t.Fatalf("Definitions() = %+v, want %+v", got, definition)
	}
	args := json.RawMessage(`{ "text": "hello" }`)
	result, err := pool.Execute(t.Context(), "echo", args)
	wantResult := tools.Result{
		Output: string(args),
	}
	if err != nil || result != wantResult {
		t.Fatalf("Execute() = %+v, %v", result, err)
	}
}
