package providers_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/TongTong313/merakcode/internal/engine/messages"
	"github.com/TongTong313/merakcode/internal/engine/providers"
)

type echoProvider struct{}

func (echoProvider) Stream(_ context.Context, request providers.Request, _ providers.StreamFunc) (messages.Message, error) {
	return request.Messages[0], nil
}

func buildEcho(providers.ResolvedConfig) (providers.Provider, error) {
	return echoProvider{}, nil
}

func TestRegisteredProvider(t *testing.T) {
	pool := providers.NewPool()
	if err := pool.RegisterProtocol("echo", buildEcho); err != nil {
		t.Fatal(err)
	}
	preset := providers.Preset{
		ID:       "local",
		Protocol: "echo",
		BaseURL:  "http://localhost",
	}
	if err := pool.RegisterPreset(preset); err != nil {
		t.Fatal(err)
	}
	got, err := pool.Get("local")
	if err != nil || !reflect.DeepEqual(got, preset) {
		t.Fatalf("Get(local) = %+v, %v", got, err)
	}
	client, err := pool.Build("local", providers.ClientConfig{})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := client.Stream(t.Context(), providers.Request{
		Messages: []messages.Message{
			messages.NewUserText("hello"),
		},
	}, nil)
	if err != nil || reply.TextContent() != "hello" {
		t.Fatalf("Stream() = %q, %v", reply.TextContent(), err)
	}
}

func TestPoolValidation(t *testing.T) {
	pool := providers.NewPool()
	if err := pool.RegisterProtocol(" echo ", buildEcho); err != nil {
		t.Fatal(err)
	}
	want := providers.Preset{
		ID:           "local",
		Name:         "Local",
		Protocol:     "echo",
		BaseURL:      "http://localhost",
		DefaultModel: "model",
		APIKeyEnv:    "LOCAL_KEY",
	}
	if err := pool.RegisterPreset(providers.Preset{
		ID:           " local ",
		Name:         " Local ",
		Protocol:     " echo ",
		BaseURL:      " http://localhost ",
		DefaultModel: " model ",
		APIKeyEnv:    " LOCAL_KEY ",
	}); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		name   string
		run    func() error
		target error
	}{
		{
			name: "blank protocol",
			run: func() error {
				return pool.RegisterProtocol("  ", buildEcho)
			},
			target: nil,
		},
		{
			name: "nil builder",
			run: func() error {
				return pool.RegisterProtocol("other", nil)
			},
			target: nil,
		},
		{
			name: "duplicate protocol",
			run: func() error {
				return pool.RegisterProtocol("echo", buildEcho)
			},
			target: nil,
		},
		{
			name: "blank ID",
			run: func() error {
				return pool.RegisterPreset(providers.Preset{
					ID:       "  ",
					Protocol: "echo",
				})
			},
			target: nil,
		},
		{
			name: "duplicate ID",
			run: func() error {
				return pool.RegisterPreset(want)
			},
			target: nil,
		},
		{
			name: "unknown protocol",
			run: func() error {
				return pool.RegisterPreset(providers.Preset{
					ID:       "other",
					Protocol: "missing",
				})
			},
			target: providers.ErrProtocolNotFound,
		},
		{
			name: "get unknown ID",
			run: func() error {
				_, err := pool.Get("other")
				return err
			},
			target: providers.ErrProviderNotFound,
		},
		{
			name: "build unknown ID",
			run: func() error {
				_, err := pool.Build("other", providers.ClientConfig{})
				return err
			},
			target: providers.ErrProviderNotFound,
		},
	} {
		t.Run(check.name, func(t *testing.T) {
			err := check.run()
			if err == nil || (check.target != nil && !errors.Is(err, check.target)) {
				t.Fatalf("expected rejection (target %v), got %v", check.target, err)
			}
		})
	}
	got, err := pool.Get(" local ")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Get returned %+v, %v; want %+v", got, err, want)
	}
	if _, err := pool.Build(" local ", providers.ClientConfig{}); err != nil {
		t.Fatal(err)
	}
}

