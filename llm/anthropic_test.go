package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/llm"
)

func TestNewAnthropicProvider_RejectsInvalidConfig(t *testing.T) {
	_, err := llm.NewAnthropicProvider(llm.ProviderConfig{
		BaseURL: "https://user:pass@api.anthropic.com/v1",
		Model:   "claude-sonnet-4-5",
		APIKey:  llm.SecretRef("env:TEST_ANTHROPIC_KEY"),
	}, nil)
	if !errors.Is(err, llm.ErrInvalidProviderConfig) {
		t.Fatalf("got err %v, want %v", err, llm.ErrInvalidProviderConfig)
	}
}

func TestAnthropicProvider_GenerateRecipe(t *testing.T) {
	const apiKey = "sk-ant-test-recipe-secret-12345"
	t.Setenv("TEST_ANTHROPIC_KEY", apiKey)

	var gotMethod, gotPath, gotAPIKey, gotVersion, gotAuth, gotContentType string
	var gotReq struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		System    string `json:"system"`
		Messages  []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAPIKey = r.Header.Get("x-api-key")
		gotVersion = r.Header.Get("anthropic-version")
		gotAuth = r.Header.Get("Authorization")
		gotContentType = r.Header.Get("Content-Type")
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "msg_01abc",
			"type": "message",
			"role": "assistant",
			"content": [{
				"type": "text",
				"text": "{\"title\":\"Mushroom Risotto\",\"portions\":3,\"ingredients\":[{\"name\":\"arborio rice\",\"quantity\":300,\"unit\":\"g\"},{\"name\":\"mushrooms\",\"quantity\":250,\"unit\":\"g\"}],\"steps\":[\"Saute mushrooms.\",\"Simmer rice with broth.\"],\"satisfies\":[\"vegetarian\"],\"conflicts\":[]}"
			}]
		}`))
	}))
	defer server.Close()

	provider, err := llm.NewAnthropicProvider(llm.ProviderConfig{
		BaseURL: server.URL + "/v1/",
		Model:   "claude-sonnet-4-5",
		APIKey:  llm.SecretRef("env:TEST_ANTHROPIC_KEY"),
	}, server.Client())
	if err != nil {
		t.Fatalf("NewAnthropicProvider: %v", err)
	}

	req := llm.RecipeRequest{
		Dinner: household.DraftDinner{
			Night:       "2026-12-15",
			Title:       "Mushroom Risotto",
			Description: "Creamy risotto with wild mushrooms",
		},
		Portions: 3,
		HardConstraints: []household.Preference{
			{Category: household.Allergy, Kind: household.Hard, Value: "peanuts"},
		},
		SoftPreferences: []household.WeightedPreference{
			{
				Preference: household.Preference{Category: household.DietaryRestriction, Kind: household.Soft, Value: "vegetarian"},
				Weight:     2.0,
			},
		},
	}

	recipe, err := provider.GenerateRecipe(context.Background(), req)
	if err != nil {
		t.Fatalf("GenerateRecipe: %v", err)
	}
	if err := llm.ValidateRecipe(req, recipe); err != nil {
		t.Fatalf("ValidateRecipe: %v", err)
	}

	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if gotPath != "/v1/messages" {
		t.Errorf("path = %q, want /v1/messages", gotPath)
	}
	if gotAPIKey != apiKey {
		t.Errorf("x-api-key header = %q, want %q", gotAPIKey, apiKey)
	}
	if gotVersion != "2023-06-01" {
		t.Errorf("anthropic-version header = %q, want 2023-06-01", gotVersion)
	}
	if gotAuth != "" {
		t.Errorf("Authorization header = %q, want empty", gotAuth)
	}
	if gotContentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", gotContentType)
	}
	if gotReq.Model != "claude-sonnet-4-5" {
		t.Errorf("model = %q, want claude-sonnet-4-5", gotReq.Model)
	}
	if gotReq.MaxTokens <= 0 {
		t.Errorf("max_tokens = %d, want > 0", gotReq.MaxTokens)
	}
	if gotReq.System == "" {
		t.Error("system prompt is empty")
	}
	if len(gotReq.Messages) != 1 || gotReq.Messages[0].Role != "user" {
		t.Fatalf("messages = %+v, want single user message", gotReq.Messages)
	}
	userMsg := gotReq.Messages[0].Content
	for _, want := range []string{"Mushroom Risotto", "Portions: 3", "peanuts", "vegetarian"} {
		if !strings.Contains(userMsg, want) {
			t.Errorf("user prompt missing %q: %s", want, userMsg)
		}
	}
	if recipe.Title != "Mushroom Risotto" || recipe.Portions != 3 || len(recipe.Ingredients) != 2 {
		t.Errorf("unexpected recipe: %+v", recipe)
	}
}

func TestAnthropicProvider_ClassifyIntent_CodeFencedAndNonTextBlocks(t *testing.T) {
	const apiKey = "sk-ant-test-intent-secret-67890"
	t.Setenv("TEST_ANTHROPIC_INTENT_KEY", apiKey)

	var gotUserPrompt string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if len(req.Messages) == 1 {
			gotUserPrompt = req.Messages[0].Content
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "msg_02def",
			"type": "message",
			"role": "assistant",
			"content": [
				{"type": "thinking", "thinking": "Alice says she is out Wednesday."},
				{"type": "text", "text": "` + "```json\\n{\\\"kind\\\":\\\"mark_away\\\",\\\"member_id\\\":\\\"m-alice\\\",\\\"nights\\\":[\\\"2026-12-16\\\"]}\\n```" + `"}
			]
		}`))
	}))
	defer server.Close()

	provider, err := llm.NewAnthropicProvider(llm.ProviderConfig{
		BaseURL: server.URL + "/v1",
		Model:   "claude-haiku-4-5",
		APIKey:  llm.SecretRef("env:TEST_ANTHROPIC_INTENT_KEY"),
	}, server.Client())
	if err != nil {
		t.Fatalf("NewAnthropicProvider: %v", err)
	}

	alice := household.Member{ID: "m-alice", Name: "Alice"}
	bob := household.Member{ID: "m-bob", Name: "Bob"}
	req := llm.IntentRequest{
		Message: "I'm out on Wednesday",
		Sender:  alice,
		Members: []household.Member{alice, bob},
		Today:   "2026-12-14",
	}

	intent, err := provider.ClassifyIntent(context.Background(), req)
	if err != nil {
		t.Fatalf("ClassifyIntent: %v", err)
	}
	if err := llm.ValidateIntent(req, intent); err != nil {
		t.Fatalf("ValidateIntent: %v", err)
	}
	if intent.Kind != llm.IntentMarkAway || intent.MemberID != "m-alice" || len(intent.Nights) != 1 || intent.Nights[0] != "2026-12-16" {
		t.Errorf("unexpected intent: %+v", intent)
	}
	for _, want := range []string{"2026-12-14", "Alice", "m-alice", "Bob", "I'm out on Wednesday"} {
		if !strings.Contains(gotUserPrompt, want) {
			t.Errorf("user prompt missing %q: %s", want, gotUserPrompt)
		}
	}
}

