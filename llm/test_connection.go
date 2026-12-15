package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	defaultTestConnectionTimeout = 10 * time.Second
	testConnectionPrompt         = "Reply with ok."
	testConnectionMaxTokens      = 4
)

// ConnectionErrorCategory classifies why a model provider connectivity check failed.
type ConnectionErrorCategory string

const (
	ConnectionErrInvalidConfig     ConnectionErrorCategory = "invalid_config"
	ConnectionErrSecretUnavailable ConnectionErrorCategory = "secret_unavailable"
	ConnectionErrAuthFailed        ConnectionErrorCategory = "auth_failed"
	ConnectionErrModelNotFound     ConnectionErrorCategory = "model_not_found"
	ConnectionErrRateLimited       ConnectionErrorCategory = "rate_limited"
	ConnectionErrTimeout           ConnectionErrorCategory = "timeout"
	ConnectionErrUnreachable       ConnectionErrorCategory = "unreachable"
	ConnectionErrProviderError     ConnectionErrorCategory = "provider_error"
	ConnectionErrTruncated         ConnectionErrorCategory = "truncated"
)

// ConnectionError is returned by TestConnection with a machine-readable category and a clear,
// secret-safe message suitable for displaying to a household member.
type ConnectionError struct {
	Category ConnectionErrorCategory
	Message  string
	Err      error
}

func (e *ConnectionError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Category, e.Err)
	}
	return string(e.Category)
}

func (e *ConnectionError) Unwrap() error {
	return e.Err
}

// TestResult describes a successful (or attempted) provider connectivity check.
type TestResult struct {
	Model   string
	Latency time.Duration
}

// TestConnection verifies that config can reach its configured model provider and authenticate
// with its resolved API key by sending a minimal prompt with a tiny token limit. It supports both
// OpenAI-compatible and Anthropic-native providers, enforces a bounded timeout when ctx has no
// deadline, and never leaks resolved API keys in returned errors.
func TestConnection(ctx context.Context, config ProviderConfig, httpClient *http.Client) (TestResult, error) {
	if err := config.Validate(); err != nil {
		return TestResult{}, &ConnectionError{
			Category: ConnectionErrInvalidConfig,
			Message:  err.Error(),
			Err:      err,
		}
	}

	var apiKey string
	if config.APIKey != "" {
		var err error
		apiKey, err = config.APIKey.Resolve()
		if err != nil {
			return TestResult{}, &ConnectionError{
				Category: ConnectionErrSecretUnavailable,
				Message:  fmt.Sprintf("API key secret is unavailable: %v", err),
				Err:      err,
			}
		}
	}

	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultTestConnectionTimeout)
		defer cancel()
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultTestConnectionTimeout}
	}

	if isAnthropicConfig(config) {
		return testAnthropicConnection(ctx, config, apiKey, httpClient)
	}
	return testOpenAIConnection(ctx, config, apiKey, httpClient)
}

func isAnthropicConfig(config ProviderConfig) bool {
	provider := strings.ToLower(strings.TrimSpace(config.Provider))
	if provider == AnthropicPreset.Name {
		return true
	}
	return provider == "" && strings.TrimRight(strings.TrimSpace(config.BaseURL), "/") == AnthropicPreset.BaseURL
}

