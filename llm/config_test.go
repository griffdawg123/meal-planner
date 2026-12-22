package llm_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mealdb "github.com/griffdawg123/meal-planner/db"
	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/llm"
	_ "modernc.org/sqlite"
)

func TestProviderConfigValidate(t *testing.T) {
	valid := llm.ProviderConfig{
		BaseURL: "http://localhost:11434/v1",
		Model:   "llama3.1:8b",
		APIKey:  "file:/run/secrets/model-api-key",
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid config: %v", err)
	}

	tests := []struct {
		name   string
		change func(*llm.ProviderConfig)
	}{
		{"relative base URL", func(c *llm.ProviderConfig) { c.BaseURL = "api.openai.com/v1" }},
		{"non-http base URL", func(c *llm.ProviderConfig) { c.BaseURL = "ftp://api.example.com/v1" }},
		{"credentials in base URL", func(c *llm.ProviderConfig) { c.BaseURL = "https://user:sk-secret@api.example.com/v1" }},
		{"query in base URL", func(c *llm.ProviderConfig) { c.BaseURL = "https://api.example.com/v1?key=sk-secret" }},
		{"blank model", func(c *llm.ProviderConfig) { c.Model = " " }},
		{"untrimmed model", func(c *llm.ProviderConfig) { c.Model = "gpt-4o " }},
		{"raw key in place of a reference", func(c *llm.ProviderConfig) { c.APIKey = "sk-secret" }},
		{"relative file reference", func(c *llm.ProviderConfig) { c.APIKey = "file:secrets/key" }},
		{"invalid environment variable name", func(c *llm.ProviderConfig) { c.APIKey = "env:sk-secret" }},
		{"negative timeout", func(c *llm.ProviderConfig) { c.TimeoutSeconds = -1 }},
		{"timeout over the maximum", func(c *llm.ProviderConfig) { c.TimeoutSeconds = llm.MaxProviderTimeoutSeconds + 1 }},
	}
	for _, test := range tests {
		t.Run("rejects "+test.name, func(t *testing.T) {
			config := valid
			test.change(&config)
			err := config.Validate()
			if !errors.Is(err, llm.ErrInvalidProviderConfig) {
				t.Fatalf("validate: got error %v, want %v", err, llm.ErrInvalidProviderConfig)
			}
			if strings.Contains(err.Error(), "sk-secret") {
				t.Errorf("error reveals the secret: %v", err)
			}
		})
	}

	t.Run("timeout defaults to 60s and accepts longer local timeouts", func(t *testing.T) {
		for _, tc := range []struct {
			seconds int
			want    time.Duration
		}{{0, 60 * time.Second}, {180, 180 * time.Second}, {llm.MaxProviderTimeoutSeconds, time.Duration(llm.MaxProviderTimeoutSeconds) * time.Second}} {
			config := valid
			config.TimeoutSeconds = tc.seconds
			if err := config.Validate(); err != nil {
				t.Errorf("TimeoutSeconds %d: validate: %v", tc.seconds, err)
			}
			if got := config.Timeout(); got != tc.want {
				t.Errorf("TimeoutSeconds %d: Timeout() = %v, want %v", tc.seconds, got, tc.want)
			}
		}
	})

	t.Run("allows blank API key ref for custom provider", func(t *testing.T) {
		cfg := llm.ProviderConfig{
			Provider: "custom",
			BaseURL:  "http://localhost:8080/v1",
			Model:    "chat",
			APIKey:   "",
		}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("custom provider without API key should be valid: %v", err)
		}
	})

	for _, provider := range []string{"", "openai", "openrouter", "anthropic"} {
		t.Run("rejects blank API key ref for "+provider, func(t *testing.T) {
			cfg := llm.ProviderConfig{
				Provider: provider,
				BaseURL:  "https://api.example.com/v1",
				Model:    "gpt-4o-mini",
				APIKey:   "",
			}
			if err := cfg.Validate(); !errors.Is(err, llm.ErrInvalidProviderConfig) {
				t.Fatalf("provider %q with blank APIKey: got %v, want ErrInvalidProviderConfig", provider, err)
			}
		})
	}
}

