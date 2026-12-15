package llm

import "strings"

// AuthStyle describes how a model provider expects the API key to be sent on requests.
type AuthStyle string

const (
	// AuthBearer sends the API key in the "Authorization: Bearer <key>" header.
	AuthBearer AuthStyle = "bearer"
)

// ProviderPreset pre-fills the base URL and auth style for a common OpenAI-compatible provider so
// callers only need to supply a model and an API key reference.
type ProviderPreset struct {
	// Name identifies the preset, such as "openai".
	Name string
	// BaseURL is the provider's OpenAI-compatible API root.
	BaseURL string
	// AuthStyle is how the provider expects the API key to be sent.
	AuthStyle AuthStyle
}

// OpenAIPreset configures the OpenAI API with its standard base URL and bearer token auth.
var OpenAIPreset = ProviderPreset{
	Name:      "openai",
	BaseURL:   "https://api.openai.com/v1",
	AuthStyle: AuthBearer,
}

// OpenRouterPreset configures the OpenRouter API with its standard base URL and bearer token auth.
var OpenRouterPreset = ProviderPreset{
	Name:      "openrouter",
	BaseURL:   "https://openrouter.ai/api/v1",
	AuthStyle: AuthBearer,
}

// Preset returns the built-in provider preset with the given name (case-insensitive).
func Preset(name string) (ProviderPreset, bool) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case OpenAIPreset.Name:
		return OpenAIPreset, true
	case OpenRouterPreset.Name:
		return OpenRouterPreset, true
	default:
		return ProviderPreset{}, false
	}
}

// Config builds a validated ProviderConfig from preset using the given model and API key
// reference. Selecting a preset still requires a valid secret reference for the household's own
// API key; otherwise Config returns an error wrapping ErrInvalidProviderConfig.
func (preset ProviderPreset) Config(model string, apiKey SecretRef) (ProviderConfig, error) {
	config := ProviderConfig{
		BaseURL: preset.BaseURL,
		Model:   model,
		APIKey:  apiKey,
	}
	if err := config.Validate(); err != nil {
		return ProviderConfig{}, err
	}
	return config, nil
}