func testOpenAIConnection(ctx context.Context, config ProviderConfig, apiKey string, httpClient *http.Client) (TestResult, error) {
	body, err := json.Marshal(chatCompletionRequest{
		Model:     config.Model,
		MaxTokens: testConnectionMaxTokens,
		Messages: []chatMessage{
			{Role: "user", Content: testConnectionPrompt},
		},
	})
	if err != nil {
		return TestResult{}, &ConnectionError{
			Category: ConnectionErrProviderError,
			Message:  "Failed to encode test request.",
			Err:      err,
		}
	}

	endpointURL := strings.TrimRight(config.BaseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL, bytes.NewReader(body))
	if err != nil {
		return TestResult{}, &ConnectionError{
			Category: ConnectionErrInvalidConfig,
			Message:  "Invalid model provider URL.",
			Err:      redactError(err, apiKey),
		}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	raw, latency, connErr := doTestRequest(ctx, httpClient, req, config.Model, apiKey)
	if connErr != nil {
		return TestResult{Model: config.Model, Latency: latency}, connErr
	}

	var completion chatCompletionResponse
	if err := json.Unmarshal(raw, &completion); err != nil {
		return TestResult{Model: config.Model, Latency: latency}, &ConnectionError{
			Category: ConnectionErrProviderError,
			Message:  "Model provider returned a malformed response.",
			Err:      err,
		}
	}
	if len(completion.Choices) == 0 {
		return TestResult{Model: config.Model, Latency: latency}, &ConnectionError{
			Category: ConnectionErrProviderError,
			Message:  "Model provider returned an empty response.",
		}
	}

	model := strings.TrimSpace(completion.Model)
	if model == "" {
		model = config.Model
	}
	return TestResult{Model: model, Latency: latency}, nil
}

func testAnthropicConnection(ctx context.Context, config ProviderConfig, apiKey string, httpClient *http.Client) (TestResult, error) {
	body, err := json.Marshal(anthropicMessagesRequest{
		Model:     config.Model,
		MaxTokens: testConnectionMaxTokens,
		Messages: []anthropicMessage{
			{Role: "user", Content: testConnectionPrompt},
		},
	})
	if err != nil {
		return TestResult{}, &ConnectionError{
			Category: ConnectionErrProviderError,
			Message:  "Failed to encode test request.",
			Err:      err,
		}
	}

	endpointURL := strings.TrimRight(config.BaseURL, "/") + "/messages"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL, bytes.NewReader(body))
	if err != nil {
		return TestResult{}, &ConnectionError{
			Category: ConnectionErrInvalidConfig,
			Message:  "Invalid model provider URL.",
			Err:      redactError(err, apiKey),
		}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-api-key", apiKey)
	req.Header.Set("anthropic-version", anthropicAPIVersion)

	raw, latency, connErr := doTestRequest(ctx, httpClient, req, config.Model, apiKey)
	if connErr != nil {
		return TestResult{Model: config.Model, Latency: latency}, connErr
	}

	var msg anthropicMessagesResponse
	if err := json.Unmarshal(raw, &msg); err != nil {
		return TestResult{Model: config.Model, Latency: latency}, &ConnectionError{
			Category: ConnectionErrProviderError,
			Message:  "Model provider returned a malformed response.",
			Err:      err,
		}
	}
	if len(msg.Content) == 0 {
		return TestResult{Model: config.Model, Latency: latency}, &ConnectionError{
			Category: ConnectionErrProviderError,
			Message:  "Model provider returned an empty response.",
		}
	}

	model := strings.TrimSpace(msg.Model)
	if model == "" {
		model = config.Model
	}
	return TestResult{Model: model, Latency: latency}, nil
}

func doTestRequest(ctx context.Context, httpClient *http.Client, req *http.Request, model, apiKey string) ([]byte, time.Duration, *ConnectionError) {
	start := time.Now()
	resp, err := httpClient.Do(req)
	latency := time.Since(start)
	if err != nil {
		return nil, latency, classifyTransportError(ctx, err, apiKey)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes+1))
	latency = time.Since(start)
	if err != nil {
		return nil, latency, classifyTransportError(ctx, err, apiKey)
	}
	if len(raw) > maxResponseBodyBytes {
		return nil, latency, &ConnectionError{
			Category: ConnectionErrProviderError,
			Message:  fmt.Sprintf("Model provider response exceeded %d bytes.", maxResponseBodyBytes),
		}
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, latency, classifyHTTPStatusError(resp.StatusCode, raw, model, apiKey)
	}
	return raw, latency, nil
}

func classifyTransportError(ctx context.Context, err error, apiKey string) *ConnectionError {
	redacted := redactError(err, apiKey)
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return &ConnectionError{
			Category: ConnectionErrTimeout,
			Message:  "Connection timed out while contacting the model provider.",
			Err:      redacted,
		}
	}
	return &ConnectionError{
		Category: ConnectionErrUnreachable,
		Message:  fmt.Sprintf("Could not reach model provider: %v", redacted),
		Err:      redacted,
	}
}

