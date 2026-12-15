package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTestConnectionOpenAICompatiblePass(t *testing.T) {
	t.Setenv("TEST_OPENAI_CONN_KEY", "sk-openai-secret-12345")

	var gotPath, gotAuth string
	var gotReq map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"gpt-4o-mini-2024-07-18","choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer server.Close()

	cfg := ProviderConfig{
		Provider: "openai",
		BaseURL:  server.URL + "/v1",
		Model:    "gpt-4o-mini",
		APIKey:   "env:TEST_OPENAI_CONN_KEY",
	}

	res, err := TestConnection(context.Background(), cfg, server.Client())
	if err != nil {
		t.Fatalf("TestConnection() error = %v", err)
	}
	if gotPath != "/v1/chat/completions" {
		t.Errorf("request path = %q, want %q", gotPath, "/v1/chat/completions")
	}
	if gotAuth != "Bearer sk-openai-secret-12345" {
		t.Errorf("Authorization header = %q, want Bearer token", gotAuth)
	}
	if maxTok, ok := gotReq["max_tokens"].(float64); !ok || maxTok < 1 || maxTok > 16 {
		t.Errorf("max_tokens = %v, want small positive integer", gotReq["max_tokens"])
	}
	if _, hasRespFmt := gotReq["response_format"]; hasRespFmt {
		t.Errorf("response_format should not be sent on TestConnection")
	}
	if res.Model != "gpt-4o-mini-2024-07-18" {
		t.Errorf("Model = %q, want %q", res.Model, "gpt-4o-mini-2024-07-18")
	}
	if res.Latency < 0 {
		t.Errorf("Latency = %v, want >= 0", res.Latency)
	}
}

