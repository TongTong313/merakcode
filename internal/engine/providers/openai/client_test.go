package openai_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/TongTong313/merakcode/internal/engine/messages"
	"github.com/TongTong313/merakcode/internal/engine/providers"
	"github.com/TongTong313/merakcode/internal/engine/providers/openai"
)

func TestStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if r.URL.Path != "/v1/chat/completions" || body["model"] != openai.DefaultModel || body["max_tokens"] != float64(12) || body["stream"] != true {
			t.Errorf("unexpected request to %s: %+v", r.URL.Path, body)
		}

		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"id":"reply","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":"stop"}]}

data: [DONE]

`)
	}))
	defer server.Close()
	client, err := openai.NewClient(openai.Config{
		BaseURL: server.URL + "/v1",
		APIKey:  "test-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	var events []providers.StreamEvent
	request := providers.Request{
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

func TestMaxCompletionTokens(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body["model"] != "custom" || body["max_completion_tokens"] != float64(7) || !reflect.DeepEqual(body["stream_options"], map[string]any{
			"include_usage": true,
		}) {
			t.Errorf("unexpected body: %v", body)
		}
		if _, ok := body["max_tokens"]; ok {
			t.Error("unexpected max_tokens")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	client, err := openai.NewClient(openai.Config{
		BaseURL:                server.URL,
		APIKey:                 "test-key",
		DefaultModel:           " custom ",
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

func TestInvalidConfig(t *testing.T) {
	for _, tc := range []struct {
		config openai.Config
		want   string
	}{
		{
			openai.Config{
				APIKey: " ",
			},
			"openai: api key is required",
		},
		{
			openai.Config{
				APIKey:     "test-key",
				BaseURL:    "http://localhost",
				MaxRetries: new(-1),
			},
			"openai: max retries must be non-negative",
		},
	} {
		if _, err := openai.NewClient(tc.config); err == nil || err.Error() != tc.want {
			t.Errorf("want %q, got %v", tc.want, err)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestDefaultEndpoint(t *testing.T) {
	if openai.DefaultBaseURL != "https://api.openai.com/v1" || openai.DefaultModel != "gpt-6.2-sol" || openai.DefaultAPIKeyEnv != "OPENAI_API_KEY" {
		t.Fatalf("unexpected OpenAI defaults: %q, %q, %q", openai.DefaultBaseURL, openai.DefaultModel, openai.DefaultAPIKeyEnv)
	}
	t.Setenv("OPENAI_BASE_URL", "https://host.invalid/v1")
	t.Setenv("OPENAI_API_KEY", "host-secret")
	t.Setenv("OPENAI_CUSTOM_HEADERS", "X-Host-Key: host-secret")
	var requested bool
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requested = true
		if r.URL.String() != "https://api.openai.com/v1/chat/completions" {
			t.Errorf("unexpected URL %s", r.URL)
		}
		if r.Header.Get("Authorization") != "Bearer test-key" || r.Header.Get("X-Host-Key") != "" {
			t.Error("request credentials differ from configuration")
		}
		var body struct {
			Model string
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != openai.DefaultModel {
			t.Errorf("request model = %q, decode error = %v", body.Model, err)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Content-Type": {
					"text/event-stream",
				},
			},
			Body: io.NopCloser(strings.NewReader("data: [DONE]\n\n")),
		}, nil
	})
	client, err := openai.NewClient(openai.Config{
		APIKey:       "test-key",
		BaseURL:      " ",
		DefaultModel: " ",
		HTTPClient: &http.Client{
			Transport: transport,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Stream(t.Context(), providers.Request{}, nil); err != nil {
		t.Fatal(err)
	}
	if !requested {
		t.Fatal("expected a request to the default endpoint")
	}
}