func TestAnthropicProvider_SecretRotationAndMissingSecret(t *testing.T) {
	secretFile := filepath.Join(t.TempDir(), "api_key")
	if err := os.WriteFile(secretFile, []byte("sk-ant-first-key\n"), 0o600); err != nil {
		t.Fatalf("write secret file: %v", err)
	}

	var seenKeys []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenKeys = append(seenKeys, r.Header.Get("x-api-key"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"{\"kind\":\"confirm_plan\"}"}]}`))
	}))
	defer server.Close()

	provider, err := llm.NewAnthropicProvider(llm.ProviderConfig{
		BaseURL: server.URL + "/v1",
		Model:   "claude-sonnet-4-5",
		APIKey:  llm.SecretRef("file:" + secretFile),
	}, server.Client())
	if err != nil {
		t.Fatalf("NewAnthropicProvider: %v", err)
	}

	if _, err := provider.ClassifyIntent(context.Background(), llm.IntentRequest{Message: "looks good"}); err != nil {
		t.Fatalf("first ClassifyIntent: %v", err)
	}
	if err := os.WriteFile(secretFile, []byte("sk-ant-rotated-key\n"), 0o600); err != nil {
		t.Fatalf("rotate secret file: %v", err)
	}
	if _, err := provider.ClassifyIntent(context.Background(), llm.IntentRequest{Message: "looks good"}); err != nil {
		t.Fatalf("second ClassifyIntent: %v", err)
	}

	if len(seenKeys) != 2 || seenKeys[0] != "sk-ant-first-key" || seenKeys[1] != "sk-ant-rotated-key" {
		t.Fatalf("seen x-api-key headers = %v, want first then rotated key", seenKeys)
	}

	// Empty secret must fail with ErrSecretUnavailable before making any HTTP call.
	if err := os.WriteFile(secretFile, []byte("   \n"), 0o600); err != nil {
		t.Fatalf("clear secret file: %v", err)
	}
	_, err = provider.ClassifyIntent(context.Background(), llm.IntentRequest{Message: "looks good"})
	if !errors.Is(err, llm.ErrSecretUnavailable) {
		t.Fatalf("got err %v, want %v", err, llm.ErrSecretUnavailable)
	}
	if len(seenKeys) != 2 {
		t.Fatalf("expected no HTTP call when secret is empty, got %d calls", len(seenKeys))
	}
}

func TestAnthropicProvider_NoCredentialLeakageInErrors(t *testing.T) {
	const secret = "sk-ant-super-secret-do-not-leak-99999"
	t.Setenv("TEST_ANTHROPIC_LEAK_KEY", secret)

	t.Run("provider echoes secret in Anthropic JSON error body", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key: ` + secret + `"}}`))
		}))
		defer server.Close()

		provider, err := llm.NewAnthropicProvider(llm.ProviderConfig{
			BaseURL: server.URL + "/v1",
			Model:   "claude-sonnet-4-5",
			APIKey:  llm.SecretRef("env:TEST_ANTHROPIC_LEAK_KEY"),
		}, server.Client())
		if err != nil {
			t.Fatalf("NewAnthropicProvider: %v", err)
		}

		_, err = provider.ClassifyIntent(context.Background(), llm.IntentRequest{Message: "hi"})
		if err == nil {
			t.Fatal("expected error on 401")
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaked API key: %v", err)
		}
		if !strings.Contains(err.Error(), "status 401") || !strings.Contains(err.Error(), "[REDACTED]") {
			t.Fatalf("unexpected error text: %v", err)
		}
	})

	t.Run("transport error containing secret is redacted", func(t *testing.T) {
		client := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return nil, errors.New("proxy rejected x-api-key " + secret)
			}),
		}
		provider, err := llm.NewAnthropicProvider(llm.ProviderConfig{
			BaseURL: "https://api.anthropic.com/v1",
			Model:   "claude-sonnet-4-5",
			APIKey:  llm.SecretRef("env:TEST_ANTHROPIC_LEAK_KEY"),
		}, client)
		if err != nil {
			t.Fatalf("NewAnthropicProvider: %v", err)
		}

		_, err = provider.GenerateRecipe(context.Background(), llm.RecipeRequest{Portions: 2})
		if err == nil {
			t.Fatal("expected transport error")
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("transport error leaked API key: %v", err)
		}
	})
}

