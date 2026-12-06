package catalog_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/TongTong313/merakcode/internal/engine/messages"
	"github.com/TongTong313/merakcode/internal/engine/providers"
	"github.com/TongTong313/merakcode/internal/engine/providers/catalog"
)

func TestBuiltInOpenAI(t *testing.T) {
	registry, err := catalog.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	want := []providers.Preset{{
		ID: "openai", Name: "OpenAI", Protocol: providers.ProtocolOpenAI, BuiltIn: true,
		BaseURL: "https://api.openai.com/v1", DefaultModel: "gpt-6.2-sol",
		APIKeyEnv: "OPENAI_API_KEY", UseMaxCompletionTokens: true,
	}}
	if got := registry.List(); !reflect.DeepEqual(got, want) {
		t.Fatalf("List() = %+v, want %+v", got, want)
	}
}

func TestCatalogStreams(t *testing.T) {
	for _, scenario := range []struct {
		id, model, limitField, route string
		includeUsage                 bool
	}{
		{"openai", "gpt-6.2-sol", "max_completion_tokens", "", true},
		{"gateway", "gateway-model", "max_tokens", "runtime", false},
	} {
		t.Run(scenario.id, func(t *testing.T) {
			server := newStreamServer(t, scenario.model, scenario.limitField, scenario.route, scenario.includeUsage)
			defer server.Close()
			registry, err := catalog.NewRegistry()
			if err != nil {
				t.Fatal(err)
			}
			config := providers.ClientConfig{APIKey: "test-key", BaseURL: server.URL + "/v1"}
			if scenario.id == "gateway" {
				if err := registry.RegisterPreset(providers.Preset{
					ID: "gateway", Protocol: providers.ProtocolOpenAI, BaseURL: server.URL + "/v1",
					DefaultModel: "gateway-model", ExtraHeaders: map[string]string{"X-Route": "custom"},
					AllowEmptyAPIKey: true, DisableIncludeUsage: true,
				}); err != nil {
					t.Fatal(err)
				}
				config = providers.ClientConfig{ExtraHeaders: map[string]string{"x-route": "runtime"}}
			}
			client, err := registry.Build(scenario.id, config)
			if err != nil {
				t.Fatal(err)
			}
			var events []providers.StreamEvent
			reply, err := client.Stream(t.Context(), providers.Request{
				Messages: []messages.Message{messages.NewUserText("hi")}, MaxTokens: 256,
			}, func(event providers.StreamEvent) error {
				events = append(events, event)
				return nil
			})
			if err != nil || reply.TextContent() != "hello" {
				t.Fatalf("Stream = %q, %v", reply.TextContent(), err)
			}
			want := []providers.StreamEvent{{Type: providers.EventTextDelta, Text: "hello"}, {Type: providers.EventDone, FinishReason: "stop"}}
			if !reflect.DeepEqual(events, want) {
				t.Fatalf("stream events = %+v, want %+v", events, want)
			}
		})
	}
}

func newStreamServer(t *testing.T, model, limitField, route string, includeUsage bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodPost || request.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected route %s %s", request.Method, request.URL.Path)
		}
		if got := request.Header.Get("X-Route"); got != route {
			t.Errorf("X-Route = %q, want %q", got, route)
		}
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body["model"] != model || body[limitField] != float64(256) || body["stream"] != true {
			t.Errorf("unexpected model, token limit or streaming flag in %+v", body)
		}
		_, completionLimit := body["max_completion_tokens"]
		_, legacyLimit := body["max_tokens"]
		_, streamOptions := body["stream_options"]
		if completionLimit == legacyLimit || streamOptions != includeUsage {
			t.Errorf("unexpected token or usage options in %+v", body)
		}
		writer.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(writer, `data: {"id":"reply","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":"stop"}]}

data: [DONE]

`)
	}))
}
