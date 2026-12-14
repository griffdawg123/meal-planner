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

func TestNewOpenAICompatibleProvider_RejectsInvalidConfig(t *testing.T) {
	_, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{
		BaseURL: "https://user:pass@api.example.com/v1",
		Model:   "gpt-4o-mini",
		APIKey:  llm.SecretRef("env:TEST_OPENAI_KEY"),
	}, nil)
	if !errors.Is(err, llm.ErrInvalidProviderConfig) {
		t.Fatalf("got err %v, want %v", err, llm.ErrInvalidProviderConfig)
	}
}

func TestOpenAICompatibleProvider_GenerateRecipe(t *testing.T) {
	const apiKey = "sk-test-recipe-secret-12345"
	t.Setenv("TEST_OPENAI_KEY", apiKey)

	var gotMethod, gotPath, gotAuth, gotContentType string
	var gotReq struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		ResponseFormat struct {
			Type string `json:"type"`
		} `json:"response_format"`
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotContentType = r.Header.Get("Content-Type")
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"choices": [{
				"message": {
					"role": "assistant",
					"content": "{\"title\":\"Mushroom Risotto\",\"portions\":3,\"ingredients\":[{\"name\":\"arborio rice\",\"quantity\":300,\"unit\":\"g\"},{\"name\":\"mushrooms\",\"quantity\":250,\"unit\":\"g\"}],\"steps\":[\"Saute mushrooms.\",\"Simmer rice with broth.\"],\"satisfies\":[\"vegetarian\"],\"conflicts\":[]}"
				}
			}]
		}`))
	}))
	defer server.Close()

	provider, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{
		BaseURL: server.URL + "/v1/",
		Model:   "gpt-4o-mini",
		APIKey:  llm.SecretRef("env:TEST_OPENAI_KEY"),
	}, server.Client())
	if err != nil {
		t.Fatalf("NewOpenAICompatibleProvider: %v", err)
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
	if gotPath != "/v1/chat/completions" {
		t.Errorf("path = %q, want /v1/chat/completions", gotPath)
	}
	if gotAuth != "Bearer "+apiKey {
		t.Errorf("Authorization header = %q, want Bearer token", gotAuth)
	}
	if gotContentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", gotContentType)
	}
	if gotReq.Model != "gpt-4o-mini" {
		t.Errorf("model = %q, want gpt-4o-mini", gotReq.Model)
	}
	if gotReq.ResponseFormat.Type != "json_object" {
		t.Errorf("response_format.type = %q, want json_object", gotReq.ResponseFormat.Type)
	}
	if len(gotReq.Messages) != 2 {
		t.Fatalf("len(messages) = %d, want 2", len(gotReq.Messages))
	}
	userMsg := gotReq.Messages[1].Content
	for _, want := range []string{"Mushroom Risotto", "Portions: 3", "peanuts", "vegetarian"} {
		if !strings.Contains(userMsg, want) {
			t.Errorf("user prompt missing %q: %s", want, userMsg)
		}
	}
	if recipe.Title != "Mushroom Risotto" || recipe.Portions != 3 || len(recipe.Ingredients) != 2 {
		t.Errorf("unexpected recipe: %+v", recipe)
	}
}

func TestOpenAICompatibleProvider_ClassifyIntent_CodeFencedJSON(t *testing.T) {
	const apiKey = "sk-test-intent-secret-67890"
	t.Setenv("TEST_OPENAI_INTENT_KEY", apiKey)

	var gotUserPrompt string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if len(req.Messages) == 2 {
			gotUserPrompt = req.Messages[1].Content
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"choices": [{
				"message": {
					"role": "assistant",
					"content": "` + "```json\\n{\\\"kind\\\":\\\"mark_away\\\",\\\"member_id\\\":\\\"m-alice\\\",\\\"nights\\\":[\\\"2026-12-16\\\"]}\\n```" + `"
				}
			}]
		}`))
	}))
	defer server.Close()

	provider, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{
		BaseURL: server.URL + "/v1",
		Model:   "llama3.1",
		APIKey:  llm.SecretRef("env:TEST_OPENAI_INTENT_KEY"),
	}, server.Client())
	if err != nil {
		t.Fatalf("NewOpenAICompatibleProvider: %v", err)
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

func TestOpenAICompatibleProvider_SecretRotationAndMissingSecret(t *testing.T) {
	secretFile := filepath.Join(t.TempDir(), "api_key")
	if err := os.WriteFile(secretFile, []byte("sk-first-key\n"), 0o600); err != nil {
		t.Fatalf("write secret file: %v", err)
	}

	var seenAuth []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = append(seenAuth, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"{\"kind\":\"confirm_plan\"}"}}]}`))
	}))
	defer server.Close()

	provider, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{
		BaseURL: server.URL + "/v1",
		Model:   "gpt-4o-mini",
		APIKey:  llm.SecretRef("file:" + secretFile),
	}, server.Client())
	if err != nil {
		t.Fatalf("NewOpenAICompatibleProvider: %v", err)
	}

	if _, err := provider.ClassifyIntent(context.Background(), llm.IntentRequest{Message: "looks good"}); err != nil {
		t.Fatalf("first ClassifyIntent: %v", err)
	}
	if err := os.WriteFile(secretFile, []byte("sk-rotated-key\n"), 0o600); err != nil {
		t.Fatalf("rotate secret file: %v", err)
	}
	if _, err := provider.ClassifyIntent(context.Background(), llm.IntentRequest{Message: "looks good"}); err != nil {
		t.Fatalf("second ClassifyIntent: %v", err)
	}

	if len(seenAuth) != 2 || seenAuth[0] != "Bearer sk-first-key" || seenAuth[1] != "Bearer sk-rotated-key" {
		t.Fatalf("seen Authorization headers = %v, want first then rotated key", seenAuth)
	}

	// Empty secret must fail with ErrSecretUnavailable before making any HTTP call.
	if err := os.WriteFile(secretFile, []byte("   \n"), 0o600); err != nil {
		t.Fatalf("clear secret file: %v", err)
	}
	_, err = provider.ClassifyIntent(context.Background(), llm.IntentRequest{Message: "looks good"})
	if !errors.Is(err, llm.ErrSecretUnavailable) {
		t.Fatalf("got err %v, want %v", err, llm.ErrSecretUnavailable)
	}
	if len(seenAuth) != 2 {
		t.Fatalf("expected no HTTP call when secret is empty, got %d calls", len(seenAuth))
	}
}

func TestOpenAICompatibleProvider_NoCredentialLeakageInErrors(t *testing.T) {
	const secret = "sk-super-secret-do-not-leak-99999"
	t.Setenv("TEST_LEAK_KEY", secret)

	t.Run("provider echoes secret in JSON error body", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"Incorrect API key provided: ` + secret + `"}}`))
		}))
		defer server.Close()

		provider, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{
			BaseURL: server.URL + "/v1",
			Model:   "gpt-4o-mini",
			APIKey:  llm.SecretRef("env:TEST_LEAK_KEY"),
		}, server.Client())
		if err != nil {
			t.Fatalf("NewOpenAICompatibleProvider: %v", err)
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
				return nil, errors.New("proxy rejected token " + secret)
			}),
		}
		provider, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{
			BaseURL: "https://api.example.com/v1",
			Model:   "gpt-4o-mini",
			APIKey:  llm.SecretRef("env:TEST_LEAK_KEY"),
		}, client)
		if err != nil {
			t.Fatalf("NewOpenAICompatibleProvider: %v", err)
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

func TestOpenAICompatibleProvider_MalformedResponses(t *testing.T) {
	t.Setenv("TEST_MALFORMED_KEY", "sk-test-malformed")

	cases := []struct {
		name string
		body string
	}{
		{name: "invalid envelope JSON", body: `{not json`},
		{name: "no choices", body: `{"choices":[]}`},
		{name: "empty content", body: `{"choices":[{"message":{"role":"assistant","content":"   "}}]}`},
		{name: "invalid model JSON", body: `{"choices":[{"message":{"role":"assistant","content":"not a json object"}}]}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			provider, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{
				BaseURL: server.URL + "/v1",
				Model:   "gpt-4o-mini",
				APIKey:  llm.SecretRef("env:TEST_MALFORMED_KEY"),
			}, server.Client())
			if err != nil {
				t.Fatalf("NewOpenAICompatibleProvider: %v", err)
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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
