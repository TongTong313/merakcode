package providers

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// Protocol identifies a registered provider protocol implementation.
type Protocol string

const (
	ProtocolOpenAI           Protocol = "openai"
	ProtocolBailian          Protocol = "bailian"
	ProtocolSiliconFlow      Protocol = "siliconflow"
	ProtocolDeepSeek         Protocol = "deepseek"
	ProtocolOpenAICompatible Protocol = "openai-compatible"
)

var (
	// ErrProviderNotFound indicates that the requested preset ID is unregistered.
	ErrProviderNotFound = errors.New("providers: provider not found")
	// ErrProtocolNotFound indicates that a preset references an unregistered protocol.
	ErrProtocolNotFound = errors.New("providers: protocol not found")
)

// Preset describes a built-in or user-defined provider template without runtime credentials.
type Preset struct {
	ID                     string            `json:"id"`
	Name                   string            `json:"name"`
	Protocol               Protocol          `json:"protocol"`
	BuiltIn                bool              `json:"built_in,omitempty"` // True for presets shipped by the catalog
	BaseURL                string            `json:"base_url,omitempty"` // Build requires a URL from either the preset or the caller
	DefaultModel           string            `json:"default_model,omitempty"`
	APIKeyEnv              string            `json:"api_key_env,omitempty"` // Environment variable name for the caller to resolve
	ExtraHeaders           map[string]string `json:"extra_headers,omitempty"`
	AllowEmptyAPIKey       bool              `json:"allow_empty_api_key,omitempty"`
	DisableIncludeUsage    bool              `json:"disable_include_usage,omitempty"`
	UseMaxCompletionTokens bool              `json:"use_max_completion_tokens,omitempty"`
}

// ClientConfig holds runtime credentials and optional overrides applied on top of a Preset.
type ClientConfig struct {
	APIKey       string
	BaseURL      string            // Overrides Preset.BaseURL when non-empty
	DefaultModel string            // Overrides Preset.DefaultModel when non-empty
	ExtraHeaders map[string]string // Override preset headers by case-insensitive HTTP name
	HTTPClient   *http.Client
	MaxRetries   *int // nil uses SDK default; pointer to 0 disables retries
}

// ResolvedConfig carries merged Preset defaults and ClientConfig overrides passed to a BuildFunc.
type ResolvedConfig struct {
	APIKey                 string
	BaseURL                string
	DefaultModel           string
	ExtraHeaders           map[string]string
	AllowEmptyAPIKey       bool
	DisableIncludeUsage    bool
	UseMaxCompletionTokens bool
	HTTPClient             *http.Client
	MaxRetries             *int
}

// BuildFunc constructs a Provider client from a ResolvedConfig.
type BuildFunc func(config ResolvedConfig) (Provider, error)

// Pool stores provider protocol builders and built-in or user-added provider presets.
type Pool struct {
	mu       sync.RWMutex
	builders map[Protocol]BuildFunc
	presets  map[string]Preset
}

// NewPool creates an empty, concurrency-safe provider pool.
func NewPool() *Pool {
	return &Pool{
		builders: make(map[Protocol]BuildFunc),
		presets:  make(map[string]Preset),
	}
}