func classifyHTTPStatusError(statusCode int, body []byte, model, apiKey string) *ConnectionError {
	return classifyHTTPStatusDetail(statusCode, formatProviderErrorDetail(body, apiKey), model)
}

func classifyHTTPStatusDetail(statusCode int, detail, model string) *ConnectionError {
	withDetail := func(base string) string {
		if detail != "" {
			return base + ": " + detail
		}
		return base + "."
	}

	switch statusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return &ConnectionError{
			Category: ConnectionErrAuthFailed,
			Message:  withDetail(fmt.Sprintf("Authentication failed (HTTP %d)", statusCode)),
		}
	case http.StatusNotFound:
		return &ConnectionError{
			Category: ConnectionErrModelNotFound,
			Message:  withDetail(fmt.Sprintf("Model %q was not found (HTTP 404)", model)),
		}
	case http.StatusBadRequest:
		if strings.Contains(strings.ToLower(detail), "model") {
			return &ConnectionError{
				Category: ConnectionErrModelNotFound,
				Message:  withDetail(fmt.Sprintf("Model %q is not supported (HTTP 400)", model)),
			}
		}
		return &ConnectionError{
			Category: ConnectionErrProviderError,
			Message:  withDetail(fmt.Sprintf("Model provider rejected the request (HTTP %d)", statusCode)),
		}
	case http.StatusTooManyRequests:
		return &ConnectionError{
			Category: ConnectionErrRateLimited,
			Message:  withDetail("Rate limited by model provider (HTTP 429)"),
		}
	default:
		return &ConnectionError{
			Category: ConnectionErrProviderError,
			Message:  withDetail(fmt.Sprintf("Model provider returned HTTP %d", statusCode)),
		}
	}
}

type providerStatusError struct {
	StatusCode int
	Detail     string
	Model      string
}

func (e *providerStatusError) Error() string {
	if e.Detail != "" {
		return fmt.Sprintf("model provider returned status %d: %s", e.StatusCode, e.Detail)
	}
	return fmt.Sprintf("model provider returned status %d", e.StatusCode)
}

// ClassifyError maps a runtime provider error (from provider resolution or a model call) into a
// secret-safe ConnectionError with a machine-readable category and actionable message.
func ClassifyError(err error) *ConnectionError {
	if err == nil {
		return nil
	}
	var connErr *ConnectionError
	if errors.As(err, &connErr) {
		return connErr
	}
	if errors.Is(err, ErrInvalidProviderConfig) {
		return &ConnectionError{
			Category: ConnectionErrInvalidConfig,
			Message:  err.Error(),
			Err:      err,
		}
	}
	if errors.Is(err, ErrSecretUnavailable) || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		return &ConnectionError{
			Category: ConnectionErrSecretUnavailable,
			Message:  fmt.Sprintf("API key secret is unavailable: %v", err),
			Err:      err,
		}
	}
	if errors.Is(err, ErrResponseTruncated) {
		return &ConnectionError{
			Category: ConnectionErrTruncated,
			Message:  "The model's reply was cut off before it finished. Turn off thinking for this model, or choose a smaller or faster model.",
			Err:      err,
		}
	}
	var statusErr *providerStatusError
	if errors.As(err, &statusErr) {
		classified := classifyHTTPStatusDetail(statusErr.StatusCode, statusErr.Detail, statusErr.Model)
		classified.Err = err
		return classified
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return &ConnectionError{
			Category: ConnectionErrTimeout,
			Message:  "Connection timed out while contacting the model provider.",
			Err:      err,
		}
	}
	var urlErr *url.Error
	if errors.As(err, &netErr) || errors.As(err, &urlErr) {
		return &ConnectionError{
			Category: ConnectionErrUnreachable,
			Message:  fmt.Sprintf("Could not reach model provider: %v", err),
			Err:      err,
		}
	}
	return &ConnectionError{
		Category: ConnectionErrProviderError,
		Message:  "Model provider returned an unexpected error.",
		Err:      err,
	}
}
