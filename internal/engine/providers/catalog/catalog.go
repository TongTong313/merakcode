package catalog

import (
	"github.com/TongTong313/merakcode/internal/engine/providers"
	"github.com/TongTong313/merakcode/internal/engine/providers/openai"
)

// NewRegistry creates a providers.Registry preloaded with MerakCode's built-in protocols and presets.
func NewRegistry() (*providers.Registry, error) {
	registry := providers.NewRegistry()
	if err := registry.RegisterProtocol(providers.ProtocolOpenAI, buildOpenAIClient); err != nil {
		return nil, err
	}
	if err := registry.RegisterPreset(providers.Preset{
		ID:                     "openai",
		Name:                   "OpenAI",
		Protocol:               providers.ProtocolOpenAI,
		BuiltIn:                true,
		BaseURL:                "https://api.openai.com/v1",
		DefaultModel:           "gpt-6.2-sol",
		APIKeyEnv:              "OPENAI_API_KEY",
		UseMaxCompletionTokens: true,
	}); err != nil {
		return nil, err
	}
	return registry, nil
}

func buildOpenAIClient(config providers.ResolvedConfig) (providers.Provider, error) {
	client, err := openai.NewClient(openai.Config{
		APIKey:                 config.APIKey,
		BaseURL:                config.BaseURL,
		DefaultModel:           config.DefaultModel,
		ExtraHeaders:           config.ExtraHeaders,
		AllowEmptyAPIKey:       config.AllowEmptyAPIKey,
		DisableIncludeUsage:    config.DisableIncludeUsage,
		UseMaxCompletionTokens: config.UseMaxCompletionTokens,
		HTTPClient:             config.HTTPClient,
		MaxRetries:             config.MaxRetries,
	})
	if err != nil {
		return nil, err
	}
	return client, nil
}
