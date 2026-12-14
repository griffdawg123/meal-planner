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

func TestPresetLookup(t *testing.T) {
	for _, name := range []string{"openai", "OpenAI", " OPENAI "} {
		got, ok := llm.Preset(name)
		if !ok || got != llm.OpenAIPreset {
			t.Errorf("Preset(%q): got %+v, %v; want %+v, true", name, got, ok, llm.OpenAIPreset)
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
			BaseURL: "https://api.openai.com/v1",
			Model:   "gpt-4o-mini",
			APIKey:  "env:OPENAI_API_KEY",
		}
		if err != nil || got != want {
			t.Fatalf("Config: got %+v, %v; want %+v", got, err, want)
		}
	})

	t.Run("accepts a file secret reference", func(t *testing.T) {
		got, err := llm.OpenAIPreset.Config("gpt-4o-mini", "file:/run/secrets/openai-key")
		want := llm.ProviderConfig{
			BaseURL: "https://api.openai.com/v1",
			Model:   "gpt-4o-mini",
			APIKey:  "file:/run/secrets/openai-key",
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
