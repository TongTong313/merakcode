package catalog_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/TongTong313/merakcode/internal/engine/messages"
	"github.com/TongTong313/merakcode/internal/engine/providers"
	"github.com/TongTong313/merakcode/internal/engine/providers/catalog"
)

func TestBuiltInPresets(t *testing.T) {
	pool, err := catalog.NewPool()
	if err != nil {
		t.Fatal(err)
	}
	want := []providers.Preset{
		{
			ID:           "bailian",
			Name:         "Alibaba Bailian",
			Protocol:     providers.ProtocolBailian,
			BuiltIn:      true,
			BaseURL:      "https://dashscope.aliyuncs.com/compatible-mode/v1",
			DefaultModel: "qwen-plus",
			APIKeyEnv:    "DASHSCOPE_API_KEY",
		},
		{
			ID:           "deepseek",
			Name:         "DeepSeek",
			Protocol:     providers.ProtocolDeepSeek,
			BuiltIn:      true,
			BaseURL:      "https://api.deepseek.com/v1",
			DefaultModel: "deepseek-flash",
			APIKeyEnv:    "DEEPSEEK_API_KEY",
		},
		{
			ID:                     "openai",
			Name:                   "OpenAI",
			Protocol:               providers.ProtocolOpenAI,
			BuiltIn:                true,
			BaseURL:                "https://api.openai.com/v1",
			DefaultModel:           "gpt-6.2-sol",
			APIKeyEnv:              "OPENAI_API_KEY",
			UseMaxCompletionTokens: true,
		},
		{
			ID:           "siliconflow",
			Name:         "SiliconFlow",
			Protocol:     providers.ProtocolSiliconFlow,
			BuiltIn:      true,
			BaseURL:      "https://api.siliconflow.cn/v1",
			DefaultModel: "deepseek-ai/DeepSeek-V4-Flash",
			APIKeyEnv:    "SILICONFLOW_API_KEY",
		},
	}
	if got := pool.List(); !reflect.DeepEqual(got, want) {
		t.Fatalf("List() = %+v, want %+v", got, want)
	}
}

func TestCatalogStreams(t *testing.T) {
	for _, scenario := range []struct {
		id, model, limitField, route string
		includeUsage                 bool
	}{
		{
			id:           "openai",
			model:        "gpt-6.2-sol",
			limitField:   "max_completion_tokens",
			route:        "",
			includeUsage: true,
		},
		{
			id:           "bailian",
			model:        "qwen-plus",
			limitField:   "max_tokens",
			route:        "",
			includeUsage: true,
		},
		{
			id:           "siliconflow",
			model:        "deepseek-ai/DeepSeek-V4-Flash",
			limitField:   "max_tokens",
			route:        "",
			includeUsage: true,
		},
		{
			id:           "deepseek",
			model:        "deepseek-flash",
			limitField:   "max_tokens",
			route:        "",
			includeUsage: true,
		},
		{
			id:           "gateway",
			model:        "gateway-model",
			limitField:   "max_tokens",
			route:        "runtime",
			includeUsage: false,
		},
	} {
		t.Run(scenario.id, func(t *testing.T) {
			server := newStreamServer(t, scenario.model, scenario.limitField, scenario.route, scenario.includeUsage)
			defer server.Close()
			pool, err := catalog.NewPool()
			if err != nil {
				t.Fatal(err)
			}
			config := providers.ClientConfig{
				APIKey:  "test-key",
				BaseURL: server.URL + "/v1",
			}
			if scenario.id == "gateway" {
				if err := pool.RegisterPreset(providers.Preset{
					ID:           "gateway",
					Protocol:     providers.ProtocolOpenAICompatible,
					BaseURL:      server.URL + "/v1",
					DefaultModel: "gateway-model",
					ExtraHeaders: map[string]string{
						"X-Route": "custom",
					},
					AllowEmptyAPIKey:    true,
					DisableIncludeUsage: true,
				}); err != nil {
					t.Fatal(err)
				}
				config = providers.ClientConfig{
					ExtraHeaders: map[string]string{
						"x-route": "runtime",
					},
				}
			}
			client, err := pool.Build(scenario.id, config)
			if err != nil {
				t.Fatal(err)
			}
			var events []providers.StreamEvent
			reply, err := client.Stream(t.Context(), providers.Request{
				Messages: []messages.Message{
					messages.NewUserText("hi"),
				},
				MaxTokens: 256,
			}, func(event providers.StreamEvent) error {
				events = append(events, event)
				return nil
			})
			if err != nil || reply.TextContent() != "hello" {
				t.Fatalf("Stream = %q, %v", reply.TextContent(), err)
			}
			want := []providers.StreamEvent{
				{
					Type: providers.EventReasoningDelta,
					Text: "thinking",
				},
				{
					Type: providers.EventTextDelta,
					Text: "hello",
				},
				{
					Type:         providers.EventDone,
					FinishReason: "stop",
				},
			}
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
		options, hasOptions := body["stream_options"]
		if completionLimit == legacyLimit {
			t.Errorf("expected exactly one token limit in %+v", body)
		}
		if includeUsage {
			if !reflect.DeepEqual(options, map[string]any{
				"include_usage": true,
			}) {
				t.Errorf("stream_options = %v, want include_usage enabled", options)
			}
		} else if hasOptions {
			t.Errorf("unexpected stream_options: %v", options)
		}
		writer.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(writer, `data: {"id":"reply","choices":[{"index":0,"delta":{"reasoning_content":"thinking","content":"hello"},"finish_reason":"stop"}]}

data: [DONE]

`)
	}))
}

