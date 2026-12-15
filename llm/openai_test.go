package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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

func TestOpenAICompatibleProvider_DisablesQwenThinkingForLocalProviders(t *testing.T) {
	alice := household.Member{ID: "m-alice", Name: "Alice"}
	intentReq := llm.IntentRequest{Message: "what's for dinner tonight", Sender: alice, Members: []household.Member{alice}, Today: "2026-12-15"}

	type captured struct {
		raw     map[string]json.RawMessage
		user    string
		maxToks int
	}
	newServer := func(t *testing.T, got *captured, content string) *httptest.Server {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
				MaxTokens int `json:"max_tokens"`
			}
			data, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(data, &got.raw)
			_ = json.Unmarshal(data, &body)
			if len(body.Messages) == 2 {
				got.user = body.Messages[1].Content
			}
			got.maxToks = body.MaxTokens
			reply, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"role": "assistant", "content": content}}}})
			_, _ = w.Write(reply)
		}))
		t.Cleanup(server.Close)
		return server
	}

	t.Run("custom provider classification sends enable_thinking=false, /no_think, and a token cap", func(t *testing.T) {
		var got captured
		// An empty think block is what Qwen3 emits for /no_think when chat_template_kwargs is ignored.
		server := newServer(t, &got, "<think>\n\n</think>\n\n{\"kind\":\"unknown\"}")
		provider, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{Provider: "custom", BaseURL: server.URL + "/v1", Model: "chat"}, server.Client())
		if err != nil {
			t.Fatalf("NewOpenAICompatibleProvider: %v", err)
		}
		intent, err := provider.ClassifyIntent(context.Background(), intentReq)
		if err != nil {
			t.Fatalf("ClassifyIntent: %v", err)
		}
		if intent.Kind != llm.IntentUnknown {
			t.Errorf("intent kind = %q, want unknown", intent.Kind)
		}
		if string(got.raw["chat_template_kwargs"]) != `{"enable_thinking":false}` {
			t.Errorf("chat_template_kwargs = %s, want {\"enable_thinking\":false}", got.raw["chat_template_kwargs"])
		}
		if !strings.HasSuffix(strings.TrimSpace(got.user), "/no_think") {
			t.Errorf("user prompt does not end with /no_think: %q", got.user)
		}
		if got.maxToks < 300 || got.maxToks > 500 {
			t.Errorf("max_tokens = %d, want between 300 and 500", got.maxToks)
		}
	})

	t.Run("recipe generation disables thinking without the classification token cap", func(t *testing.T) {
		var got captured
		server := newServer(t, &got, `{"title":"Soup","portions":1,"ingredients":[{"name":"leek","quantity":1,"unit":""}],"steps":["Cook."]}`)
		provider, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{BaseURL: server.URL + "/v1", Model: "chat", APIKey: "env:UNUSED_LOCAL_KEY"}, server.Client())
		if err != nil {
			t.Fatalf("NewOpenAICompatibleProvider: %v", err)
		}
		t.Setenv("UNUSED_LOCAL_KEY", "x")
		if _, err := provider.GenerateRecipe(context.Background(), llm.RecipeRequest{Dinner: household.DraftDinner{Title: "Soup"}, Portions: 1}); err != nil {
			t.Fatalf("GenerateRecipe: %v", err)
		}
		if string(got.raw["chat_template_kwargs"]) != `{"enable_thinking":false}` {
			t.Errorf("chat_template_kwargs = %s, want {\"enable_thinking\":false}", got.raw["chat_template_kwargs"])
		}
		if _, ok := got.raw["max_tokens"]; ok {
			t.Errorf("recipe request set max_tokens = %d, want unset", got.maxToks)
		}
	})

	// OpenAI rejects request fields it does not recognize, so hosted presets get neither hint.
	// max_tokens is withheld too: OpenAI reasoning models reject it in favour of max_completion_tokens.
	for _, provider := range []string{"openai", "openrouter"} {
		t.Run(provider+" gets no Qwen-specific hints", func(t *testing.T) {
			var got captured
			server := newServer(t, &got, `{"kind":"unknown"}`)
			t.Setenv("HOSTED_KEY", "sk-hosted")
			p, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{Provider: provider, BaseURL: server.URL + "/v1", Model: "gpt-4o-mini", APIKey: "env:HOSTED_KEY"}, server.Client())
			if err != nil {
				t.Fatalf("NewOpenAICompatibleProvider: %v", err)
			}
			if _, err := p.ClassifyIntent(context.Background(), intentReq); err != nil {
				t.Fatalf("ClassifyIntent: %v", err)
			}
			if _, ok := got.raw["chat_template_kwargs"]; ok {
				t.Errorf("hosted request sent chat_template_kwargs")
			}
			if strings.Contains(got.user, "/no_think") {
				t.Errorf("hosted request user prompt contains /no_think: %q", got.user)
			}
			if _, ok := got.raw["max_tokens"]; ok {
				t.Errorf("hosted request sent max_tokens = %d", got.maxToks)
			}
		})
	}

	// A blank provider is recognised as hosted by its base URL, with or without a trailing slash.
	for _, baseURL := range []string{"https://api.openai.com/v1", "https://api.openai.com/v1/", "https://openrouter.ai/api/v1/"} {
		t.Run("blank provider at "+baseURL+" gets no hints", func(t *testing.T) {
			var got captured
			server := newServer(t, &got, `{"kind":"unknown"}`)
			t.Setenv("HOSTED_KEY", "sk-hosted")
			// The server stands in for the hosted API; only the config's base URL decides the hints.
			client := server.Client()
			target := server.URL
			client.Transport = rewriteHost{target: target, next: client.Transport}
			p, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{BaseURL: baseURL, Model: "gpt-4o-mini", APIKey: "env:HOSTED_KEY"}, client)
			if err != nil {
				t.Fatalf("NewOpenAICompatibleProvider: %v", err)
			}
			if _, err := p.ClassifyIntent(context.Background(), intentReq); err != nil {
				t.Fatalf("ClassifyIntent: %v", err)
			}
			if _, ok := got.raw["chat_template_kwargs"]; ok {
				t.Errorf("hosted request sent chat_template_kwargs")
			}
			if strings.Contains(got.user, "/no_think") {
				t.Errorf("hosted request user prompt contains /no_think: %q", got.user)
			}
		})
	}
}

