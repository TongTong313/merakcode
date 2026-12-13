package providers_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/TongTong313/merakcode/internal/engine/messages"
	"github.com/TongTong313/merakcode/internal/engine/providers"
	"github.com/TongTong313/merakcode/internal/engine/providers/bailian"
	"github.com/TongTong313/merakcode/internal/engine/providers/deepseek"
	"github.com/TongTong313/merakcode/internal/engine/providers/openai"
	"github.com/TongTong313/merakcode/internal/engine/providers/openaicompatible"
	"github.com/TongTong313/merakcode/internal/engine/providers/siliconflow"
)

// Exercise the same public streaming contract directly on each independent adapter.
func TestPeerStreamContract(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build contractClient
	}{
		{
			name: "openai",
			build: func(config providers.ClientConfig) (providers.Provider, error) {
				return openai.NewClient(openai.Config{
					APIKey:       config.APIKey,
					BaseURL:      config.BaseURL,
					DefaultModel: config.DefaultModel,
					ExtraHeaders: config.ExtraHeaders,
					HTTPClient:   config.HTTPClient,
					MaxRetries:   config.MaxRetries,
				})
			},
		},
		{
			name: "bailian",
			build: func(config providers.ClientConfig) (providers.Provider, error) {
				return bailian.NewClient(bailian.Config{
					APIKey:       config.APIKey,
					BaseURL:      config.BaseURL,
					DefaultModel: config.DefaultModel,
					ExtraHeaders: config.ExtraHeaders,
					HTTPClient:   config.HTTPClient,
					MaxRetries:   config.MaxRetries,
				})
			},
		},
		{
			name: "siliconflow",
			build: func(config providers.ClientConfig) (providers.Provider, error) {
				return siliconflow.NewClient(siliconflow.Config{
					APIKey:       config.APIKey,
					BaseURL:      config.BaseURL,
					DefaultModel: config.DefaultModel,
					ExtraHeaders: config.ExtraHeaders,
					HTTPClient:   config.HTTPClient,
					MaxRetries:   config.MaxRetries,
				})
			},
		},
		{
			name: "deepseek",
			build: func(config providers.ClientConfig) (providers.Provider, error) {
				return deepseek.NewClient(deepseek.Config{
					APIKey:       config.APIKey,
					BaseURL:      config.BaseURL,
					DefaultModel: config.DefaultModel,
					ExtraHeaders: config.ExtraHeaders,
					HTTPClient:   config.HTTPClient,
					MaxRetries:   config.MaxRetries,
				})
			},
		},
		{
			name: "openaicompatible",
			build: func(config providers.ClientConfig) (providers.Provider, error) {
				return openaicompatible.NewClient(openaicompatible.Config{
					APIKey:       config.APIKey,
					BaseURL:      config.BaseURL,
					DefaultModel: config.DefaultModel,
					ExtraHeaders: config.ExtraHeaders,
					HTTPClient:   config.HTTPClient,
					MaxRetries:   config.MaxRetries,
				})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("RequestTranslation", tc.build.requestTranslation)
			t.Run("InvalidRequest", func(t *testing.T) {
				tc.build.invalidRequest(t, tc.name+":")
			})
			t.Run("StreamedReply", tc.build.streamedReply)
			t.Run("InterleavedToolCalls", tc.build.interleavedToolCalls)
			t.Run("StreamUsage", tc.build.streamUsage)
			t.Run("GatewayErrorsRedactKey", tc.build.gatewayErrorsRedactKey)
			t.Run("TransportErrorRedactsKey", tc.build.transportErrorRedactsKey)
			t.Run("CancellationBetweenBufferedEvents", tc.build.cancellationBetweenBufferedEvents)
			t.Run("StopWhileServerIsBlocked", tc.build.stopWhileServerIsBlocked)
		})
	}
}

type contractClient func(providers.ClientConfig) (providers.Provider, error)