func TestListAndGetReturnIndependentPresets(t *testing.T) {
	pool := providers.NewPool()
	if err := pool.RegisterProtocol("echo", buildEcho); err != nil {
		t.Fatal(err)
	}
	headers := map[string]string{
		"X-Route": "original",
	}
	for _, id := range []string{
		"z",
		"a",
		"m",
	} {
		if err := pool.RegisterPreset(providers.Preset{
			ID:           id,
			Protocol:     "echo",
			ExtraHeaders: headers,
		}); err != nil {
			t.Fatal(err)
		}
	}
	headers["X-Route"] = "changed after registration"
	list := pool.List()
	var ids []string
	for _, preset := range list {
		ids = append(ids, preset.ID)
		if got := preset.ExtraHeaders["X-Route"]; got != "original" {
			t.Fatalf("%s header = %q after input changed", preset.ID, got)
		}
		preset.ExtraHeaders["X-Route"] = "changed via List"
	}
	if !reflect.DeepEqual(ids, []string{
		"a",
		"m",
		"z",
	}) {
		t.Fatalf("List IDs = %v", ids)
	}
	for _, id := range ids {
		preset, err := pool.Get(id)
		if err != nil || preset.ExtraHeaders["X-Route"] != "original" {
			t.Fatalf("Get(%q) = %+v, %v", id, preset, err)
		}
		preset.ExtraHeaders["X-Route"] = "changed via Get"
	}
	for _, preset := range pool.List() {
		if got := preset.ExtraHeaders["X-Route"]; got != "original" {
			t.Fatalf("%s header = %q after Get", preset.ID, got)
		}
	}
}

func TestRegisterPresetValidatesHeaderNames(t *testing.T) {
	pool := providers.NewPool()
	if err := pool.RegisterProtocol("echo", buildEcho); err != nil {
		t.Fatal(err)
	}
	preset := providers.Preset{
		ID:       "local",
		Protocol: "echo",
		ExtraHeaders: map[string]string{
			"X-Route": "first-value",
			"x-route": "second-value",
		},
	}
	err := pool.RegisterPreset(preset)
	checkHeaderConflict(t, err, "preset")
	if _, err := pool.Get("local"); !errors.Is(err, providers.ErrProviderNotFound) {
		t.Fatal("a conflicting preset was registered")
	}
	preset.ExtraHeaders["X-Route"] = "second-value"
	if err := pool.RegisterPreset(preset); err != nil {
		t.Fatal(err)
	}
	got, err := pool.Get("local")
	if err != nil || !reflect.DeepEqual(got.ExtraHeaders, map[string]string{
		"X-Route": "second-value",
	}) {
		t.Fatal("identical preset headers should resolve to one entry")
	}
}

func checkHeaderConflict(t *testing.T, err error, layer string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected a header conflict")
	}
	message := strings.ToLower(err.Error())
	if !strings.Contains(message, layer) || !strings.Contains(message, "x-route") || !strings.Contains(message, "conflict") {
		t.Error("error should identify the layer and the conflicting header")
	}
	if strings.Contains(message, "first-value") || strings.Contains(message, "second-value") {
		t.Error("error included a header value")
	}
}