func TestOpenAICompatibleProvider_ClassifyIntentReportsTruncatedReplies(t *testing.T) {
	alice := household.Member{ID: "m-alice", Name: "Alice"}
	intentReq := llm.IntentRequest{Message: "I'm away Friday", Sender: alice, Members: []household.Member{alice}, Today: "2026-12-15"}

	for _, tc := range []struct {
		name         string
		finishReason string
		content      string
	}{
		{"finish_reason length", "length", `<think>Okay, the user says they are away on Friday. Let me work out`},
		{"JSON cut off mid-object", "stop", `{"kind":"mark_away","member_id":"m-al`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reply, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"finish_reason": tc.finishReason, "message": map[string]string{"role": "assistant", "content": tc.content}}}})
				_, _ = w.Write(reply)
			}))
			defer server.Close()
			provider, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{Provider: "custom", BaseURL: server.URL + "/v1", Model: "chat"}, server.Client())
			if err != nil {
				t.Fatalf("NewOpenAICompatibleProvider: %v", err)
			}
			_, err = provider.ClassifyIntent(context.Background(), intentReq)
			if !errors.Is(err, llm.ErrResponseTruncated) {
				t.Fatalf("ClassifyIntent error = %v, want ErrResponseTruncated", err)
			}
			connErr := llm.ClassifyError(err)
			if connErr.Category != llm.ConnectionErrTruncated {
				t.Errorf("category = %q, want %q", connErr.Category, llm.ConnectionErrTruncated)
			}
			if !strings.Contains(connErr.Error(), "thinking") {
				t.Errorf("message %q does not tell the user to turn off thinking", connErr.Error())
			}
		})
	}
}

