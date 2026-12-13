package siliconflow_test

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
	"github.com/TongTong313/merakcode/internal/engine/providers/siliconflow"
)

func TestStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if r.URL.Path != "/v1/chat/completions" || body["model"] != "deepseek-ai/DeepSeek-V4-Flash" || body["max_tokens"] != float64(12) || body["stream"] != true {
			t.Errorf("unexpected request to %s: %+v", r.URL.Path, body)
		}

		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"id":"reply","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":"stop"}]}

data: [DONE]

`)
	}))
	defer server.Close()
	client, err := siliconflow.NewClient(siliconflow.Config{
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

func TestInvalidConfig(t *testing.T) {
	for _, tc := range []struct {
		config siliconflow.Config
		want   string
	}{
		{
			siliconflow.Config{
				APIKey: " ",
			},
			"siliconflow: api key is required",
		},
		{
			siliconflow.Config{
				APIKey:     "test-key",
				BaseURL:    "http://localhost",
				MaxRetries: new(-1),
			},
			"siliconflow: max retries must be non-negative",
		},
	} {
		if _, err := siliconflow.NewClient(tc.config); err == nil || err.Error() != tc.want {
			t.Errorf("want %q, got %v", tc.want, err)
		}
	}
}

// Capture the destination in memory so testing the official default never needs a real API key.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

func TestDefaultEndpoint(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "host-secret")
	t.Setenv("OPENAI_CUSTOM_HEADERS", "X-Host-Key: host-secret")
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://api.siliconflow.cn/v1/chat/completions" {
			t.Errorf("unexpected URL %s", r.URL)
		}
		if r.Header.Get("X-Host-Key") != "" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Error("request credentials differ from configuration")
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
	client, err := siliconflow.NewClient(siliconflow.Config{
		APIKey:  "test-key",
		BaseURL: " ",
		HTTPClient: &http.Client{
			Transport: transport,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.Stream(t.Context(), providers.Request{}, nil); err != nil {
		t.Fatal(err)
	}
}