func TestAnthropicProvider_MalformedResponses(t *testing.T) {
	t.Setenv("TEST_ANTHROPIC_MALFORMED_KEY", "sk-ant-test-malformed")

	cases := []struct {
		name string
		body string
	}{
		{name: "invalid envelope JSON", body: `{not json`},
		{name: "no content blocks", body: `{"content":[]}`},
		{name: "only non-text content blocks", body: `{"content":[{"type":"tool_use","id":"t1"}]}`},
		{name: "empty text content", body: `{"content":[{"type":"text","text":"   "}]}`},
		{name: "invalid model JSON", body: `{"content":[{"type":"text","text":"not a json object"}]}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			provider, err := llm.NewAnthropicProvider(llm.ProviderConfig{
				BaseURL: server.URL + "/v1",
				Model:   "claude-sonnet-4-5",
				APIKey:  llm.SecretRef("env:TEST_ANTHROPIC_MALFORMED_KEY"),
			}, server.Client())
			if err != nil {
				t.Fatalf("NewAnthropicProvider: %v", err)
			}

			_, err = provider.ClassifyIntent(context.Background(), llm.IntentRequest{Message: "hi"})
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if errors.Is(err, llm.ErrInvalidResponse) {
				t.Fatalf("adapter must not return ErrInvalidResponse directly: %v", err)
			}
		})
	}
}
