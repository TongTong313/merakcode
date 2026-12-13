package messages_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/TongTong313/merakcode/internal/engine/messages"
	"github.com/google/uuid"
)

func TestNewID(t *testing.T) {
	first, second := messages.NewID("msg"), messages.NewID("msg")
	if first == second {
		t.Fatalf("duplicate ID %q", first)
	}
	checkID(t, first, "msg_")
	checkID(t, second, "msg_")
	checkID(t, messages.NewID(""), "")
	checkID(t, messages.NewID(" task "), "task_")
}

func checkID(t *testing.T, id, prefix string) {
	t.Helper()
	raw, ok := strings.CutPrefix(id, prefix)
	parsed, err := uuid.Parse(raw)
	if !ok || err != nil || parsed.Version() != 7 || parsed.String() != raw {
		t.Fatalf("ID %q: want prefix %q followed by a canonical UUIDv7", id, prefix)
	}
}

func TestMessageConstructors(t *testing.T) {
	first := messages.ToolResult{
		ToolCallID: "c1",
		Name:       "read",
		Content:    "file",
	}
	second := messages.ToolResult{
		ToolCallID: "c2",
		Name:       "list",
		Content:    "denied",
		IsError:    true,
	}
	results := []messages.ToolResult{
		first,
		second,
	}
	toolMsg := messages.NewToolResults(results...)
	results[0].Content = "edited"
	for _, tc := range []struct {
		name  string
		msg   messages.Message
		role  messages.Role
		parts []messages.Part
	}{
		{
			name: "user",
			msg:  messages.NewUserText("hello"),
			role: "user",
			parts: []messages.Part{
				{
					Type: messages.PartText,
					Text: "hello",
				},
			},
		},
		{
			name: "summary",
			msg:  messages.NewSummary("recap"),
			role: "user",
			parts: []messages.Part{
				{
					Type: messages.PartSummary,
					Text: "recap",
				},
			},
		},
		{
			name: "tool results",
			msg:  toolMsg,
			role: "tool",
			parts: []messages.Part{
				{
					Type:       messages.PartToolResult,
					ToolResult: &first,
				},
				{
					Type:       messages.PartToolResult,
					ToolResult: &second,
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkID(t, tc.msg.ID, "msg_")
			if tc.msg.CreatedAt.IsZero() || tc.msg.CreatedAt.Location() != time.UTC {
				t.Errorf("CreatedAt = %v, want a nonzero UTC time", tc.msg.CreatedAt)
			}
			if tc.msg.Role != tc.role || !reflect.DeepEqual(tc.msg.Parts, tc.parts) {
				t.Errorf("message = %+v, want role %s and parts %+v", tc.msg, tc.role, tc.parts)
			}
		})
	}
}

func TestTextContent(t *testing.T) {
	msg := messages.Message{
		Parts: []messages.Part{
			{
				Type: messages.PartReasoning,
				Text: "thinking",
			},
			{
				Type: messages.PartText,
				Text: "A",
			},
			{
				Type: messages.PartSummary,
				Text: "B",
			},
			{
				Type: messages.PartText,
				Text: "C",
			},
		},
	}
	if got := msg.TextContent(); got != "ABC" {
		t.Fatalf("TextContent() = %q, want ABC", got)
	}
}

func TestToolCalls(t *testing.T) {
	first := messages.ToolCall{
		ID:        "c1",
		Name:      "list",
		Arguments: json.RawMessage(`[1]`),
	}
	last := messages.ToolCall{
		ID:        "c2",
		Name:      "read",
		Arguments: json.RawMessage(`[2]`),
	}
	msg := messages.Message{
		Parts: []messages.Part{
			{
				Type:     messages.PartToolCall,
				ToolCall: &first,
			},
			{
				Type: messages.PartText,
				Text: "between calls",
			},
			{
				Type: messages.PartToolCall,
			},
			{
				Type:     messages.PartToolCall,
				ToolCall: &last,
			},
		},
	}
	got := msg.ToolCalls()
	wantCalls := []messages.ToolCall{
		first,
		last,
	}
	if !reflect.DeepEqual(got, wantCalls) {
		t.Fatalf("ToolCalls() = %+v, want both calls in order", got)
	}
	got[0].Arguments[1] = '9'
	if string(first.Arguments) != "[1]" {
		t.Fatalf("editing extracted arguments changed original to %s", first.Arguments)
	}
}

func TestMessageClone(t *testing.T) {
	fixture := func() messages.Message {
		return messages.Message{
			ID:        "m1",
			SessionID: "s1",
			TaskID:    "t1",
			Role:      messages.RoleAssistant,
			Parts: []messages.Part{
				{
					Type: messages.PartText,
					Text: "hello",
				},
				{
					Type: messages.PartToolCall,
					ToolCall: &messages.ToolCall{
						ID:        "c1",
						Arguments: json.RawMessage(`[1]`),
					},
				},
				{
					Type: messages.PartToolResult,
					ToolResult: &messages.ToolResult{
						ToolCallID: "c1",
						Content:    "ok",
					},
				},
			},
			Usage: &messages.Usage{
				TotalTokens: 5,
			},
			CreatedAt: time.Unix(100, 0).UTC(),
		}
	}
	original := fixture()
	clone := original.Clone()
	if !reflect.DeepEqual(clone, original) {
		t.Fatalf("clone = %+v, want %+v", clone, original)
	}
	clone.Parts[0].Text = "edited"
	clone.Parts[1].ToolCall.ID = "edited"
	clone.Parts[1].ToolCall.Arguments[1] = '9'
	clone.Parts[2].ToolResult.Content = "edited"
	clone.Usage.TotalTokens++
	if !reflect.DeepEqual(original, fixture()) {
		t.Fatalf("editing clone changed the original: %+v", original)
	}
	for _, msg := range []messages.Message{
		{},
		{
			Parts: []messages.Part{},
		},
	} {
		if got := msg.Clone(); !reflect.DeepEqual(got, msg) {
			t.Fatalf("cloning empty message changed its shape: %#v", got)
		}
	}
}

func TestMessageJSON(t *testing.T) {
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	full := messages.Message{
		ID:        "msg_1",
		SessionID: "s1",
		TaskID:    "t1",
		Role:      messages.RoleAssistant,
		Parts: []messages.Part{
			{
				Type: messages.PartText,
				Text: "hello",
			},
			{
				Type: messages.PartReasoning,
				Text: "thinking",
			},
			{
				Type: messages.PartToolCall,
				ToolCall: &messages.ToolCall{
					ID:        "c1",
					Name:      "read",
					Arguments: json.RawMessage(`{"path":"a"}`),
				},
			},
			{
				Type: messages.PartToolResult,
				ToolResult: &messages.ToolResult{
					ToolCallID: "c1",
					Name:       "read",
					Content:    "missing",
					IsError:    true,
				},
			},
			{
				Type: messages.PartSummary,
				Text: "recap",
			},
		},
		Usage: &messages.Usage{
			InputTokens:  2,
			OutputTokens: 3,
			TotalTokens:  5,
		},
		CreatedAt: created,
	}
	for _, tc := range []struct {
		name string
		msg  messages.Message
		wire string
	}{
		{
			name: "all parts",
			msg:  full,
			wire: `{
			"id":"msg_1","session_id":"s1","task_id":"t1","role":"assistant",
			"parts":[{"type":"text","text":"hello"},{"type":"reasoning","text":"thinking"},
				{"type":"tool_call","tool_call":{"id":"c1","name":"read","arguments":{"path":"a"}}},
				{"type":"tool_result","tool_result":{"tool_call_id":"c1","name":"read","content":"missing","is_error":true}},
				{"type":"summary","text":"recap"}],
			"usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5},"created_at":"2026-01-02T03:04:05Z"
		}`,
		},
		{
			name: "optional fields omitted",
			msg: messages.Message{
				ID:   "msg_2",
				Role: messages.RoleSystem,
				Parts: []messages.Part{
					{
						Type: messages.PartText,
						Text: "hello",
					},
				},
				CreatedAt: created,
			},
			wire: `{"id":"msg_2","role":"system","parts":[{"type":"text","text":"hello"}],"created_at":"2026-01-02T03:04:05Z"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(tc.msg)
			if err != nil {
				t.Fatal(err)
			}
			var got, want map[string]any
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.wire), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("encoded message = %s, want %s", data, tc.wire)
			}
			var decoded messages.Message
			if err := json.Unmarshal(data, &decoded); err != nil {
				t.Fatal(err)
			}
			if !decoded.CreatedAt.Equal(tc.msg.CreatedAt) {
				t.Fatalf("decoded timestamp = %v, want %v", decoded.CreatedAt, tc.msg.CreatedAt)
			}
			// Compare the remaining fields independently of time.Time's internal representation.
			decoded.CreatedAt = tc.msg.CreatedAt
			if !reflect.DeepEqual(decoded, tc.msg) {
				t.Fatalf("round trip = %+v, want %+v", decoded, tc.msg)
			}
		})
	}
}