func TestSecretRefResolve(t *testing.T) {
	t.Run("reads an environment variable without surrounding whitespace", func(t *testing.T) {
		t.Setenv("TEST_MODEL_KEY", " sk-env \n")
		got, err := llm.SecretRef("env:TEST_MODEL_KEY").Resolve()
		if err != nil || got != "sk-env" {
			t.Fatalf("resolve: got %q, %v; want %q", got, err, "sk-env")
		}
	})

	t.Run("reads a file without its trailing newline", func(t *testing.T) {
		path := writeSecret(t, "sk-file\n")
		got, err := llm.SecretRef("file:" + path).Resolve()
		if err != nil || got != "sk-file" {
			t.Fatalf("resolve: got %q, %v; want %q", got, err, "sk-file")
		}
	})

	t.Run("reports an unset variable or empty file as unavailable", func(t *testing.T) {
		t.Setenv("TEST_MODEL_KEY", "")
		for _, ref := range []llm.SecretRef{"env:TEST_MODEL_KEY", llm.SecretRef("file:" + writeSecret(t, " \n"))} {
			if _, err := ref.Resolve(); !errors.Is(err, llm.ErrSecretUnavailable) {
				t.Errorf("resolve %s: got error %v, want %v", ref, err, llm.ErrSecretUnavailable)
			}
		}
	})

	t.Run("fails for a missing file", func(t *testing.T) {
		ref := llm.SecretRef("file:" + filepath.Join(t.TempDir(), "missing"))
		if _, err := ref.Resolve(); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("resolve: got error %v, want %v", err, os.ErrNotExist)
		}
	})
}

func TestProviderConfigFromEnv(t *testing.T) {
	setEnv := func(t *testing.T, baseURL, model, key, keyFile string) {
		t.Helper()
		t.Setenv(llm.ProviderBaseURLEnv, baseURL)
		t.Setenv(llm.ProviderModelEnv, model)
		t.Setenv(llm.ProviderAPIKeyEnv, key)
		t.Setenv(llm.ProviderAPIKeyFileEnv, keyFile)
	}

	t.Run("is not configured when no variable is set", func(t *testing.T) {
		setEnv(t, "", "", "", "")
		if _, err := llm.ProviderConfigFromEnv(); !errors.Is(err, llm.ErrProviderNotConfigured) {
			t.Fatalf("config: got error %v, want %v", err, llm.ErrProviderNotConfigured)
		}
	})

	t.Run("references the key file without reading it", func(t *testing.T) {
		setEnv(t, "https://openrouter.ai/api/v1", "openai/gpt-4o-mini", "", "/run/secrets/model-api-key")
		got, err := llm.ProviderConfigFromEnv()
		want := llm.ProviderConfig{
			BaseURL: "https://openrouter.ai/api/v1",
			Model:   "openai/gpt-4o-mini",
			APIKey:  "file:/run/secrets/model-api-key",
		}
		if err != nil || got != want {
			t.Fatalf("config: got %+v, %v; want %+v", got, err, want)
		}
	})

	t.Run("references the key variable rather than holding the key", func(t *testing.T) {
		setEnv(t, "https://api.openai.com/v1", "gpt-4o-mini", "sk-env", "")
		got, err := llm.ProviderConfigFromEnv()
		if err != nil {
			t.Fatalf("config: %v", err)
		}
		if got.APIKey != "env:"+llm.ProviderAPIKeyEnv {
			t.Fatalf("API key reference: got %q, want %q", got.APIKey, "env:"+llm.ProviderAPIKeyEnv)
		}
		if key, err := got.APIKey.Resolve(); err != nil || key != "sk-env" {
			t.Fatalf("resolve key: got %q, %v; want %q", key, err, "sk-env")
		}
	})

	invalid := []struct {
		name                         string
		baseURL, model, key, keyFile string
	}{
		{"both key variables", "https://api.openai.com/v1", "gpt-4o-mini", "sk-env", "/run/secrets/key"},
		{"no key variable", "https://api.openai.com/v1", "gpt-4o-mini", "", ""},
		{"no base URL", "", "gpt-4o-mini", "sk-env", ""},
		{"no model", "https://api.openai.com/v1", "", "sk-env", ""},
		{"relative key file", "https://api.openai.com/v1", "gpt-4o-mini", "", "model-api-key"},
	}
	for _, test := range invalid {
		t.Run("rejects "+test.name, func(t *testing.T) {
			setEnv(t, test.baseURL, test.model, test.key, test.keyFile)
			if _, err := llm.ProviderConfigFromEnv(); !errors.Is(err, llm.ErrInvalidProviderConfig) {
				t.Fatalf("config: got error %v, want %v", err, llm.ErrInvalidProviderConfig)
			}
		})
	}
}