func TestTestConnectionAnthropicPass(t *testing.T) {
	t.Setenv("TEST_ANTHROPIC_CONN_KEY", "sk-ant-secret-98765")

	var gotPath, gotAPIKey, gotVersion string
	var gotReq map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAPIKey = r.Header.Get("x-api-key")
		gotVersion = r.Header.Get("anthropic-version")
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"claude-3-5-haiku-latest","content":[{"type":"text","text":"ok"}]}`))
	}))
	defer server.Close()

	cfg := ProviderConfig{
		Provider: "anthropic",
		BaseURL:  server.URL + "/v1",
		Model:    "claude-3-5-haiku-latest",
		APIKey:   "env:TEST_ANTHROPIC_CONN_KEY",
	}

	res, err := TestConnection(context.Background(), cfg, server.Client())
	if err != nil {
		t.Fatalf("TestConnection() error = %v", err)
	}
	if gotPath != "/v1/messages" {
		t.Errorf("request path = %q, want %q", gotPath, "/v1/messages")
	}
	if gotAPIKey != "sk-ant-secret-98765" {
		t.Errorf("x-api-key header = %q, want secret", gotAPIKey)
	}
	if gotVersion != anthropicAPIVersion {
		t.Errorf("anthropic-version = %q, want %q", gotVersion, anthropicAPIVersion)
	}
	if maxTok, ok := gotReq["max_tokens"].(float64); !ok || maxTok < 1 || maxTok > 16 {
		t.Errorf("max_tokens = %v, want small positive integer", gotReq["max_tokens"])
	}
	if res.Model != "claude-3-5-haiku-latest" {
		t.Errorf("Model = %q, want %q", res.Model, "claude-3-5-haiku-latest")
	}
}

func TestTestConnectionInvalidConfig(t *testing.T) {
	cfg := ProviderConfig{
		Provider: "openai",
		BaseURL:  "not-a-url",
		Model:    "gpt-4o-mini",
		APIKey:   "env:ANY",
	}
	_, err := TestConnection(context.Background(), cfg, nil)
	var connErr *ConnectionError
	if !errors.As(err, &connErr) {
		t.Fatalf("err = %v, want *ConnectionError", err)
	}
	if connErr.Category != ConnectionErrInvalidConfig {
		t.Errorf("Category = %q, want %q", connErr.Category, ConnectionErrInvalidConfig)
	}
	if !errors.Is(err, ErrInvalidProviderConfig) {
		t.Errorf("err = %v, want wrapping ErrInvalidProviderConfig", err)
	}
}

func TestTestConnectionSecretUnavailable(t *testing.T) {
	t.Run("unset env var", func(t *testing.T) {
		cfg := ProviderConfig{
			Provider: "openai",
			BaseURL:  "https://api.openai.com/v1",
			Model:    "gpt-4o-mini",
			APIKey:   "env:UNSET_TEST_CONN_VAR_XYZ",
		}
		_, err := TestConnection(context.Background(), cfg, nil)
		var connErr *ConnectionError
		if !errors.As(err, &connErr) {
			t.Fatalf("err = %v, want *ConnectionError", err)
		}
		if connErr.Category != ConnectionErrSecretUnavailable {
			t.Errorf("Category = %q, want %q", connErr.Category, ConnectionErrSecretUnavailable)
		}
	})

	t.Run("unreadable file", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "does-not-exist")
		cfg := ProviderConfig{
			Provider: "openai",
			BaseURL:  "https://api.openai.com/v1",
			Model:    "gpt-4o-mini",
			APIKey:   SecretRef("file:" + missing),
		}
		_, err := TestConnection(context.Background(), cfg, nil)
		var connErr *ConnectionError
		if !errors.As(err, &connErr) {
			t.Fatalf("err = %v, want *ConnectionError", err)
		}
		if connErr.Category != ConnectionErrSecretUnavailable {
			t.Errorf("Category = %q, want %q", connErr.Category, ConnectionErrSecretUnavailable)
		}
	})
}

func TestTestConnectionHTTPStatusFailuresAndRedaction(t *testing.T) {
	const secret = "sk-super-secret-value-999"
	t.Setenv("TEST_FAIL_CONN_KEY", secret)

	cases := []struct {
		name         string
		status       int
		body         string
		wantCategory ConnectionErrorCategory
	}{
		{
			name:         "401 unauthorized with echoed secret",
			status:       http.StatusUnauthorized,
			body:         `{"error":{"message":"Incorrect API key provided: ` + secret + `"}}`,
			wantCategory: ConnectionErrAuthFailed,
		},
		{
			name:         "403 forbidden",
			status:       http.StatusForbidden,
			body:         `{"error":{"message":"Forbidden"}}`,
			wantCategory: ConnectionErrAuthFailed,
		},
		{
			name:         "404 model not found",
			status:       http.StatusNotFound,
			body:         `{"error":{"message":"The model does not exist"}}`,
			wantCategory: ConnectionErrModelNotFound,
		},
		{
			name:         "400 unsupported model",
			status:       http.StatusBadRequest,
			body:         `{"error":{"message":"Invalid model specified"}}`,
			wantCategory: ConnectionErrModelNotFound,
		},
		{
			name:         "429 rate limited",
			status:       http.StatusTooManyRequests,
			body:         `{"error":{"message":"Rate limit reached"}}`,
			wantCategory: ConnectionErrRateLimited,
		},
		{
			name:         "500 server error",
			status:       http.StatusInternalServerError,
			body:         `{"error":{"message":"Internal error"}}`,
			wantCategory: ConnectionErrProviderError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			cfg := ProviderConfig{
				Provider: "openai",
				BaseURL:  server.URL + "/v1",
				Model:    "gpt-4o-mini",
				APIKey:   "env:TEST_FAIL_CONN_KEY",
			}

			_, err := TestConnection(context.Background(), cfg, server.Client())
			var connErr *ConnectionError
			if !errors.As(err, &connErr) {
				t.Fatalf("err = %v, want *ConnectionError", err)
			}
			if connErr.Category != tc.wantCategory {
				t.Errorf("Category = %q, want %q (err=%v)", connErr.Category, tc.wantCategory, err)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("error leaked secret: %q", err.Error())
			}
		})
	}
}

func TestTestConnectionTimeout(t *testing.T) {
	t.Setenv("TEST_TIMEOUT_CONN_KEY", "sk-timeout-key")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer server.Close()

	cfg := ProviderConfig{
		Provider: "openai",
		BaseURL:  server.URL + "/v1",
		Model:    "gpt-4o-mini",
		APIKey:   "env:TEST_TIMEOUT_CONN_KEY",
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	_, err := TestConnection(ctx, cfg, server.Client())
	var connErr *ConnectionError
	if !errors.As(err, &connErr) {
		t.Fatalf("err = %v, want *ConnectionError", err)
	}
	if connErr.Category != ConnectionErrTimeout {
		t.Errorf("Category = %q, want %q (err=%v)", connErr.Category, ConnectionErrTimeout, err)
	}
}

func TestTestConnectionUnreachable(t *testing.T) {
	t.Setenv("TEST_UNREACHABLE_CONN_KEY", "sk-unreachable-key")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	baseURL := server.URL + "/v1"
	client := server.Client()
	server.Close()

	cfg := ProviderConfig{
		Provider: "openai",
		BaseURL:  baseURL,
		Model:    "gpt-4o-mini",
		APIKey:   "env:TEST_UNREACHABLE_CONN_KEY",
	}

	_, err := TestConnection(context.Background(), cfg, client)
	var connErr *ConnectionError
	if !errors.As(err, &connErr) {
		t.Fatalf("err = %v, want *ConnectionError", err)
	}
	if connErr.Category != ConnectionErrUnreachable {
		t.Errorf("Category = %q, want %q (err=%v)", connErr.Category, ConnectionErrUnreachable, err)
	}
}

func TestTestConnectionCustomProviderWithoutAPIKey(t *testing.T) {
	var gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"chat","choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer server.Close()

	cfg := ProviderConfig{
		Provider: "custom",
		BaseURL:  server.URL + "/v1",
		Model:    "chat",
		APIKey:   "",
	}

	res, err := TestConnection(context.Background(), cfg, server.Client())
	if err != nil {
		t.Fatalf("TestConnection without API key: %v", err)
	}
	if gotAuth != "" {
		t.Errorf("Authorization header = %q, want empty", gotAuth)
	}
	if res.Model != "chat" {
		t.Errorf("Model = %q, want chat", res.Model)
	}
}

func TestOpenAICompatibleProviderCustomWithoutAPIKey(t *testing.T) {
	var gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"kind\":\"confirm_plan\"}"}}]}`))
	}))
	defer server.Close()

	p, err := NewOpenAICompatibleProvider(ProviderConfig{
		Provider: "custom",
		BaseURL:  server.URL + "/v1",
		Model:    "chat",
		APIKey:   "",
	}, server.Client())
	if err != nil {
		t.Fatalf("NewOpenAICompatibleProvider: %v", err)
	}

	intent, err := p.ClassifyIntent(context.Background(), IntentRequest{Message: "confirm"})
	if err != nil {
		t.Fatalf("ClassifyIntent: %v", err)
	}
	if gotAuth != "" {
		t.Errorf("Authorization header = %q, want empty", gotAuth)
	}
	if intent.Kind != IntentConfirmPlan {
		t.Errorf("intent.Kind = %q, want confirm_plan", intent.Kind)
	}
}