func TestCloudBuildRequiresKey(t *testing.T) {
	pool, err := catalog.NewPool()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{
		"openai",
		"bailian",
		"deepseek",
		"siliconflow",
	} {
		t.Run(id, func(t *testing.T) {
			client, err := pool.Build(id, providers.ClientConfig{})
			if client != nil || err == nil || err.Error() != id+": api key is required" {
				t.Errorf("Build without key = %v, %v", client, err)
			}
		})
	}
}

func TestOpenAICloudPreset(t *testing.T) {
	server := newStreamServer(t, "cloud-model", "max_tokens", "", true)
	defer server.Close()
	pool, err := catalog.NewPool()
	if err != nil {
		t.Fatal(err)
	}
	err = pool.RegisterPreset(providers.Preset{
		ID:                  "cloud",
		Protocol:            providers.ProtocolOpenAI,
		BaseURL:             server.URL + "/v1",
		DefaultModel:        "cloud-model",
		AllowEmptyAPIKey:    true,
		DisableIncludeUsage: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("requires key despite preset", func(t *testing.T) {
		client, err := pool.Build("cloud", providers.ClientConfig{})
		if client != nil || err == nil || err.Error() != "openai: api key is required" {
			t.Fatalf("Build without key = %v, %v", client, err)
		}
	})
	t.Run("requests usage despite preset", func(t *testing.T) {
		client, err := pool.Build("cloud", providers.ClientConfig{
			APIKey: "test-key",
		})
		if err != nil {
			t.Fatal(err)
		}
		reply, err := client.Stream(t.Context(), providers.Request{
			MaxTokens: 256,
		}, nil)
		if err != nil || reply.TextContent() != "hello" {
			t.Fatalf("cloud stream = %q, %v", reply.TextContent(), err)
		}
	})
}

func TestCustomLocalProvider(t *testing.T) {
	pool, err := catalog.NewPool()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Get("openai-compatible"); !errors.Is(err, providers.ErrProviderNotFound) {
		t.Errorf("unexpected built-in compatible preset: %v", err)
	}
	err = pool.RegisterPreset(providers.Preset{
		ID:               "local",
		Protocol:         providers.ProtocolOpenAICompatible,
		DefaultModel:     "local-model",
		AllowEmptyAPIKey: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	preset, err := pool.Get("local")
	if err != nil || preset.BuiltIn {
		t.Fatalf("expected a user preset, got %+v, %v", preset, err)
	}
	if client, err := pool.Build("local", providers.ClientConfig{}); client != nil || err == nil || err.Error() != `providers: base url is required for "local"` {
		t.Fatalf("missing URL: client %v, error %v", client, err)
	}
	server := newStreamServer(t, "local-model", "max_tokens", "", true)
	defer server.Close()
	client, err := pool.Build("local", providers.ClientConfig{
		BaseURL: server.URL + "/v1",
	})
	if err != nil {
		t.Fatal(err)
	}
	msg, err := client.Stream(t.Context(), providers.Request{
		MaxTokens: 256,
	}, nil)
	if err != nil || msg.TextContent() != "hello" {
		t.Fatalf("local stream = %q, %v", msg.TextContent(), err)
	}
}

// Both the configured key and the injected transport must reach the relay.
func TestCustomRelay(t *testing.T) {
	server := newStreamServer(t, "relay-model", "max_completion_tokens", "relay", false)
	defer server.Close()
	usedTransport := false
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		usedTransport = true
		if r.Header.Get("Authorization") != "Bearer relay-key" {
			t.Error("relay credential did not match")
		}
		return server.Client().Transport.RoundTrip(r)
	})
	pool, err := catalog.NewPool()
	if err != nil {
		t.Fatal(err)
	}
	err = pool.RegisterPreset(providers.Preset{
		ID:           "relay",
		Protocol:     providers.ProtocolOpenAICompatible,
		BaseURL:      server.URL + "/v1",
		DefaultModel: "relay-model",
		ExtraHeaders: map[string]string{
			"X-Route": "relay",
		},
		DisableIncludeUsage:    true,
		UseMaxCompletionTokens: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := providers.ClientConfig{
		APIKey: "relay-key",
		HTTPClient: &http.Client{
			Transport: transport,
		},
		MaxRetries: new(0),
	}
	if client, err := pool.Build("relay", providers.ClientConfig{
		APIKey:     "relay-key",
		MaxRetries: new(-1),
	}); client != nil || err == nil || !strings.Contains(err.Error(), "max retries") {
		t.Fatal("expected a retry configuration error and a nil client")
	}
	client, err := pool.Build("relay", cfg)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := client.Stream(t.Context(), providers.Request{
		MaxTokens: 256,
	}, nil)
	if !usedTransport {
		t.Error("relay did not use the configured HTTP client")
	}
	if err != nil || msg.TextContent() != "hello" {
		t.Fatalf("relay stream = %q, %v", msg.TextContent(), err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}