func TestProviderConfigs(t *testing.T) {
	ctx := context.Background()
	deployment := llm.ProviderConfig{BaseURL: "https://api.openai.com/v1", Model: "gpt-4o-mini", APIKey: "env:MODEL_PROVIDER_API_KEY"}
	own := llm.ProviderConfig{BaseURL: "http://localhost:11434/v1", Model: "llama3.1:8b", APIKey: "file:/run/secrets/household-key", TimeoutSeconds: 180}

	newHouseholds := func(t *testing.T) (*sql.DB, string, string) {
		t.Helper()
		database, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatalf("open database: %v", err)
		}
		database.SetMaxOpenConns(1)
		t.Cleanup(func() { database.Close() })
		if err := mealdb.ApplySchema(ctx, database); err != nil {
			t.Fatalf("apply schema: %v", err)
		}
		service := household.NewService(database)
		first, err := service.CreateHousehold(ctx, "First", "Australia/Sydney", "Founder")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		second, err := service.CreateHousehold(ctx, "Second", "Australia/Sydney", "Founder")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		return database, first.ID, second.ID
	}
	assertConfig := func(t *testing.T, configs *llm.ProviderConfigs, householdID string, want llm.ProviderConfig) {
		t.Helper()
		got, err := configs.ForHousehold(ctx, householdID)
		if err != nil || got != want {
			t.Errorf("config for %s: got %+v, %v; want %+v", householdID, got, err, want)
		}
	}

	t.Run("a household's own config overrides the deployment's for that household only", func(t *testing.T) {
		database, first, second := newHouseholds(t)
		configs := llm.NewProviderConfigs(database, &deployment)
		if err := configs.Save(ctx, first, own); err != nil {
			t.Fatalf("save: %v", err)
		}

		assertConfig(t, configs, first, own)
		assertConfig(t, configs, second, deployment)
	})

	t.Run("saving again replaces the household's config", func(t *testing.T) {
		database, first, _ := newHouseholds(t)
		configs := llm.NewProviderConfigs(database, nil)
		if err := configs.Save(ctx, first, own); err != nil {
			t.Fatalf("save: %v", err)
		}
		if err := configs.Save(ctx, first, deployment); err != nil {
			t.Fatalf("save replacement: %v", err)
		}

		assertConfig(t, configs, first, deployment)
	})

	t.Run("is not configured without a household or deployment config", func(t *testing.T) {
		database, first, _ := newHouseholds(t)
		configs := llm.NewProviderConfigs(database, nil)
		if _, err := configs.ForHousehold(ctx, first); !errors.Is(err, llm.ErrProviderNotConfigured) {
			t.Fatalf("config: got error %v, want %v", err, llm.ErrProviderNotConfigured)
		}
	})

	t.Run("rejects an invalid config without storing it", func(t *testing.T) {
		database, first, _ := newHouseholds(t)
		configs := llm.NewProviderConfigs(database, &deployment)
		bad := own
		bad.APIKey = "sk-secret"
		if err := configs.Save(ctx, first, bad); !errors.Is(err, llm.ErrInvalidProviderConfig) {
			t.Fatalf("save: got error %v, want %v", err, llm.ErrInvalidProviderConfig)
		}

		assertConfig(t, configs, first, deployment)
	})

	t.Run("rejects a household that does not exist", func(t *testing.T) {
		database, _, _ := newHouseholds(t)
		configs := llm.NewProviderConfigs(database, nil)
		if err := configs.Save(ctx, "no-such-household", own); err == nil {
			t.Fatal("save accepted a household that does not exist")
		}
	})

	t.Run("LookupForHousehold reports none, deployment, and household sources", func(t *testing.T) {
		database, first, second := newHouseholds(t)

		noDefault := llm.NewProviderConfigs(database, nil)
		cfg, source, err := noDefault.LookupForHousehold(ctx, first)
		if err != nil || source != llm.ProviderSourceNone || cfg != (llm.ProviderConfig{}) {
			t.Fatalf("none lookup: got %+v, %q, %v; want empty, %q, nil", cfg, source, err, llm.ProviderSourceNone)
		}

		withDefault := llm.NewProviderConfigs(database, &deployment)
		cfg, source, err = withDefault.LookupForHousehold(ctx, first)
		if err != nil || source != llm.ProviderSourceDeployment || cfg != deployment {
			t.Fatalf("deployment lookup: got %+v, %q, %v; want %+v, %q, nil", cfg, source, err, deployment, llm.ProviderSourceDeployment)
		}

		anthropicCfg := llm.ProviderConfig{
			Provider: "anthropic",
			BaseURL:  "https://api.anthropic.com/v1",
			Model:    "claude-sonnet-4-20250514",
			APIKey:   "env:HOUSEHOLD_ANTHROPIC_KEY",
		}
		if err := withDefault.Save(ctx, first, anthropicCfg); err != nil {
			t.Fatalf("save: %v", err)
		}

		cfg, source, err = withDefault.LookupForHousehold(ctx, first)
		if err != nil || source != llm.ProviderSourceHousehold || cfg != anthropicCfg {
			t.Fatalf("household lookup: got %+v, %q, %v; want %+v, %q, nil", cfg, source, err, anthropicCfg, llm.ProviderSourceHousehold)
		}

		cfg, source, err = withDefault.LookupForHousehold(ctx, second)
		if err != nil || source != llm.ProviderSourceDeployment || cfg != deployment {
			t.Fatalf("other household lookup: got %+v, %q, %v; want %+v, %q, nil", cfg, source, err, deployment, llm.ProviderSourceDeployment)
		}
	})

	t.Run("Delete removes household override, reverts to deployment or none, and is idempotent", func(t *testing.T) {
		database, first, _ := newHouseholds(t)
		withDefault := llm.NewProviderConfigs(database, &deployment)

		// Idempotent when no row exists.
		if err := withDefault.Delete(ctx, first); err != nil {
			t.Fatalf("delete when empty: %v", err)
		}

		if err := withDefault.Save(ctx, first, own); err != nil {
			t.Fatalf("save: %v", err)
		}
		if err := withDefault.Delete(ctx, first); err != nil {
			t.Fatalf("delete: %v", err)
		}

		cfg, source, err := withDefault.LookupForHousehold(ctx, first)
		if err != nil || source != llm.ProviderSourceDeployment || cfg != deployment {
			t.Fatalf("after delete with deployment: got %+v, %q, %v; want %+v, %q, nil", cfg, source, err, deployment, llm.ProviderSourceDeployment)
		}

		noDefault := llm.NewProviderConfigs(database, nil)
		cfg, source, err = noDefault.LookupForHousehold(ctx, first)
		if err != nil || source != llm.ProviderSourceNone || cfg != (llm.ProviderConfig{}) {
			t.Fatalf("after delete without deployment: got %+v, %q, %v; want empty, %q, nil", cfg, source, err, llm.ProviderSourceNone)
		}

		// Idempotent on second delete.
		if err := noDefault.Delete(ctx, first); err != nil {
			t.Fatalf("second delete: %v", err)
		}
	})
}