func TestOpenAICompatibleProvider_UsesConfiguredTimeout(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		case <-time.After(5 * time.Second):
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"kind\":\"unknown\"}"}}]}`))
	}))
	defer server.Close()
	defer close(release)

	// A nil client must take its timeout from the config; the 60s default would wait out the server.
	provider, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{Provider: "custom", BaseURL: server.URL + "/v1", Model: "chat", TimeoutSeconds: 1}, nil)
	if err != nil {
		t.Fatalf("NewOpenAICompatibleProvider: %v", err)
	}
	start := time.Now()
	_, err = provider.ClassifyIntent(context.Background(), llm.IntentRequest{Message: "hi", Today: "2026-12-15"})
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("ClassifyIntent took %v, want the 1s configured timeout", elapsed)
	}
	if connErr := llm.ClassifyError(err); connErr == nil || connErr.Category != llm.ConnectionErrTimeout {
		t.Fatalf("ClassifyIntent error = %v, want category timeout", err)
	}
}

// rewriteHost sends every request to target, so a test can configure a real hosted base URL.
type rewriteHost struct {
	target string
	next   http.RoundTripper
}

func (r rewriteHost) RoundTrip(req *http.Request) (*http.Response, error) {
	u, err := url.Parse(r.target)
	if err != nil {
		return nil, err
	}
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host, req.Host = u.Scheme, u.Host, u.Host
	return r.next.RoundTrip(req)
}

// writeSSE writes each chunk as a Server-Sent Events data line and flushes it, as an
// OpenAI-compatible server does with stream: true.
func writeSSE(w http.ResponseWriter, chunks ...string) {
	for _, chunk := range chunks {
		_, _ = io.WriteString(w, "data: "+chunk+"\n\n")
	}
	w.(http.Flusher).Flush()
}

func TestOpenAICompatibleProvider_StreamsReplies(t *testing.T) {
	alice := household.Member{ID: "m-alice", Name: "Alice"}
	intentReq := llm.IntentRequest{Message: "I'm away Friday", Sender: alice, Members: []household.Member{alice}, Today: "2026-12-15"}

	newStreamServer := func(t *testing.T, gotStream *json.RawMessage, chunks ...string) *httptest.Server {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]json.RawMessage
			_ = json.NewDecoder(r.Body).Decode(&body)
			if gotStream != nil {
				*gotStream = body["stream"]
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, ": keep-alive comment\n\n")
			writeSSE(w, chunks...)
		}))
		t.Cleanup(server.Close)
		return server
	}
	newProvider := func(t *testing.T, server *httptest.Server) *llm.OpenAICompatibleProvider {
		t.Helper()
		provider, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{Provider: "custom", BaseURL: server.URL + "/v1", Model: "chat"}, server.Client())
		if err != nil {
			t.Fatalf("NewOpenAICompatibleProvider: %v", err)
		}
		return provider
	}

	t.Run("joins content deltas, skips reasoning, and reports progress", func(t *testing.T) {
		var gotStream json.RawMessage
		server := newStreamServer(t, &gotStream,
			`{"choices":[{"delta":{"role":"assistant"}}]}`,
			`{"choices":[{"delta":{"reasoning_content":"Friday is the 18th."}}]}`,
			`{"choices":[{"delta":{"content":"{\"kind\":\"mark_away\","}}]}`,
			`{"choices":[{"delta":{"content":"\"member_id\":\"m-alice\","}}]}`,
			`{"choices":[{"delta":{"content":"\"nights\":[\"2026-12-18\"]}"},"finish_reason":"stop"}]}`,
			`{"choices":[],"usage":{"completion_tokens":4}}`,
			`[DONE]`,
		)
		var progress []int
		ctx := llm.WithProgress(context.Background(), func(tokens int) { progress = append(progress, tokens) })

		intent, err := newProvider(t, server).ClassifyIntent(ctx, intentReq)
		if err != nil {
			t.Fatalf("ClassifyIntent: %v", err)
		}
		if string(gotStream) != "true" {
			t.Errorf("request stream = %s, want true", gotStream)
		}
		if intent.Kind != llm.IntentMarkAway || intent.MemberID != "m-alice" || len(intent.Nights) != 1 || intent.Nights[0] != "2026-12-18" {
			t.Errorf("intent = %+v, want mark_away for m-alice on 2026-12-18", intent)
		}
		// The reasoning chunk counts as progress, though it is not part of the answer.
		if want := []int{1, 2, 3, 4}; !slices.Equal(progress, want) {
			t.Errorf("progress = %v, want %v", progress, want)
		}
	})

	t.Run("finish_reason length reports a truncated reply", func(t *testing.T) {
		server := newStreamServer(t, nil,
			`{"choices":[{"delta":{"content":"<think>Okay, the user"}}]}`,
			`{"choices":[{"delta":{},"finish_reason":"length"}]}`,
			`[DONE]`,
		)
		_, err := newProvider(t, server).ClassifyIntent(context.Background(), intentReq)
		if !errors.Is(err, llm.ErrResponseTruncated) {
			t.Fatalf("ClassifyIntent error = %v, want ErrResponseTruncated", err)
		}
	})

	t.Run("an error event fails the call with the provider's message", func(t *testing.T) {
		server := newStreamServer(t, nil,
			`{"choices":[{"delta":{"content":"{"}}]}`,
			`{"error":{"message":"model crashed mid-reply"}}`,
		)
		_, err := newProvider(t, server).ClassifyIntent(context.Background(), intentReq)
		if err == nil || !strings.Contains(err.Error(), "model crashed mid-reply") {
			t.Fatalf("ClassifyIntent error = %v, want the provider's error message", err)
		}
		if errors.Is(err, llm.ErrInvalidResponse) {
			t.Fatalf("adapter must not return ErrInvalidResponse directly: %v", err)
		}
	})
}

func TestOpenAICompatibleProvider_StreamTimeoutAppliesBetweenChunks(t *testing.T) {
	intentReq := llm.IntentRequest{Message: "hi", Today: "2026-12-15"}

	t.Run("a steady stream longer than the timeout succeeds", func(t *testing.T) {
		pieces := []string{`{`, `\"kind\"`, `:`, `\"unk`, `nown\"`, `}`}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, piece := range pieces {
				writeSSE(w, `{"choices":[{"delta":{"content":"`+piece+`"}}]}`)
				time.Sleep(300 * time.Millisecond)
			}
			writeSSE(w, `{"choices":[{"delta":{},"finish_reason":"stop"}]}`, `[DONE]`)
		}))
		defer server.Close()

		// Six chunks 300ms apart take 1.8s in all, longer than the 1s timeout, but no gap reaches it.
		provider, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{Provider: "custom", BaseURL: server.URL + "/v1", Model: "chat", TimeoutSeconds: 1}, nil)
		if err != nil {
			t.Fatalf("NewOpenAICompatibleProvider: %v", err)
		}
		start := time.Now()
		intent, err := provider.ClassifyIntent(context.Background(), intentReq)
		if err != nil {
			t.Fatalf("ClassifyIntent after %v: %v", time.Since(start), err)
		}
		if elapsed := time.Since(start); elapsed < time.Second {
			t.Fatalf("stream finished in %v; the test needs it to outlast the 1s timeout", elapsed)
		}
		if intent.Kind != llm.IntentUnknown {
			t.Errorf("intent kind = %q, want unknown", intent.Kind)
		}
	})

	t.Run("a stream that stalls times out", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			writeSSE(w, `{"choices":[{"delta":{"content":"{\"kind\":"}}]}`)
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}))
		defer server.Close()

		provider, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{Provider: "custom", BaseURL: server.URL + "/v1", Model: "chat", TimeoutSeconds: 1}, nil)
		if err != nil {
			t.Fatalf("NewOpenAICompatibleProvider: %v", err)
		}
		start := time.Now()
		_, err = provider.ClassifyIntent(context.Background(), intentReq)
		if elapsed := time.Since(start); elapsed > 4*time.Second {
			t.Fatalf("ClassifyIntent took %v, want the 1s idle timeout", elapsed)
		}
		if connErr := llm.ClassifyError(err); connErr == nil || connErr.Category != llm.ConnectionErrTimeout {
			t.Fatalf("ClassifyIntent error = %v, want category timeout", err)
		}
	})
}

