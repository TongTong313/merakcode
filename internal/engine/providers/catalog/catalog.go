package catalog

import (
	"github.com/TongTong313/merakcode/internal/engine/providers"
	"github.com/TongTong313/merakcode/internal/engine/providers/bailian"
	"github.com/TongTong313/merakcode/internal/engine/providers/deepseek"
	"github.com/TongTong313/merakcode/internal/engine/providers/openai"
	"github.com/TongTong313/merakcode/internal/engine/providers/openaicompatible"
	"github.com/TongTong313/merakcode/internal/engine/providers/siliconflow"
)

// NewPool creates a providers.Pool preloaded with MerakCode's built-in protocols and presets.
func NewPool() (*providers.Pool, error) {
	pool := providers.NewPool()
	entries := []struct {
		protocol providers.Protocol
		build    providers.BuildFunc
	}{
		{
			protocol: providers.ProtocolOpenAI,
			build:    buildOpenAIClient,
		},
		{
			protocol: providers.ProtocolBailian,
			build:    buildBailianClient,
		},
		{
			protocol: providers.ProtocolSiliconFlow,
			build:    buildSiliconFlowClient,
		},
		{
			protocol: providers.ProtocolDeepSeek,
			build:    buildDeepSeekClient,
		},
		{
			protocol: providers.ProtocolOpenAICompatible,
			build:    buildOpenAICompatibleClient,
		},
	}
	for _, entry := range entries {
		if err := pool.RegisterProtocol(entry.protocol, entry.build); err != nil {
			return nil, err
		}
	}
	for _, preset := range defaultPresets() {
		if err := pool.RegisterPreset(preset); err != nil {
			return nil, err
		}
	}
	return pool, nil
}

func defaultPresets() []providers.Preset {
	return []providers.Preset{
		{
			ID:                     "openai",
			Name:                   "OpenAI",
			Protocol:               providers.ProtocolOpenAI,
			BuiltIn:                true,
			BaseURL:                openai.DefaultBaseURL,
			DefaultModel:           openai.DefaultModel,
			APIKeyEnv:              openai.DefaultAPIKeyEnv,
			UseMaxCompletionTokens: true,
		},
		{
			ID:           "bailian",
			Name:         "Alibaba Bailian",
			Protocol:     providers.ProtocolBailian,
			BuiltIn:      true,
			BaseURL:      bailian.DefaultBaseURL,
			DefaultModel: bailian.DefaultModel,
			APIKeyEnv:    bailian.DefaultAPIKeyEnv,
		},
		{
			ID:           "siliconflow",
			Name:         "SiliconFlow",
			Protocol:     providers.ProtocolSiliconFlow,
			BuiltIn:      true,
			BaseURL:      siliconflow.DefaultBaseURL,
			DefaultModel: siliconflow.DefaultModel,
			APIKeyEnv:    siliconflow.DefaultAPIKeyEnv,
		},
		{
			ID:           "deepseek",
			Name:         "DeepSeek",
			Protocol:     providers.ProtocolDeepSeek,
			BuiltIn:      true,
			BaseURL:      deepseek.DefaultBaseURL,
			DefaultModel: deepseek.DefaultModel,
			APIKeyEnv:    deepseek.DefaultAPIKeyEnv,
		},
	}
}

func buildOpenAIClient(config providers.ResolvedConfig) (providers.Provider, error) {
	client, err := openai.NewClient(openai.Config{
		APIKey:                 config.APIKey,
		BaseURL:                config.BaseURL,
		DefaultModel:           config.DefaultModel,
		ExtraHeaders:           config.ExtraHeaders,
		UseMaxCompletionTokens: config.UseMaxCompletionTokens,
		HTTPClient:             config.HTTPClient,
		MaxRetries:             config.MaxRetries,
	})
	if err != nil {
		return nil, err
	}
	return client, nil
}

func buildBailianClient(config providers.ResolvedConfig) (providers.Provider, error) {
	client, err := bailian.NewClient(bailian.Config{
		APIKey:       config.APIKey,
		BaseURL:      config.BaseURL,
		DefaultModel: config.DefaultModel,
		ExtraHeaders: config.ExtraHeaders,
		HTTPClient:   config.HTTPClient,
		MaxRetries:   config.MaxRetries,
	})
	if err != nil {
		return nil, err
	}
	return client, nil
}

func buildSiliconFlowClient(config providers.ResolvedConfig) (providers.Provider, error) {
	client, err := siliconflow.NewClient(siliconflow.Config{
		APIKey:       config.APIKey,
		BaseURL:      config.BaseURL,
		DefaultModel: config.DefaultModel,
		ExtraHeaders: config.ExtraHeaders,
		HTTPClient:   config.HTTPClient,
		MaxRetries:   config.MaxRetries,
	})
	if err != nil {
		return nil, err
	}
	return client, nil
}

func buildDeepSeekClient(config providers.ResolvedConfig) (providers.Provider, error) {
	client, err := deepseek.NewClient(deepseek.Config{
		APIKey:       config.APIKey,
		BaseURL:      config.BaseURL,
		DefaultModel: config.DefaultModel,
		ExtraHeaders: config.ExtraHeaders,
		HTTPClient:   config.HTTPClient,
		MaxRetries:   config.MaxRetries,
	})
	if err != nil {
		return nil, err
	}
	return client, nil
}

func buildOpenAICompatibleClient(config providers.ResolvedConfig) (providers.Provider, error) {
	client, err := openaicompatible.NewClient(openaicompatible.Config{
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
