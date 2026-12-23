package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/griffdawg123/meal-planner/household"
)

const (
	anthropicAPIVersion = "2023-06-01"
	anthropicMaxTokens  = 4096
)

// AnthropicProvider implements Provider against the Anthropic Messages API.
type AnthropicProvider struct {
	config      ProviderConfig
	endpointURL string
	httpClient  *http.Client
}

var (
	_ Provider          = (*AnthropicProvider)(nil)
	_ PlanningAssistant = (*AnthropicProvider)(nil)
)

// NewAnthropicProvider creates a Provider backed by an Anthropic Messages API endpoint described
// by config (typically BaseURL "https://api.anthropic.com/v1"). If httpClient is nil, a client with
// config.Timeout() is used. The API key is resolved from config.APIKey on each
// request rather than stored on the provider, so secret rotation takes effect without restarting.
func NewAnthropicProvider(config ProviderConfig, httpClient *http.Client) (*AnthropicProvider, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: config.Timeout()}
	}
	return &AnthropicProvider{
		config:      config,
		endpointURL: strings.TrimRight(config.BaseURL, "/") + "/messages",
		httpClient:  httpClient,
	}, nil
}

// GenerateRecipe asks the configured Claude model to write a recipe for request and parses its JSON
// reply into a Recipe. Callers must check the returned Recipe with ValidateRecipe before using it.
func (p *AnthropicProvider) GenerateRecipe(ctx context.Context, request RecipeRequest) (Recipe, error) {
	content, err := p.createMessage(ctx, recipeSystemPrompt, formatRecipeUserPrompt(request))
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

// ClassifyIntent asks the configured Claude model to classify a household member's chat message and
// parses its JSON reply into an Intent. Callers must check the returned Intent with ValidateIntent
// before using it.
func (p *AnthropicProvider) ClassifyIntent(ctx context.Context, request IntentRequest) (Intent, error) {
	content, err := p.createMessage(ctx, intentSystemPrompt, formatIntentUserPrompt(request))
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

// PlanWeek asks the configured Claude model to propose a tailored weekly dinner draft for request.
// Callers must check the returned proposal with ValidatePlanWeek before applying it.
func (p *AnthropicProvider) PlanWeek(ctx context.Context, request PlanWeekRequest) (PlanWeekProposal, error) {
	content, err := p.createMessage(ctx, planWeekSystemPrompt, formatPlanWeekUserPrompt(request))
	if err != nil {
		return PlanWeekProposal{}, fmt.Errorf("plan week: %w", err)
	}

	var payload planWeekJSON
	if err := decodeModelJSON(content, &payload); err != nil {
		return PlanWeekProposal{}, fmt.Errorf("plan week: %w", err)
	}

	return PlanWeekProposal{
		Reply:   strings.TrimSpace(payload.Reply),
		Dinners: decodePlannedDinners(payload.Dinners),
	}, nil
}

// SuggestReplacement asks the configured Claude model to propose one concrete replacement dinner
// for request. Callers must check the returned proposal with ValidateReplacement before applying it.
func (p *AnthropicProvider) SuggestReplacement(ctx context.Context, request ReplacementRequest) (ReplacementProposal, error) {
	content, err := p.createMessage(ctx, replacementSystemPrompt, formatReplacementUserPrompt(request))
	if err != nil {
		return ReplacementProposal{}, fmt.Errorf("suggest replacement: %w", err)
	}

	var payload replacementJSON
	if err := decodeModelJSON(content, &payload); err != nil {
		return ReplacementProposal{}, fmt.Errorf("suggest replacement: %w", err)
	}

	return ReplacementProposal{
		Reply: strings.TrimSpace(payload.Reply),
		Meal: household.Meal{
			Title:       strings.TrimSpace(payload.Title),
			Description: strings.TrimSpace(payload.Description),
			Satisfies:   payload.Satisfies,
			Conflicts:   payload.Conflicts,
		},
	}, nil
}

// DiscussPlan asks the configured Claude model to answer a conversational planning message and
// optionally propose targeted updates to drafted nights. Callers must check the returned reply
// with ValidatePlanDiscussion before applying any updates.
func (p *AnthropicProvider) DiscussPlan(ctx context.Context, request PlanDiscussionRequest) (PlanDiscussionReply, error) {
	content, err := p.createMessage(ctx, discussionSystemPrompt, formatDiscussionUserPrompt(request))
	if err != nil {
		return PlanDiscussionReply{}, fmt.Errorf("discuss plan: %w", err)
	}

	var payload discussionJSON
	if err := decodeModelJSON(content, &payload); err != nil {
		return PlanDiscussionReply{}, fmt.Errorf("discuss plan: %w", err)
	}

	return PlanDiscussionReply{
		Reply:   strings.TrimSpace(payload.Reply),
		Updates: decodePlannedDinners(payload.Updates),
	}, nil
}

func (p *AnthropicProvider) createMessage(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	apiKey, err := p.config.APIKey.Resolve()
	if err != nil {
		return "", fmt.Errorf("resolve API key: %w", err)
	}

	body, err := json.Marshal(anthropicMessagesRequest{
		Model:     p.config.Model,
		MaxTokens: anthropicMaxTokens,
		System:    systemPrompt,
		Messages: []anthropicMessage{
			{Role: "user", Content: userPrompt},
		},
	})
	if err != nil {
		return "", fmt.Errorf("marshal messages request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpointURL, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("build messages request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("x-api-key", apiKey)
	req.Header.Set("anthropic-version", anthropicAPIVersion)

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
		if detail != "" {
			return "", fmt.Errorf("model provider returned status %d: %s", resp.StatusCode, detail)
		}
		return "", fmt.Errorf("model provider returned status %d", resp.StatusCode)
	}

	var msg anthropicMessagesResponse
	if err := json.Unmarshal(raw, &msg); err != nil {
		return "", fmt.Errorf("decode model provider response: %w", err)
	}
	if len(msg.Content) == 0 {
		return "", fmt.Errorf("model provider response contained no content blocks")
	}

	var text strings.Builder
	for _, block := range msg.Content {
		if block.Type == "text" {
			text.WriteString(block.Text)
		}
	}
	content := strings.TrimSpace(text.String())
	if content == "" {
		return "", fmt.Errorf("model provider response contained no text content")
	}
	return content, nil
}

type anthropicMessagesRequest struct {
	Model     string             `json:"model"`
	MaxTokens int                `json:"max_tokens"`
	System    string             `json:"system,omitempty"`
	Messages  []anthropicMessage `json:"messages"`
}

type anthropicMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type anthropicMessagesResponse struct {
	Model   string                  `json:"model,omitempty"`
	Content []anthropicContentBlock `json:"content"`
}

type anthropicContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}