func TestOpenAICompatibleProvider_StreamHasOverallDeadline(t *testing.T) {
	// A model stuck repeating itself keeps every gap short, so only an overall deadline stops it.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		writeSSE(w, `{"choices":[{"delta":{"content":"{\"title\":\"Soup\",\"steps\":["}}]}`)
		for {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(200 * time.Millisecond):
				writeSSE(w, `{"choices":[{"delta":{"content":"\"Stir.\","}}]}`)
			}
		}
	}))
	defer server.Close()

	provider, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{Provider: "custom", BaseURL: server.URL + "/v1", Model: "chat", TimeoutSeconds: 1}, nil)
	if err != nil {
		t.Fatalf("NewOpenAICompatibleProvider: %v", err)
	}
	start := time.Now()
	_, err = provider.GenerateRecipe(context.Background(), llm.RecipeRequest{Dinner: household.DraftDinner{Title: "Soup"}, Portions: 1})
	elapsed := time.Since(start)
	// The overall deadline is four times the 1s timeout.
	if elapsed < 3*time.Second || elapsed > 7*time.Second {
		t.Fatalf("GenerateRecipe took %v, want about the 4s overall deadline", elapsed)
	}
	if connErr := llm.ClassifyError(err); connErr == nil || connErr.Category != llm.ConnectionErrTimeout {
		t.Fatalf("GenerateRecipe error = %v, want category timeout", err)
	}
}
