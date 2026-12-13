package tools

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
)

type poolEntry struct {
	definition Definition
	tool       Tool
}

// Pool stores tools by name for discovery and execution.
type Pool struct {
	mu    sync.RWMutex
	tools map[string]poolEntry
}

// NewPool creates an empty tool pool.
func NewPool() *Pool {
	return &Pool{
		tools: make(map[string]poolEntry),
	}
}

// Register adds all tools together. An invalid tool or duplicate name leaves the pool unchanged.
func (p *Pool) Register(items ...Tool) error {
	if len(items) == 0 {
		return nil
	}
	// Read tool-owned definitions before taking the pool lock.
	staged := make(map[string]poolEntry, len(items))
	for _, tool := range items {
		definition, err := validateTool(tool)
		if err != nil {
			return err
		}
		if _, exists := staged[definition.Name]; exists {
			return fmt.Errorf("tools: duplicate tool %q", definition.Name)
		}
		staged[definition.Name] = poolEntry{
			definition: definition,
			tool:       tool,
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	// Check the entire batch against the current pool before publishing any entry.
	for name := range staged {
		if _, exists := p.tools[name]; exists {
			return fmt.Errorf("tools: duplicate tool %q", name)
		}
	}
	maps.Copy(p.tools, staged)
	return nil
}

// Definitions returns independent copies of the registered definitions in name order.
func (p *Pool) Definitions() []Definition {
	p.mu.RLock()
	definitions := make([]Definition, 0, len(p.tools))
	for _, entry := range p.tools {
		definition := entry.definition
		definition.Parameters = slices.Clone(definition.Parameters)
		definitions = append(definitions, definition)
	}
	p.mu.RUnlock()
	// The snapshot can be sorted without blocking registrations.
	slices.SortFunc(definitions, func(left, right Definition) int {
		return cmp.Compare(left.Name, right.Name)
	})
	return definitions
}

// Execute looks up a trimmed tool name and returns a recoverable failure for unknown names.
func (p *Pool) Execute(ctx context.Context, name string, args json.RawMessage) (Result, error) {
	name = strings.TrimSpace(name)
	p.mu.RLock()
	entry, ok := p.tools[name]
	p.mu.RUnlock()
	if !ok {
		return ErrorResult("unknown tool %q", name), nil
	}
	return entry.tool.Execute(ctx, args)
}

// validateTool normalizes a tool's definition and supplies an object schema for parameterless tools.
func validateTool(tool Tool) (Definition, error) {
	// A Tool interface holding a nil pointer still compares unequal to nil.
	value := reflect.ValueOf(tool)
	if tool == nil || (value.Kind() == reflect.Pointer && value.IsNil()) {
		return Definition{}, fmt.Errorf("tools: cannot register nil tool")
	}
	definition := tool.Definition()
	definition.Name = strings.TrimSpace(definition.Name)
	if definition.Name == "" {
		return Definition{}, fmt.Errorf("tools: tool name must not be empty")
	}
	parameters := bytes.TrimSpace(definition.Parameters)
	if len(parameters) == 0 {
		definition.Parameters = json.RawMessage(`{"type":"object","properties":{}}`)
	} else {
		if err := validateParametersSchema(parameters); err != nil {
			return Definition{}, fmt.Errorf("tools: tool %q: %w", definition.Name, err)
		}
		definition.Parameters = slices.Clone(parameters)
	}
	return definition, nil
}

// validateParametersSchema checks the top-level object type and the shape of properties and required.
func validateParametersSchema(parameters json.RawMessage) error {
	// Keep nested schemas opaque so large numeric constraints retain their JSON representation.
	var schema map[string]json.RawMessage
	if err := json.Unmarshal(parameters, &schema); err != nil {
		return fmt.Errorf("invalid parameters schema: %w", err)
	}
	var schemaType string
	if err := json.Unmarshal(schema["type"], &schemaType); err != nil || schemaType != "object" {
		return fmt.Errorf("parameters schema must declare type \"object\"")
	}
	// Each raw field starts at its first JSON token after the successful unmarshal above.
	if properties, exists := schema["properties"]; exists && properties[0] != '{' {
		return fmt.Errorf("parameters schema \"properties\" must be an object")
	}
	if required, exists := schema["required"]; exists {
		var fields []string
		if err := json.Unmarshal(required, &fields); err != nil || fields == nil {
			return fmt.Errorf("parameters schema \"required\" must be an array of strings")
		}
		for _, field := range fields {
			if strings.TrimSpace(field) == "" {
				return fmt.Errorf("parameters schema \"required\" must contain non-empty strings")
			}
		}
	}
	return nil
}
