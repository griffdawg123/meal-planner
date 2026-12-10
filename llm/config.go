package llm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ErrInvalidProviderConfig identifies a provider configuration that cannot be used as written.
var ErrInvalidProviderConfig = errors.New("invalid model provider configuration")

// ErrProviderNotConfigured identifies that neither the household nor the deployment configured a
// model provider.
var ErrProviderNotConfigured = errors.New("model provider is not configured")

// ErrSecretUnavailable identifies a secret reference whose secret is not set or is empty.
var ErrSecretUnavailable = errors.New("secret is not available")

// ProviderConfig says how to reach an OpenAI-compatible model provider. It holds only a reference
// to the API key, never the key, so a config can be stored, compared, and logged without leaking
// the key.
type ProviderConfig struct {
	// BaseURL is the provider's OpenAI-compatible API root, such as https://api.openai.com/v1 or
	// http://localhost:11434/v1 for a model on the same machine.
	BaseURL string
	// Model is the provider's name for the model to call, such as gpt-4o-mini.
	Model string
	// APIKey says where the API key is kept.
	APIKey SecretRef
}

// SecretRef names where a secret is kept, as "env:NAME" for the environment variable NAME or
// "file:PATH" for the file at the absolute path PATH, such as a Docker, Kubernetes, or systemd
// secret. Resolve reads the secret each time it is called, so rotating the secret does not need a
// restart.
type SecretRef string

// Validate reports whether config is usable: BaseURL is an absolute http or https URL with no
// credentials, query, or fragment, Model is a non-empty trimmed name, and APIKey is a valid
// reference. Otherwise it returns an error wrapping ErrInvalidProviderConfig that says what is
// wrong. It does not check that the secret is set.
func (config ProviderConfig) Validate() error {
	// Credentials in the URL would sit in plain text wherever the config is stored or logged, so
	// they are rejected, and an invalid URL is never quoted in an error in case it carries one.
	base, err := url.Parse(config.BaseURL)
	switch {
	case err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "":
		return invalidConfig("base URL is not an absolute http or https URL")
	case base.User != nil:
		return invalidConfig("base URL must not contain credentials; reference the API key instead")
	case base.RawQuery != "" || base.Fragment != "":
		return invalidConfig("base URL must not have a query or fragment")
	}
	if config.Model == "" || config.Model != strings.TrimSpace(config.Model) {
		return invalidConfig("model %q must be a non-empty name without surrounding spaces", config.Model)
	}
	return config.APIKey.validate()
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func (ref SecretRef) validate() error {
	// Never quote ref in these errors: a key pasted in place of a reference would end up in a log.
	if name, ok := strings.CutPrefix(string(ref), "env:"); ok {
		if !envName.MatchString(name) {
			return invalidConfig("API key reference env:NAME needs a valid environment variable name")
		}
		return nil
	}
	if path, ok := strings.CutPrefix(string(ref), "file:"); ok {
		if !filepath.IsAbs(path) {
			return invalidConfig("API key reference file:PATH needs an absolute path")
		}
		return nil
	}
	return invalidConfig("API key reference must start with env: or file:")
}

// Resolve returns the secret ref names, with surrounding whitespace removed. It returns an error
// wrapping ErrSecretUnavailable when the variable is unset or the secret is empty, and never
// includes the secret in an error.
func (ref SecretRef) Resolve() (string, error) {
	if err := ref.validate(); err != nil {
		return "", err
	}
	var secret string
	if name, ok := strings.CutPrefix(string(ref), "env:"); ok {
		secret = os.Getenv(name)
	} else {
		data, err := os.ReadFile(strings.TrimPrefix(string(ref), "file:"))
		if err != nil {
			return "", fmt.Errorf("read secret %s: %w", ref, err)
		}
		secret = string(data)
	}
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return "", fmt.Errorf("%w: %s is unset or empty", ErrSecretUnavailable, ref)
	}
	return secret, nil
}

// The deployment's provider is configured with these environment variables, for self-hosters
// running one household and as the default for households without their own. Set the base URL,
// the model, and exactly one of the two API key variables.
const (
	ProviderBaseURLEnv = "MODEL_PROVIDER_BASE_URL"
	ProviderModelEnv   = "MODEL_PROVIDER_MODEL"
	// ProviderAPIKeyEnv holds the API key itself.
	ProviderAPIKeyEnv = "MODEL_PROVIDER_API_KEY"
	// ProviderAPIKeyFileEnv holds the absolute path to a file containing the API key.
	ProviderAPIKeyFileEnv = "MODEL_PROVIDER_API_KEY_FILE"
)