func (build contractClient) at(t *testing.T, baseURL string) providers.Provider {
	t.Helper()
	client, err := build(providers.ClientConfig{
		APIKey:     "test-key",
		BaseURL:    baseURL,
		MaxRetries: new(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func writeStream(w http.ResponseWriter, chunks ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, chunk := range chunks {
		fmt.Fprintf(w, "data: %s\n\n", chunk)
		w.(http.Flusher).Flush()
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func choiceChunk(delta, finish string) string {
	return fmt.Sprintf(`{"id":"reply","object":"chat.completion.chunk","choices":[{"index":0,"delta":%s,"finish_reason":%q}]}`, delta, finish)
}

func (build contractClient) requestTranslation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected route %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-Project") != "merak" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Error("request headers do not match configuration")
		}
		var got, want any
		wire := json.NewDecoder(r.Body)
		wire.UseNumber()
		if err := wire.Decode(&got); err != nil {
			t.Error(err)
			return
		}
		fixture := json.NewDecoder(strings.NewReader(`{
   "model":"custom","messages":[
    {"role":"system","content":"rules"},{"role":"system","content":"history"},
    {"role":"user","content":"hello"},{"role":"user","content":"[Conversation Summary]\nprevious"},
    {"role":"assistant","content":"checking","tool_calls":[
      {"type":"function","id":"a","function":{"name":"read","arguments":"{\"n\":2}"}},
      {"type":"function","id":"b","function":{"name":"list","arguments":"{}"}}]},
    {"role":"tool","content":"first","tool_call_id":"a"},{"role":"tool","content":"second","tool_call_id":"b"}],
    "tools":[{"type":"function","function":{"name":"read","description":"read file","parameters":{"type":"object","required":["n"],"properties":{"n":{"const":9007199254740993}}}}},
     {"type":"function","function":{"name":"list","description":"list files","parameters":{"type":"object","properties":{}}}},
     {"type":"function","function":{"name":"status","description":"show status","parameters":{"type":"object","properties":{}}}}],
    "max_tokens":12,"temperature":0,"stream":true,"stream_options":{"include_usage":true}
  }`))
		fixture.UseNumber()
		if err := fixture.Decode(&want); err != nil {
			t.Error(err)
			return
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("request body = %#v, want %#v", got, want)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	client, err := build(providers.ClientConfig{
		BaseURL:      server.URL + "/v1///",
		APIKey:       " test-key ",
		DefaultModel: "fallback",
		ExtraHeaders: map[string]string{
			"X-Project": "merak",
		},
		HTTPClient: server.Client(),
		MaxRetries: new(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Stream(t.Context(), providers.Request{
		Model:        " custom ",
		SystemPrompt: "rules",
		MaxTokens:    12,
		Temperature:  new(0.0),
		Messages: []messages.Message{
			{
				Role: messages.RoleSystem,
				Parts: []messages.Part{
					{
						Type: messages.PartText,
						Text: "history",
					},
				},
			},
			messages.NewUserText("hello"),
			messages.NewSummary("previous"),
			{
				Role: messages.RoleAssistant,
				Parts: []messages.Part{
					{
						Type: messages.PartText,
						Text: "checking",
					},
					{
						Type: messages.PartReasoning,
						Text: "private",
					},
					{
						Type: messages.PartToolCall,
						ToolCall: &messages.ToolCall{
							ID:        "a",
							Name:      "read",
							Arguments: json.RawMessage(`{"n":2}`),
						},
					},
					{
						Type: messages.PartToolCall,
						ToolCall: &messages.ToolCall{
							ID:   "b",
							Name: "list",
						},
					},
				},
			},
			messages.NewToolResults(
				messages.ToolResult{
					ToolCallID: "a",
					Content:    "first",
				},
				messages.ToolResult{
					ToolCallID: "b",
					Content:    "second",
				},
			),
		},
		Tools: []providers.ToolSpec{
			{
				Name:        "read",
				Description: "read file",
				Parameters:  json.RawMessage(`{"type":"object","required":["n"],"properties":{"n":{"const":9007199254740993}}}`),
			},
			{
				Name:        "list",
				Description: "list files",
			},
			{
				Name:        "status",
				Description: "show status",
				Parameters:  json.RawMessage(" \t\r\n "),
			},
		},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
}

func (build contractClient) invalidRequest(t *testing.T, prefix string) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("sent invalid request")
	}))
	defer server.Close()
	client := build.at(t, server.URL)
	for _, tc := range []struct {
		name    string
		request providers.Request
		detail  string
	}{
		{
			name: "schema",
			request: providers.Request{
				Model: "m",
				Tools: []providers.ToolSpec{
					{
						Name:       "read",
						Parameters: json.RawMessage("{"),
					},
				},
			},
			detail: "read",
		},
		{
			name: "non-object schema",
			request: providers.Request{
				Model: "m",
				Tools: []providers.ToolSpec{
					{
						Name:       "read",
						Parameters: json.RawMessage("null"),
					},
				},
			},
			detail: "read",
		},
		{
			name: "tool result",
			request: providers.Request{
				Model: "m",
				Messages: []messages.Message{
					messages.NewToolResults(messages.ToolResult{
						ToolCallID: " ",
					}),
				},
			},
			detail: "tool_call_id",
		},
		{
			name: "role",
			request: providers.Request{
				Model: "m",
				Messages: []messages.Message{
					{
						Role: "other",
					},
				},
			},
			detail: "other",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := client.Stream(t.Context(), tc.request, nil)
			if err == nil || !strings.HasPrefix(err.Error(), prefix) || !strings.Contains(err.Error(), tc.detail) {
				t.Errorf("want error with prefix %q mentioning %q, got %v", prefix, tc.detail, err)
			}
		})
	}
}

func (build contractClient) streamedReply(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeStream(w, choiceChunk(`{"reasoning_content":"think","reasoning":"ignored"}`, ""),
			choiceChunk(`{"reasoning":" more","content":"hel"}`, ""),
			choiceChunk(`{"content":"lo"}`, "stop"))
	}))
	defer server.Close()
	client := build.at(t, server.URL)
	for _, silent := range []bool{
		false,
		true,
	} {
		t.Run(fmt.Sprintf("silent=%t", silent), func(t *testing.T) {
			var events []providers.StreamEvent
			var callback providers.StreamFunc
			if !silent {
				callback = func(event providers.StreamEvent) error {
					events = append(events, event)
					return nil
				}
			}
			message, err := client.Stream(t.Context(), providers.Request{
				Model: "m",
			}, callback)
			if err != nil {
				t.Fatal(err)
			}
			id, err := uuid.Parse(strings.TrimPrefix(message.ID, "msg_"))
			if !strings.HasPrefix(message.ID, "msg_") || err != nil || id.Version() != 7 || message.CreatedAt.IsZero() || message.CreatedAt.Location() != time.UTC || message.Role != messages.RoleAssistant {
				t.Errorf("invalid reply metadata: %+v", message)
			}
			parts := []messages.Part{
				{
					Type: messages.PartReasoning,
					Text: "think more",
				},
				{
					Type: messages.PartText,
					Text: "hello",
				},
			}
			if !reflect.DeepEqual(message.Parts, parts) {
				t.Errorf("parts = %+v, want %+v", message.Parts, parts)
			}
			if !silent {
				want := []providers.StreamEvent{
					{
						Type: providers.EventReasoningDelta,
						Text: "think",
					},
					{
						Type: providers.EventReasoningDelta,
						Text: " more",
					},
					{
						Type: providers.EventTextDelta,
						Text: "hel",
					},
					{
						Type: providers.EventTextDelta,
						Text: "lo",
					},
					{
						Type:         providers.EventDone,
						FinishReason: "stop",
					},
				}
				if !reflect.DeepEqual(events, want) {
					t.Errorf("events = %+v, want %+v", events, want)
				}
			}
		})
	}
}

func (build contractClient) interleavedToolCalls(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeStream(w,
			choiceChunk(`{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"read","arguments":"{\"path\":"}},{"index":1,"id":"b","type":"function","function":{"name":"grep","arguments":"{\"q\":"}}]}`, ""),
			choiceChunk(`{"tool_calls":[{"index":1,"function":{"arguments":"\"needle\"}"}},{"index":0,"function":{"arguments":"\"file\"}"}}]}`, ""),
			choiceChunk(`{"tool_calls":[{"index":2,"id":"c","type":"function","function":{"name":"list","arguments":""}}]}`, "tool_calls"))
	}))
	defer server.Close()
	message, err := build.at(t, server.URL).Stream(t.Context(), providers.Request{
		Model: "m",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []messages.ToolCall{
		{
			ID:        "a",
			Name:      "read",
			Arguments: json.RawMessage(`{"path":"file"}`),
		},
		{
			ID:        "b",
			Name:      "grep",
			Arguments: json.RawMessage(`{"q":"needle"}`),
		},
		{
			ID:        "c",
			Name:      "list",
			Arguments: json.RawMessage("{}"),
		},
	}
	if got := message.ToolCalls(); !reflect.DeepEqual(got, want) {
		t.Errorf("tool calls = %+v, want %+v", got, want)
	}
}

func (build contractClient) streamUsage(t *testing.T) {
	for _, withUsage := range []bool{
		true,
		false,
	} {
		t.Run(fmt.Sprintf("reported=%t", withUsage), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				chunks := []string{
					choiceChunk(`{"content":"hi"}`, "stop"),
				}
				if withUsage {
					chunks = append(chunks, `{"id":"reply","choices":[],"usage":{"prompt_tokens":8,"completion_tokens":2,"total_tokens":10}}`)
				}
				writeStream(w, chunks...)
			}))
			defer server.Close()
			counts := messages.Usage{
				InputTokens:  8,
				OutputTokens: 2,
				TotalTokens:  10,
			}
			var events []providers.EventType
			message, err := build.at(t, server.URL).Stream(t.Context(), providers.Request{
				Model: "m",
			}, func(event providers.StreamEvent) error {
				events = append(events, event.Type)
				if event.Type == providers.EventUsage {
					if event.Usage == nil || *event.Usage != counts {
						t.Fatalf("usage event = %+v", event.Usage)
					}
					event.Usage.TotalTokens = 999
				}
				if event.Type == providers.EventDone && event.FinishReason != "stop" {
					t.Errorf("finish reason = %q", event.FinishReason)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			want := []providers.EventType{
				providers.EventTextDelta,
				providers.EventDone,
			}
			if withUsage {
				want = []providers.EventType{
					providers.EventTextDelta,
					providers.EventUsage,
					providers.EventDone,
				}
				if message.Usage == nil || *message.Usage != counts {
					t.Errorf("message usage = %+v", message.Usage)
				}
			} else if message.Usage != nil {
				t.Errorf("unexpected usage %+v", message.Usage)
			}
			if !reflect.DeepEqual(events, want) {
				t.Errorf("events = %v, want %v", events, want)
			}
		})
	}
}