func TestClassifyError(t *testing.T) {
	t.Run("secret unavailable", func(t *testing.T) {
		err := ClassifyError(ErrSecretUnavailable)
		if err.Category != ConnectionErrSecretUnavailable {
			t.Fatalf("Category = %q, want %q", err.Category, ConnectionErrSecretUnavailable)
		}
	})
	t.Run("http 404 model not found", func(t *testing.T) {
		err := ClassifyError(&providerStatusError{StatusCode: http.StatusNotFound, Detail: "model chat not found", Model: "chat"})
		if err.Category != ConnectionErrModelNotFound {
			t.Fatalf("Category = %q, want %q", err.Category, ConnectionErrModelNotFound)
		}
		if !strings.Contains(err.Error(), "chat") {
			t.Fatalf("Message = %q, want model name", err.Error())
		}
	})
	t.Run("unclassified error does not leak raw text", func(t *testing.T) {
		err := ClassifyError(errors.New("raw secret sk-do-not-leak"))
		if err.Category != ConnectionErrProviderError {
			t.Fatalf("Category = %q, want %q", err.Category, ConnectionErrProviderError)
		}
		if strings.Contains(err.Error(), "sk-do-not-leak") {
			t.Fatalf("ClassifyError leaked raw text: %q", err.Error())
		}
	})
}