func TestBuildResolvesConfig(t *testing.T) {
	pool := providers.NewPool()
	var resolved providers.ResolvedConfig
	build := func(config providers.ResolvedConfig) (providers.Provider, error) {
		resolved = config
		return echoProvider{}, nil
	}
	if err := pool.RegisterProtocol("echo", build); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LOCAL_KEY", "from-env")
	preset := providers.Preset{
		ID:           "local",
		Protocol:     "echo",
		BaseURL:      "http://localhost",
		DefaultModel: "original",
		APIKeyEnv:    "LOCAL_KEY",
		ExtraHeaders: map[string]string{
			"X-Preset": "keep",
			"X-Shared": "preset",
		},
		AllowEmptyAPIKey:       true,
		DisableIncludeUsage:    true,
		UseMaxCompletionTokens: true,
	}
	if err := pool.RegisterPreset(preset); err != nil {
		t.Fatal(err)
	}
	retries := 0
	config := providers.ClientConfig{
		APIKey:       "explicit",
		BaseURL:      " http://override ",
		DefaultModel: " override ",
		ExtraHeaders: map[string]string{
			"x-shared": "runtime",
			"X-Extra":  "new",
			"X-EXTRA":  "new",
		},
		HTTPClient: &http.Client{},
		MaxRetries: &retries,
	}
	if _, err := pool.Build("local", config); err != nil {
		t.Fatal(err)
	}
	want := providers.ResolvedConfig{
		APIKey:       "explicit",
		BaseURL:      "http://override",
		DefaultModel: "override",
		ExtraHeaders: map[string]string{
			"X-Preset": "keep",
			"X-Shared": "runtime",
			"X-Extra":  "new",
		},
		AllowEmptyAPIKey:       true,
		DisableIncludeUsage:    true,
		UseMaxCompletionTokens: true,
		HTTPClient:             config.HTTPClient,
		MaxRetries:             &retries,
	}
	if !reflect.DeepEqual(resolved, want) {
		t.Fatal("builder did not receive merged configuration")
	}
	resolved.ExtraHeaders["X-Shared"] = "changed by builder"
	if config.ExtraHeaders["x-shared"] != "runtime" {
		t.Fatal("builder modified caller's headers")
	}
	if _, err := pool.Build("local", providers.ClientConfig{
		BaseURL:      " ",
		DefaultModel: " ",
	}); err != nil {
		t.Fatal(err)
	}
	if resolved.BaseURL != "http://localhost" || resolved.DefaultModel != "original" || resolved.APIKey != "" ||
		!reflect.DeepEqual(resolved.ExtraHeaders, preset.ExtraHeaders) {
		t.Fatal("building with blank overrides did not preserve the preset defaults")
	}
}

func TestBuildRejectsConflictingRuntimeHeaders(t *testing.T) {
	pool := providers.NewPool()
	if err := pool.RegisterProtocol("echo", func(providers.ResolvedConfig) (providers.Provider, error) {
		t.Error("builder called with conflicting runtime headers")
		return echoProvider{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := pool.RegisterPreset(providers.Preset{
		ID:       "local",
		Protocol: "echo",
		BaseURL:  "http://localhost",
	}); err != nil {
		t.Fatal(err)
	}
	client, err := pool.Build("local", providers.ClientConfig{
		ExtraHeaders: map[string]string{
			"X-Route": "first-value",
			"x-route": "second-value",
		},
	})
	checkHeaderConflict(t, err, "runtime")
	if client != nil {
		t.Fatal("Build returned a client for conflicting runtime headers")
	}
}

func TestBuildRequiresBaseURLBeforeCallingBuilder(t *testing.T) {
	pool := providers.NewPool()
	calls := 0
	if err := pool.RegisterProtocol("echo", func(config providers.ResolvedConfig) (providers.Provider, error) {
		calls++
		if config.ExtraHeaders != nil {
			t.Error("expected nil headers without defaults or overrides")
		}
		return echoProvider{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := pool.RegisterPreset(providers.Preset{
		ID:       "local",
		Protocol: "echo",
	}); err != nil {
		t.Fatal(err)
	}
	if client, err := pool.Build("local", providers.ClientConfig{
		BaseURL: "  ",
	}); err == nil || client != nil || calls != 0 {
		t.Fatalf("Build with blank URL returned %v, %v; builder called %d times", client, err, calls)
	}
	if _, err := pool.Build("local", providers.ClientConfig{
		BaseURL: "http://localhost",
	}); err != nil || calls != 1 {
		t.Fatalf("Build with runtime URL returned %v; builder called %d times", err, calls)
	}
}

func TestBuilderCanUsePool(t *testing.T) {
	pool := providers.NewPool()
	build := func(providers.ResolvedConfig) (providers.Provider, error) {
		preset, err := pool.Get("local")
		if err != nil {
			return nil, err
		}
		// Registering also needs the write lock, so a shared lock around Build would deadlock.
		preset.ID = "copy"
		return echoProvider{}, pool.RegisterPreset(preset)
	}
	if err := pool.RegisterProtocol("echo", build); err != nil {
		t.Fatal(err)
	}
	if err := pool.RegisterPreset(providers.Preset{
		ID:       "local",
		Protocol: "echo",
		BaseURL:  "http://localhost",
	}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := pool.Build("local", providers.ClientConfig{})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("builder blocked while accessing its own pool")
	}
}