// RegisterProtocol associates protocol with a provider client builder, rejecting blank names, nil builders, or duplicates.
func (p *Pool) RegisterProtocol(protocol Protocol, build BuildFunc) error {
	name := Protocol(strings.TrimSpace(string(protocol)))
	if name == "" {
		return errors.New("providers: protocol must not be empty")
	}
	if build == nil {
		return fmt.Errorf("providers: build function for %q must not be nil", name)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, exists := p.builders[name]; exists {
		return fmt.Errorf("providers: duplicate protocol %q", name)
	}
	p.builders[name] = build
	return nil
}

// RegisterPreset validates the preset and stores its own copy with canonical HTTP header names.
func (p *Pool) RegisterPreset(preset Preset) error {
	preset.ID = strings.TrimSpace(preset.ID)
	preset.Name = strings.TrimSpace(preset.Name)
	preset.Protocol = Protocol(strings.TrimSpace(string(preset.Protocol)))
	preset.BaseURL = strings.TrimSpace(preset.BaseURL)
	preset.DefaultModel = strings.TrimSpace(preset.DefaultModel)
	preset.APIKeyEnv = strings.TrimSpace(preset.APIKeyEnv)
	if preset.ID == "" {
		return errors.New("providers: preset id must not be empty")
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.builders[preset.Protocol]; !ok {
		return fmt.Errorf("%w: %q", ErrProtocolNotFound, preset.Protocol)
	}
	if _, exists := p.presets[preset.ID]; exists {
		return fmt.Errorf("providers: duplicate provider %q", preset.ID)
	}
	headers, err := normalizeHeaders(preset.ExtraHeaders)
	if err != nil {
		return fmt.Errorf("providers: preset %q: %w", preset.ID, err)
	}
	preset.ExtraHeaders = headers
	p.presets[preset.ID] = preset
	return nil
}

// Get returns a cloned Preset for providerID, or ErrProviderNotFound if missing.
func (p *Pool) Get(providerID string) (Preset, error) {
	id := strings.TrimSpace(providerID)
	p.mu.RLock()
	defer p.mu.RUnlock()
	preset, ok := p.presets[id]
	if !ok {
		return Preset{}, fmt.Errorf("%w: %q", ErrProviderNotFound, id)
	}
	return clonePreset(preset), nil
}

// List returns cloned presets sorted by ID.
func (p *Pool) List() []Preset {
	p.mu.RLock()
	list := make([]Preset, 0, len(p.presets))
	for _, preset := range p.presets {
		list = append(list, clonePreset(preset))
	}
	p.mu.RUnlock()
	slices.SortFunc(list, func(left, right Preset) int {
		return cmp.Compare(left.ID, right.ID)
	})
	return list
}

// Build merges Preset defaults with config overrides and invokes the matching BuildFunc.
func (p *Pool) Build(providerID string, config ClientConfig) (Provider, error) {
	id := strings.TrimSpace(providerID)
	// Registered presets are immutable. Release the lock before invoking the builder.
	p.mu.RLock()
	preset, ok := p.presets[id]
	build := p.builders[preset.Protocol]
	p.mu.RUnlock()

	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrProviderNotFound, id)
	}

	baseURL := cmp.Or(strings.TrimSpace(config.BaseURL), preset.BaseURL)
	if baseURL == "" {
		return nil, fmt.Errorf("providers: base url is required for %q", preset.ID)
	}

	headers, err := mergeHeaders(preset.ExtraHeaders, config.ExtraHeaders)
	if err != nil {
		return nil, fmt.Errorf("providers: runtime config for %q: %w", id, err)
	}
	resolved := ResolvedConfig{
		APIKey:                 config.APIKey,
		BaseURL:                baseURL,
		DefaultModel:           cmp.Or(strings.TrimSpace(config.DefaultModel), preset.DefaultModel),
		ExtraHeaders:           headers,
		AllowEmptyAPIKey:       preset.AllowEmptyAPIKey,
		DisableIncludeUsage:    preset.DisableIncludeUsage,
		UseMaxCompletionTokens: preset.UseMaxCompletionTokens,
		HTTPClient:             config.HTTPClient,
		MaxRetries:             config.MaxRetries,
	}
	return build(resolved)
}

func clonePreset(preset Preset) Preset {
	preset.ExtraHeaders = maps.Clone(preset.ExtraHeaders)
	return preset
}

func normalizeHeaders(headers map[string]string) (map[string]string, error) {
	if len(headers) == 0 {
		return nil, nil
	}
	normalized := make(map[string]string, len(headers))
	for name, value := range headers {
		key := http.CanonicalHeaderKey(name)
		if previous, exists := normalized[key]; exists && previous != value {
			return nil, fmt.Errorf("conflicting values for header %q", key)
		}
		normalized[key] = value
	}
	return normalized, nil
}

// Preset header names are already canonical from registration.
func mergeHeaders(preset, runtime map[string]string) (map[string]string, error) {
	if len(runtime) == 0 {
		return maps.Clone(preset), nil
	}
	merged, err := normalizeHeaders(runtime)
	if err != nil {
		return nil, err
	}
	for name, value := range preset {
		if _, overridden := merged[name]; !overridden {
			merged[name] = value
		}
	}
	return merged, nil
}
