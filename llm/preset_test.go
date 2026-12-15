package llm_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/griffdawg123/meal-planner/llm"
)

func TestOpenAIPreset(t *testing.T) {
	if llm.OpenAIPreset.Name != "openai" {
		t.Errorf("name: got %q, want %q", llm.OpenAIPreset.Name, "openai")
	}
	if llm.OpenAIPreset.BaseURL != "https://api.openai.com/v1" {
		t.Errorf("base URL: got %q, want %q", llm.OpenAIPreset.BaseURL, "https://api.openai.com/v1")
	}
	if llm.OpenAIPreset.AuthStyle != llm.AuthBearer {
		t.Errorf("auth style: got %q, want %q", llm.OpenAIPreset.AuthStyle, llm.AuthBearer)
	}
}

func TestOpenRouterPreset(t *testing.T) {
	if llm.OpenRouterPreset.Name != "openrouter" {
		t.Errorf("name: got %q, want %q", llm.OpenRouterPreset.Name, "openrouter")
	}
	if llm.OpenRouterPreset.BaseURL != "https://openrouter.ai/api/v1" {
		t.Errorf("base URL: got %q, want %q", llm.OpenRouterPreset.BaseURL, "https://openrouter.ai/api/v1")
	}
	if llm.OpenRouterPreset.AuthStyle != llm.AuthBearer {
		t.Errorf("auth style: got %q, want %q", llm.OpenRouterPreset.AuthStyle, llm.AuthBearer)
	}
}

func TestAnthropicPreset(t *testing.T) {
	if llm.AnthropicPreset.Name != "anthropic" {
		t.Errorf("name: got %q, want %q", llm.AnthropicPreset.Name, "anthropic")
	}
	if llm.AnthropicPreset.BaseURL != "https://api.anthropic.com/v1" {
		t.Errorf("base URL: got %q, want %q", llm.AnthropicPreset.BaseURL, "https://api.anthropic.com/v1")
	}
	if llm.AnthropicPreset.AuthStyle != llm.AuthAnthropicKey {
		t.Errorf("auth style: got %q, want %q", llm.AnthropicPreset.AuthStyle, llm.AuthAnthropicKey)
	}
}

func TestPresetLookup(t *testing.T) {
	for _, name := range []string{"openai", "OpenAI", " OPENAI "} {
		got, ok := llm.Preset(name)
		if !ok || got != llm.OpenAIPreset {
			t.Errorf("Preset(%q): got %+v, %v; want %+v, true", name, got, ok, llm.OpenAIPreset)
		}
	}

	for _, name := range []string{"openrouter", "OpenRouter", " OPENROUTER "} {
		got, ok := llm.Preset(name)
		if !ok || got != llm.OpenRouterPreset {
			t.Errorf("Preset(%q): got %+v, %v; want %+v, true", name, got, ok, llm.OpenRouterPreset)
		}
	}

	for _, name := range []string{"anthropic", "Anthropic", " ANTHROPIC "} {
		got, ok := llm.Preset(name)
		if !ok || got != llm.AnthropicPreset {
			t.Errorf("Preset(%q): got %+v, %v; want %+v, true", name, got, ok, llm.AnthropicPreset)
		}
	}

	for _, name := range []string{"", " ", "unknown"} {
		if got, ok := llm.Preset(name); ok {
			t.Errorf("Preset(%q): got %+v, true; want false", name, got)
		}
	}
}

func TestOpenAIPresetConfig(t *testing.T) {
	t.Run("pre-fills base URL and builds a valid ProviderConfig", func(t *testing.T) {
		got, err := llm.OpenAIPreset.Config("gpt-4o-mini", "env:OPENAI_API_KEY")
		want := llm.ProviderConfig{
			Provider: "openai",
			BaseURL:  "https://api.openai.com/v1",
			Model:    "gpt-4o-mini",
			APIKey:   "env:OPENAI_API_KEY",
		}
		if err != nil || got != want {
			t.Fatalf("Config: got %+v, %v; want %+v", got, err, want)
		}
	})

	t.Run("accepts a file secret reference", func(t *testing.T) {
		got, err := llm.OpenAIPreset.Config("gpt-4o-mini", "file:/run/secrets/openai-key")
		want := llm.ProviderConfig{
			Provider: "openai",
			BaseURL:  "https://api.openai.com/v1",
			Model:    "gpt-4o-mini",
			APIKey:   "file:/run/secrets/openai-key",
		}
		if err != nil || got != want {
			t.Fatalf("Config: got %+v, %v; want %+v", got, err, want)
		}
	})

	invalid := []struct {
		name   string
		model  string
		apiKey llm.SecretRef
	}{
		{"missing API key", "gpt-4o-mini", ""},
		{"raw API key instead of secret reference", "gpt-4o-mini", "sk-secret"},
		{"blank model", " ", "env:OPENAI_API_KEY"},
		{"untrimmed model", "gpt-4o-mini ", "env:OPENAI_API_KEY"},
	}
	for _, test := range invalid {
		t.Run("rejects "+test.name, func(t *testing.T) {
			_, err := llm.OpenAIPreset.Config(test.model, test.apiKey)
			if !errors.Is(err, llm.ErrInvalidProviderConfig) {
				t.Fatalf("Config: got error %v, want %v", err, llm.ErrInvalidProviderConfig)
			}
			if strings.Contains(err.Error(), "sk-secret") {
				t.Errorf("error reveals the secret: %v", err)
			}
		})
	}
}

