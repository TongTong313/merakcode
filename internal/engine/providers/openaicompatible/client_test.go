package openaicompatible_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/TongTong313/merakcode/internal/engine/messages"
	"github.com/TongTong313/merakcode/internal/engine/providers"
	"github.com/TongTong313/merakcode/internal/engine/providers/openaicompatible"
)

func TestStream(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "host-secret")
	t.Setenv("OPENAI_CUSTOM_HEADERS", "X-Host-Key: host-secret")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if r.URL.Path != "/v1/chat/completions" || body["model"] != "local" || body["max_tokens"] != float64(12) || body["stream"] != true {
			t.Errorf("unexpected request to %s: %+v", r.URL.Path, body)
		}
		if r.Header.Get("X-Host-Key") != "" || strings.Contains(r.Header.Get("Authorization"), "host-secret") {
			t.Error("host credentials reached gateway")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"id":"reply","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":"stop"}]}

data: [DONE]

`)
	}))
	defer server.Close()
	client, err := openaicompatible.NewClient(openaicompatible.Config{
		BaseURL:          server.URL + "/v1",
		AllowEmptyAPIKey: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var events []providers.StreamEvent
	request := providers.Request{
		Model: "local",
		Messages: []messages.Message{
			messages.NewUserText("hi"),
		},
		MaxTokens: 12,
	}
	reply, err := client.Stream(t.Context(), request, func(event providers.StreamEvent) error {
		events = append(events, event)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []providers.StreamEvent{
		{
			Type: providers.EventTextDelta,
			Text: "hello",
		},
		{
			Type:         providers.EventDone,
			FinishReason: "stop",
		},
	}
	if !reflect.DeepEqual(events, want) || reply.Role != messages.RoleAssistant || reply.TextContent() != "hello" || reply.ID == "" || reply.CreatedAt.IsZero() {
		t.Fatalf("reply = %+v, events = %+v", reply, events)
	}
}

func TestInvalidConfig(t *testing.T) {
	for _, tc := range []struct {
		config openaicompatible.Config
		want   string
	}{
		{
			openaicompatible.Config{},
			"openaicompatible: base url is required",
		},
		{
			openaicompatible.Config{
				APIKey:     "test-key",
				BaseURL:    "http://localhost",
				MaxRetries: new(-1),
			},
			"openaicompatible: max retries must be non-negative",
		},
		{
			openaicompatible.Config{
				BaseURL: "local",
				APIKey:  " ",
			},
			"openaicompatible: api key is required",
		},
	} {
		if _, err := openaicompatible.NewClient(tc.config); err == nil || err.Error() != tc.want {
			t.Errorf("want %q, got %v", tc.want, err)
		}
	}
}

func TestLocalGateway(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test-environment-secret")
	t.Setenv("OPENAI_CUSTOM_HEADERS", "X-API-Key: test-header-secret")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Authorization"), "test-environment-secret") || r.Header.Get("X-API-Key") != "" {
			t.Error("environment key reached gateway")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body["model"] != "local" || body["max_completion_tokens"] != float64(7) {
			t.Errorf("unexpected body: %v", body)
		}
		for _, key := range []string{
			"max_tokens",
			"stream_options",
			"temperature",
		} {
			if _, ok := body[key]; ok {
				t.Errorf("unexpected %s", key)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	client, err := openaicompatible.NewClient(openaicompatible.Config{
		BaseURL:                server.URL,
		DefaultModel:           " local ",
		AllowEmptyAPIKey:       true,
		DisableIncludeUsage:    true,
		UseMaxCompletionTokens: true,
		MaxRetries:             new(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.Stream(t.Context(), providers.Request{
		MaxTokens: 7,
		Messages: []messages.Message{
			messages.NewUserText("hello"),
		},
	}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestModelRequired(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("sent request without model")
	}))
	defer server.Close()
	client, err := openaicompatible.NewClient(openaicompatible.Config{
		BaseURL:          server.URL,
		AllowEmptyAPIKey: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Stream(t.Context(), providers.Request{
		Model: " ",
	}, nil)
	if err == nil || err.Error() != "openaicompatible: model is required" {
		t.Errorf("expected missing model error, got %v", err)
	}
}
