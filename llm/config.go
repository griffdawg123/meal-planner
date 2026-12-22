package llm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// DefaultProviderTimeout bounds a model call when ProviderConfig.TimeoutSeconds is unset.
const DefaultProviderTimeout = 60 * time.Second

// MaxProviderTimeoutSeconds is the longest per-call timeout a provider config may set.
const MaxProviderTimeoutSeconds = 600

// ErrInvalidProviderConfig identifies a provider configuration that cannot be used as written.
var ErrInvalidProviderConfig = errors.New("invalid model provider configuration")

// ErrProviderNotConfigured identifies that neither the household nor the deployment configured a
// model provider.
var ErrProviderNotConfigured = errors.New("model provider is not configured")

// ErrSecretUnavailable identifies a secret reference whose secret is not set or is empty.
var ErrSecretUnavailable = errors.New("secret is not available")

// ProviderSource identifies where a household's effective provider configuration came from.
type ProviderSource string

const (
	// ProviderSourceNone indicates neither the household nor the deployment configured a provider.
	ProviderSourceNone ProviderSource = "none"
	// ProviderSourceDeployment indicates the deployment-level environment default is active.
	ProviderSourceDeployment ProviderSource = "deployment"
	// ProviderSourceHousehold indicates the household has its own saved provider override.
	ProviderSourceHousehold ProviderSource = "household"
)

// ProviderConfig says how to reach a model provider. It holds only a reference to the API key,
// never the key, so a config can be stored, compared, and logged without leaking the key.
type ProviderConfig struct {
	// Provider identifies the provider preset or API format: "openai", "openrouter", "anthropic",
	// "custom", or "" (which defaults to OpenAI-compatible).
	Provider string
	// BaseURL is the provider's API root, such as https://api.openai.com/v1 or
	// http://localhost:11434/v1 for a model on the same machine.
	BaseURL string
	// Model is the provider's name for the model to call, such as gpt-4o-mini.
	Model string
	// APIKey says where the API key is kept.
	APIKey SecretRef
	// TimeoutSeconds bounds how long a model call waits for the provider to send anything: the
	// first bytes of the reply, or the next part of a reply it is streaming. A whole call may take
	// at most four times as long. Zero means DefaultProviderTimeout. Local models on modest
	// hardware may need longer, such as 180.
	TimeoutSeconds int
}

// Timeout returns how long a model call may take: TimeoutSeconds, or DefaultProviderTimeout when it
// is unset.
func (config ProviderConfig) Timeout() time.Duration {
	if config.TimeoutSeconds <= 0 {
		return DefaultProviderTimeout
	}
	return time.Duration(config.TimeoutSeconds) * time.Second
}

// SecretRef names where a secret is kept, as "env:NAME" for the environment variable NAME or
// "file:PATH" for the file at the absolute path PATH, such as a Docker, Kubernetes, or systemd
// secret. Resolve reads the secret each time it is called, so rotating the secret does not need a
// restart.
type SecretRef string

// Validate reports whether config is usable: Provider is empty or a supported provider type,
// BaseURL is an absolute http or https URL with no credentials, query, or fragment, Model is a
// non-empty trimmed name, TimeoutSeconds is between 0 and MaxProviderTimeoutSeconds, and APIKey
// is a valid reference. Otherwise it returns an error wrapping
// ErrInvalidProviderConfig that says what is wrong. It does not check that the secret is set.
func (config ProviderConfig) Validate() error {
	switch config.Provider {
	case "", "openai", "openrouter", "anthropic", "custom":
	default:
		return invalidConfig("provider must be one of openai, openrouter, anthropic, or custom")
	}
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
	if config.TimeoutSeconds < 0 || config.TimeoutSeconds > MaxProviderTimeoutSeconds {
		return invalidConfig("timeout must be between 0 (default %ds) and %d seconds", int(DefaultProviderTimeout/time.Second), MaxProviderTimeoutSeconds)
	}
	if config.Provider == "custom" && config.APIKey == "" {
		return nil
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
		INSERT INTO model_provider (household_id, provider, base_url, model, api_key_ref, timeout_seconds)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (household_id) DO UPDATE SET
			provider = excluded.provider,
			base_url = excluded.base_url,
			model = excluded.model,
			api_key_ref = excluded.api_key_ref,
			timeout_seconds = excluded.timeout_seconds,
			updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
	`, householdID, config.Provider, config.BaseURL, config.Model, string(config.APIKey), config.TimeoutSeconds); err != nil {
		return fmt.Errorf("save model provider for household %q: %w", householdID, err)
	}
	return nil
}

// Delete removes the household's own provider configuration so it reverts to the deployment
// default (or unconfigured). It is idempotent when no household override exists.
func (p *ProviderConfigs) Delete(ctx context.Context, householdID string) error {
	if _, err := p.database.ExecContext(ctx, `
		DELETE FROM model_provider WHERE household_id = ?
	`, householdID); err != nil {
		return fmt.Errorf("delete model provider for household %q: %w", householdID, err)
	}
	return nil
}

// LookupForHousehold returns the household's effective provider configuration and where it came
// from: ProviderSourceHousehold when the household saved its own override, ProviderSourceDeployment
// when falling back to the deployment default, or ProviderSourceNone when neither is configured.
func (p *ProviderConfigs) LookupForHousehold(ctx context.Context, householdID string) (ProviderConfig, ProviderSource, error) {
	var config ProviderConfig
	err := p.database.QueryRowContext(ctx, `
		SELECT provider, base_url, model, api_key_ref, timeout_seconds FROM model_provider WHERE household_id = ?
	`, householdID).Scan(&config.Provider, &config.BaseURL, &config.Model, &config.APIKey, &config.TimeoutSeconds)
	switch {
	case errors.Is(err, sql.ErrNoRows) && p.deployment != nil:
		return *p.deployment, ProviderSourceDeployment, nil
	case errors.Is(err, sql.ErrNoRows):
		return ProviderConfig{}, ProviderSourceNone, nil
	case err != nil:
		return ProviderConfig{}, ProviderSourceNone, fmt.Errorf("read model provider for household %q: %w", householdID, err)
	}
	if err := config.Validate(); err != nil {
		return ProviderConfig{}, ProviderSourceNone, fmt.Errorf("model provider for household %q: %w", householdID, err)
	}
	return config, ProviderSourceHousehold, nil
}

// ForHousehold returns the household's own provider configuration, or the deployment's when it has
// none. It returns an error wrapping ErrProviderNotConfigured when neither exists.
func (p *ProviderConfigs) ForHousehold(ctx context.Context, householdID string) (ProviderConfig, error) {
	config, source, err := p.LookupForHousehold(ctx, householdID)
	if err != nil {
		return ProviderConfig{}, err
	}
	if source == ProviderSourceNone {
		return ProviderConfig{}, fmt.Errorf("%w for household %q", ErrProviderNotConfigured, householdID)
	}
	return config, nil
}

func invalidConfig(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidProviderConfig, fmt.Sprintf(format, args...))
}

// NewProvider constructs the matching Provider adapter for config (Anthropic's native Messages API
// when Provider is "anthropic" or BaseURL is AnthropicPreset.BaseURL; OpenAI-compatible otherwise).
func NewProvider(config ProviderConfig, httpClient *http.Client) (Provider, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if config.Provider == AnthropicPreset.Name || (config.Provider == "" && config.BaseURL == AnthropicPreset.BaseURL) {
		return NewAnthropicProvider(config, httpClient)
	}
	return NewOpenAICompatibleProvider(config, httpClient)
}