func (build contractClient) gatewayErrorsRedactKey(t *testing.T) {
	for _, status := range []int{
		http.StatusUnauthorized,
		http.StatusTooManyRequests,
	} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				fmt.Fprint(w, `{"error":{"message":"denied test-key","type":"gateway"}}`)
			}))
			defer server.Close()
			_, err := build.at(t, server.URL).Stream(t.Context(), providers.Request{
				Model: "m",
			}, nil)
			if err == nil {
				t.Fatal("expected gateway error")
			}
			if strings.Contains(err.Error(), "test-key") {
				t.Fatal("error leaked API key")
			}
			if !strings.Contains(err.Error(), strconv.Itoa(status)) || !strings.Contains(err.Error(), http.StatusText(status)) {
				t.Error("missing status or gateway diagnostic")
			}
			if calls.Load() != 1 {
				t.Errorf("received %d requests, want one", calls.Load())
			}
		})
	}
}

func (build contractClient) transportErrorRedactsKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/redirect", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	transport := server.Client()
	transport.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		return errors.New("refused redirect for test-key")
	}
	client, err := build(providers.ClientConfig{
		APIKey:     "test-key",
		BaseURL:    server.URL,
		HTTPClient: transport,
		MaxRetries: new(0),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Stream(t.Context(), providers.Request{
		Model: "m",
	}, nil)
	if err == nil || strings.Contains(err.Error(), "test-key") || !strings.Contains(err.Error(), "refused redirect") {
		t.Fatal("missing or unsafe redirect error")
	}
}

func (build contractClient) cancellationBetweenBufferedEvents(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeStream(w, choiceChunk(`{"reasoning_content":"first","content":"second"}`, "stop"))
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var events []providers.EventType
	_, err := build.at(t, server.URL).Stream(ctx, providers.Request{
		Model: "m",
	}, func(event providers.StreamEvent) error {
		events = append(events, event.Type)
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(events, []providers.EventType{
		providers.EventReasoningDelta,
	}) {
		t.Errorf("after cancellation, events = %v, err = %v", events, err)
	}
}

func (build contractClient) stopWhileServerIsBlocked(t *testing.T) {
	for _, abort := range []bool{
		false,
		true,
	} {
		t.Run(fmt.Sprintf("callbackAbort=%t", abort), func(t *testing.T) {
			disconnected := make(chan struct{})
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: %s\n\n", choiceChunk(`{"content":"first"}`, ""))
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					close(disconnected)
				case <-release:
				}
			}))
			defer server.Close()
			defer close(release)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			seen := make(chan providers.StreamEvent, 2)
			result := make(chan error, 1)
			stop := errors.New("reader stopped")
			client := build.at(t, server.URL)
			go func() {
				_, err := client.Stream(ctx, providers.Request{
					Model: "m",
				}, func(event providers.StreamEvent) error {
					seen <- event
					if abort {
						return stop
					}
					return nil
				})
				result <- err
			}()
			select {
			case event := <-seen:
				if event.Type != providers.EventTextDelta || event.Text != "first" {
					t.Fatalf("unexpected callback: %+v", event)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("no callback while stream was open")
			}
			want := stop
			if !abort {
				cancel()
				want = context.Canceled
			}
			select {
			case err := <-result:
				if !errors.Is(err, want) {
					t.Fatalf("got %v, want %v", err, want)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("stream did not return")
			}
			select {
			case <-disconnected:
			case <-time.After(3 * time.Second):
				t.Fatal("server did not see disconnect")
			}
			if len(seen) != 0 {
				t.Fatal("received further callbacks")
			}
		})
	}
}