func TestNewProviderDispatchesByProviderAndBaseURL(t *testing.T) {
	t.Run("anthropic provider", func(t *testing.T) {
		p, err := llm.NewProvider(llm.ProviderConfig{
			Provider: "anthropic",
			BaseURL:  "https://api.anthropic.com/v1",
			Model:    "claude-sonnet-4-20250514",
			APIKey:   "env:ANTHROPIC_API_KEY",
		}, nil)
		if err != nil {
			t.Fatalf("NewProvider(anthropic): %v", err)
		}
		if _, ok := p.(*llm.AnthropicProvider); !ok {
			t.Fatalf("NewProvider(anthropic) returned %T, want *llm.AnthropicProvider", p)
		}
	})

	t.Run("blank provider with anthropic preset base URL", func(t *testing.T) {
		p, err := llm.NewProvider(llm.ProviderConfig{
			BaseURL: llm.AnthropicPreset.BaseURL,
			Model:   "claude-sonnet-4-20250514",
			APIKey:  "env:ANTHROPIC_API_KEY",
		}, nil)
		if err != nil {
			t.Fatalf("NewProvider(anthropic URL): %v", err)
		}
		if _, ok := p.(*llm.AnthropicProvider); !ok {
			t.Fatalf("NewProvider(anthropic URL) returned %T, want *llm.AnthropicProvider", p)
		}
	})

	t.Run("custom openai-compatible without API key", func(t *testing.T) {
		p, err := llm.NewProvider(llm.ProviderConfig{
			Provider: "custom",
			BaseURL:  "http://localhost:8080/v1",
			Model:    "chat",
		}, nil)
		if err != nil {
			t.Fatalf("NewProvider(custom): %v", err)
		}
		if _, ok := p.(*llm.OpenAICompatibleProvider); !ok {
			t.Fatalf("NewProvider(custom) returned %T, want *llm.OpenAICompatibleProvider", p)
		}
	})

	t.Run("invalid config rejected", func(t *testing.T) {
		if _, err := llm.NewProvider(llm.ProviderConfig{BaseURL: "not-a-url"}, nil); !errors.Is(err, llm.ErrInvalidProviderConfig) {
			t.Fatalf("NewProvider(invalid) error = %v, want ErrInvalidProviderConfig", err)
		}
	})
}

func writeSecret(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	return path
}