// ProviderConfigFromEnv returns the deployment's provider configuration. It returns an error
// wrapping ErrProviderNotConfigured when none of the variables is set, and one wrapping
// ErrInvalidProviderConfig when they are set but incomplete or invalid. The API key is referenced
// rather than read, so the returned config never holds it.
func ProviderConfigFromEnv() (ProviderConfig, error) {
	baseURL := strings.TrimSpace(os.Getenv(ProviderBaseURLEnv))
	model := strings.TrimSpace(os.Getenv(ProviderModelEnv))
	keySet := os.Getenv(ProviderAPIKeyEnv) != ""
	keyFile := os.Getenv(ProviderAPIKeyFileEnv)
	if baseURL == "" && model == "" && !keySet && keyFile == "" {
		return ProviderConfig{}, ErrProviderNotConfigured
	}
	if keySet && keyFile != "" {
		return ProviderConfig{}, invalidConfig("set only one of %s and %s", ProviderAPIKeyEnv, ProviderAPIKeyFileEnv)
	}
	config := ProviderConfig{BaseURL: baseURL, Model: model, APIKey: SecretRef("env:" + ProviderAPIKeyEnv)}
	if keyFile != "" {
		config.APIKey = SecretRef("file:" + keyFile)
	} else if !keySet {
		return ProviderConfig{}, invalidConfig("set %s or %s", ProviderAPIKeyEnv, ProviderAPIKeyFileEnv)
	}
	if err := config.Validate(); err != nil {
		return ProviderConfig{}, err
	}
	return config, nil
}

// ProviderConfigs stores each household's own provider configuration and falls back to the
// deployment's for households without one.
//
// A stored reference is resolved on the server, so only the deployment's operator may set one: a
// household member who could choose it could read any environment variable or file the program can.
type ProviderConfigs struct {
	database   *sql.DB
	deployment *ProviderConfig
}

// NewProviderConfigs stores configurations in database. deployment is the default for households
// without their own, or nil when the deployment has none.
func NewProviderConfigs(database *sql.DB, deployment *ProviderConfig) *ProviderConfigs {
	return &ProviderConfigs{database: database, deployment: deployment}
}

// Save makes config the household's own provider configuration, replacing any it had.
func (p *ProviderConfigs) Save(ctx context.Context, householdID string, config ProviderConfig) error {
	if err := config.Validate(); err != nil {
		return err
	}
	if _, err := p.database.ExecContext(ctx, `
		INSERT INTO model_provider (household_id, base_url, model, api_key_ref)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (household_id) DO UPDATE SET
			base_url = excluded.base_url,
			model = excluded.model,
			api_key_ref = excluded.api_key_ref,
			updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
	`, householdID, config.BaseURL, config.Model, string(config.APIKey)); err != nil {
		return fmt.Errorf("save model provider for household %q: %w", householdID, err)
	}
	return nil
}

// ForHousehold returns the household's own provider configuration, or the deployment's when it has
// none. It returns an error wrapping ErrProviderNotConfigured when neither exists.
func (p *ProviderConfigs) ForHousehold(ctx context.Context, householdID string) (ProviderConfig, error) {
	var config ProviderConfig
	err := p.database.QueryRowContext(ctx, `
		SELECT base_url, model, api_key_ref FROM model_provider WHERE household_id = ?
	`, householdID).Scan(&config.BaseURL, &config.Model, &config.APIKey)
	switch {
	case errors.Is(err, sql.ErrNoRows) && p.deployment != nil:
		return *p.deployment, nil
	case errors.Is(err, sql.ErrNoRows):
		return ProviderConfig{}, fmt.Errorf("%w for household %q", ErrProviderNotConfigured, householdID)
	case err != nil:
		return ProviderConfig{}, fmt.Errorf("read model provider for household %q: %w", householdID, err)
	}
	if err := config.Validate(); err != nil {
		return ProviderConfig{}, fmt.Errorf("model provider for household %q: %w", householdID, err)
	}
	return config, nil
}

func invalidConfig(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidProviderConfig, fmt.Sprintf(format, args...))
}
