package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	defaultOpenAITimeout = 60 * time.Second
	maxResponseBodyBytes = 1 << 20 // 1 MiB
	maxErrorDetailBytes  = 512
)

// OpenAICompatibleProvider implements Provider against any OpenAI-compatible Chat Completions API
// (such as OpenAI, Ollama, vLLM, or OpenRouter).
type OpenAICompatibleProvider struct {
	config      ProviderConfig
	endpointURL string
	httpClient  *http.Client
}

var _ Provider = (*OpenAICompatibleProvider)(nil)

// NewOpenAICompatibleProvider creates a Provider backed by an OpenAI-compatible Chat Completions
// endpoint described by config. If httpClient is nil, a default client with a 60-second timeout is
// used. The API key is resolved from config.APIKey on each request rather than stored on the
// provider, so secret rotation takes effect without restarting.
func NewOpenAICompatibleProvider(config ProviderConfig, httpClient *http.Client) (*OpenAICompatibleProvider, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultOpenAITimeout}
	}
	return &OpenAICompatibleProvider{
		config:      config,
		endpointURL: strings.TrimRight(config.BaseURL, "/") + "/chat/completions",
		httpClient:  httpClient,
	}, nil
}

// GenerateRecipe asks the configured model to write a recipe for request and parses its JSON reply
// into a Recipe. Callers must check the returned Recipe with ValidateRecipe before using it.
func (p *OpenAICompatibleProvider) GenerateRecipe(ctx context.Context, request RecipeRequest) (Recipe, error) {
	content, err := p.chatCompletion(ctx, recipeSystemPrompt, formatRecipeUserPrompt(request))
	if err != nil {
		return Recipe{}, fmt.Errorf("generate recipe: %w", err)
	}

	var payload recipeJSON
	if err := json.Unmarshal([]byte(stripCodeFence(content)), &payload); err != nil {
		return Recipe{}, fmt.Errorf("generate recipe: parse model JSON: %w", err)
	}

	ingredients := make([]Ingredient, len(payload.Ingredients))
	for i, item := range payload.Ingredients {
		ingredients[i] = Ingredient{
			Name:     item.Name,
			Quantity: item.Quantity,
			Unit:     item.Unit,
		}
	}

	return Recipe{
		Title:       payload.Title,
		Portions:    payload.Portions,
		Ingredients: ingredients,
		Steps:       payload.Steps,
		Satisfies:   payload.Satisfies,
		Conflicts:   payload.Conflicts,
	}, nil
}

// ClassifyIntent asks the configured model to classify a household member's chat message and parses
// its JSON reply into an Intent. Callers must check the returned Intent with ValidateIntent before
// using it.
func (p *OpenAICompatibleProvider) ClassifyIntent(ctx context.Context, request IntentRequest) (Intent, error) {
	content, err := p.chatCompletion(ctx, intentSystemPrompt, formatIntentUserPrompt(request))
	if err != nil {
		return Intent{}, fmt.Errorf("classify intent: %w", err)
	}

	var payload intentJSON
	if err := json.Unmarshal([]byte(stripCodeFence(content)), &payload); err != nil {
		return Intent{}, fmt.Errorf("classify intent: parse model JSON: %w", err)
	}

	return Intent{
		Kind:     IntentKind(payload.Kind),
		MemberID: payload.MemberID,
		Nights:   payload.Nights,
		Request:  payload.Request,
	}, nil
}

func (p *OpenAICompatibleProvider) chatCompletion(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	var apiKey string
	if p.config.APIKey != "" {
		var err error
		apiKey, err = p.config.APIKey.Resolve()
		if err != nil {
			return "", fmt.Errorf("resolve API key: %w", err)
		}
	}

	body, err := json.Marshal(chatCompletionRequest{
		Model: p.config.Model,
		Messages: []chatMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: userPrompt},
		},
		ResponseFormat: &responseFormat{Type: "json_object"},
	})
	if err != nil {
		return "", fmt.Errorf("marshal chat completion request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpointURL, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("build chat completion request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("call model provider: %w", redactError(err, apiKey))
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes+1))
	if err != nil {
		return "", fmt.Errorf("read model provider response: %w", redactError(err, apiKey))
	}
	if len(raw) > maxResponseBodyBytes {
		return "", fmt.Errorf("model provider response exceeds %d bytes", maxResponseBodyBytes)
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		detail := formatProviderErrorDetail(raw, apiKey)
		return "", &providerStatusError{
			StatusCode: resp.StatusCode,
			Detail:     detail,
			Model:      p.config.Model,
		}
	}

	var completion chatCompletionResponse
	if err := json.Unmarshal(raw, &completion); err != nil {
		return "", fmt.Errorf("decode model provider response: %w", err)
	}
	if len(completion.Choices) == 0 {
		return "", fmt.Errorf("model provider response contained no choices")
	}
	content := strings.TrimSpace(completion.Choices[0].Message.Content)
	if content == "" {
		return "", fmt.Errorf("model provider response contained empty message content")
	}
	return content, nil
}