func TestOpenRouterPresetConfig(t *testing.T) {
	t.Run("pre-fills base URL and builds a valid ProviderConfig", func(t *testing.T) {
		got, err := llm.OpenRouterPreset.Config("openai/gpt-4o-mini", "env:OPENROUTER_API_KEY")
		want := llm.ProviderConfig{
			Provider: "openrouter",
			BaseURL:  "https://openrouter.ai/api/v1",
			Model:    "openai/gpt-4o-mini",
			APIKey:   "env:OPENROUTER_API_KEY",
		}
		if err != nil || got != want {
			t.Fatalf("Config: got %+v, %v; want %+v", got, err, want)
		}
	})

	t.Run("accepts a file secret reference", func(t *testing.T) {
		got, err := llm.OpenRouterPreset.Config("anthropic/claude-3.5-sonnet", "file:/run/secrets/openrouter-key")
		want := llm.ProviderConfig{
			Provider: "openrouter",
			BaseURL:  "https://openrouter.ai/api/v1",
			Model:    "anthropic/claude-3.5-sonnet",
			APIKey:   "file:/run/secrets/openrouter-key",
		}
		if err != nil || got != want {
			t.Fatalf("Config: got %+v, %v; want %+v", got, err, want)
		}
	})

	invalid := []struct {
		name   string
		model  string
		apiKey llm.SecretRef
	}{
		{"missing API key", "openai/gpt-4o-mini", ""},
		{"raw API key instead of secret reference", "openai/gpt-4o-mini", "sk-or-secret"},
		{"blank model", " ", "env:OPENROUTER_API_KEY"},
		{"untrimmed model", "openai/gpt-4o-mini ", "env:OPENROUTER_API_KEY"},
	}
	for _, test := range invalid {
		t.Run("rejects "+test.name, func(t *testing.T) {
			_, err := llm.OpenRouterPreset.Config(test.model, test.apiKey)
			if !errors.Is(err, llm.ErrInvalidProviderConfig) {
				t.Fatalf("Config: got error %v, want %v", err, llm.ErrInvalidProviderConfig)
			}
			if strings.Contains(err.Error(), "sk-or-secret") {
				t.Errorf("error reveals the secret: %v", err)
			}
		})
	}
}

func TestAnthropicPresetConfig(t *testing.T) {
	t.Run("pre-fills base URL and builds a valid ProviderConfig", func(t *testing.T) {
		got, err := llm.AnthropicPreset.Config("claude-sonnet-4-20250514", "env:ANTHROPIC_API_KEY")
		want := llm.ProviderConfig{
			Provider: "anthropic",
			BaseURL:  "https://api.anthropic.com/v1",
			Model:    "claude-sonnet-4-20250514",
			APIKey:   "env:ANTHROPIC_API_KEY",
		}
		if err != nil || got != want {
			t.Fatalf("Config: got %+v, %v; want %+v", got, err, want)
		}
	})

	t.Run("accepts a file secret reference", func(t *testing.T) {
		got, err := llm.AnthropicPreset.Config("claude-sonnet-4-20250514", "file:/run/secrets/anthropic-key")
		want := llm.ProviderConfig{
			Provider: "anthropic",
			BaseURL:  "https://api.anthropic.com/v1",
			Model:    "claude-sonnet-4-20250514",
			APIKey:   "file:/run/secrets/anthropic-key",
		}
		if err != nil || got != want {
			t.Fatalf("Config: got %+v, %v; want %+v", got, err, want)
		}
	})

	invalid := []struct {
		name   string
		model  string
		apiKey llm.SecretRef
	}{
		{"missing API key", "claude-sonnet-4-20250514", ""},
		{"raw API key instead of secret reference", "claude-sonnet-4-20250514", "sk-ant-secret"},
		{"blank model", " ", "env:ANTHROPIC_API_KEY"},
		{"untrimmed model", "claude-sonnet-4-20250514 ", "env:ANTHROPIC_API_KEY"},
	}
	for _, test := range invalid {
		t.Run("rejects "+test.name, func(t *testing.T) {
			_, err := llm.AnthropicPreset.Config(test.model, test.apiKey)
			if !errors.Is(err, llm.ErrInvalidProviderConfig) {
				t.Fatalf("Config: got error %v, want %v", err, llm.ErrInvalidProviderConfig)
			}
			if strings.Contains(err.Error(), "sk-ant-secret") {
				t.Errorf("error reveals the secret: %v", err)
			}
		})
	}
}