func redactError(err error, secret string) error {
	if err == nil || secret == "" {
		return err
	}
	msg := err.Error()
	if !strings.Contains(msg, secret) {
		return err
	}
	return fmt.Errorf("%s", strings.ReplaceAll(msg, secret, "[REDACTED]"))
}

func formatProviderErrorDetail(body []byte, secret string) string {
	var envelope providerErrorEnvelope
	var detail string
	if err := json.Unmarshal(body, &envelope); err == nil && strings.TrimSpace(envelope.Error.Message) != "" {
		detail = strings.TrimSpace(envelope.Error.Message)
	} else {
		detail = strings.TrimSpace(string(body))
	}
	if detail == "" {
		return ""
	}
	if secret != "" {
		detail = strings.ReplaceAll(detail, secret, "[REDACTED]")
	}
	if len(detail) > maxErrorDetailBytes {
		detail = detail[:maxErrorDetailBytes] + "..."
	}
	return detail
}

func stripCodeFence(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		s = s[idx+1:]
	} else {
		return s
	}
	s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	return strings.TrimSpace(s)
}

type chatCompletionRequest struct {
	Model          string          `json:"model"`
	Messages       []chatMessage   `json:"messages"`
	MaxTokens      int             `json:"max_tokens,omitempty"`
	ResponseFormat *responseFormat `json:"response_format,omitempty"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type responseFormat struct {
	Type string `json:"type"`
}

type chatCompletionResponse struct {
	Model   string `json:"model,omitempty"`
	Choices []struct {
		Message chatMessage `json:"message"`
	} `json:"choices"`
}

type providerErrorEnvelope struct {
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
}

type recipeJSON struct {
	Title       string           `json:"title"`
	Portions    int              `json:"portions"`
	Ingredients []ingredientJSON `json:"ingredients"`
	Steps       []string         `json:"steps"`
	Satisfies   []string         `json:"satisfies"`
	Conflicts   []string         `json:"conflicts"`
}

type ingredientJSON struct {
	Name     string  `json:"name"`
	Quantity float64 `json:"quantity"`
	Unit     string  `json:"unit"`
}

type intentJSON struct {
	Kind     string   `json:"kind"`
	MemberID string   `json:"member_id"`
	Nights   []string `json:"nights"`
	Request  string   `json:"request"`
}

const recipeSystemPrompt = `You are a meal-planning assistant. Return only a single JSON object with keys:
- "title": string
- "portions": integer matching the requested number of portions
- "ingredients": array of {"name": string, "quantity": number, "unit": string} (use "" for counted items)
- "steps": array of non-empty cooking instruction strings in order
- "satisfies": array of preference values this recipe fulfills
- "conflicts": array of preference values this recipe violates (must not violate any hard constraint)`

const intentSystemPrompt = `You are a meal-planning assistant classifying a household member's chat message. Return only a single JSON object with keys:
- "kind": one of "mark_away", "replace_dinner", "confirm_plan", "unknown"
- "member_id": string member ID from the provided household members (for "mark_away")
- "nights": array of "YYYY-MM-DD" date strings (for "mark_away" or a single night for "replace_dinner")
- "request": string describing the requested replacement dinner (for "replace_dinner")`

func formatRecipeUserPrompt(req RecipeRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Dinner: %s\n", req.Dinner.Title)
	if req.Dinner.Night != "" {
		fmt.Fprintf(&b, "Night: %s\n", req.Dinner.Night)
	}
	if req.Dinner.Description != "" {
		fmt.Fprintf(&b, "Description: %s\n", req.Dinner.Description)
	}
	fmt.Fprintf(&b, "Portions: %d\n", req.Portions)
	if len(req.HardConstraints) > 0 {
		b.WriteString("Hard constraints (must honor all):\n")
		for _, c := range req.HardConstraints {
			fmt.Fprintf(&b, "- [%s] %s\n", c.Category, c.Value)
		}
	}
	if len(req.SoftPreferences) > 0 {
		b.WriteString("Soft preferences (favor by weight):\n")
		for _, p := range req.SoftPreferences {
			fmt.Fprintf(&b, "- [%s] %s (weight %.2f)\n", p.Category, p.Value, p.Weight)
		}
	}
	return b.String()
}

func formatIntentUserPrompt(req IntentRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Today: %s\n", req.Today)
	fmt.Fprintf(&b, "Sender: %s (id=%s)\n", req.Sender.Name, req.Sender.ID)
	if len(req.Members) > 0 {
		b.WriteString("Household members:\n")
		for _, m := range req.Members {
			fmt.Fprintf(&b, "- %s (id=%s)\n", m.Name, m.ID)
		}
	}
	fmt.Fprintf(&b, "Message: %s\n", req.Message)
	return b.String()
}
