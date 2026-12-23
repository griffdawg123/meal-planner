package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/griffdawg123/meal-planner/household"
)

const (
	maxResponseBodyBytes = 1 << 20 // 1 MiB
	// maxStreamBodyBytes caps a streamed reply, whose event framing takes far more room than its
	// content.
	maxStreamBodyBytes = 16 << 20 // 16 MiB
	// callDeadlineFactor times the configured timeout bounds a whole model call, which the
	// timeout itself bounds only between reads.
	callDeadlineFactor  = 4
	maxErrorDetailBytes = 512
	// intentMaxTokens caps an intent classification reply. The JSON answer needs well under 100
	// tokens, so a model that reaches the cap is thinking aloud rather than answering.
	intentMaxTokens = 400
	// noThinkDirective turns off Qwen3 thinking on servers that ignore chat_template_kwargs.
	noThinkDirective = "/no_think"
)

// ErrResponseTruncated identifies a model reply that stopped before its JSON answer was complete,
// usually because the model spent its token budget thinking.
var ErrResponseTruncated = errors.New("model reply was cut off before it finished")

// OpenAICompatibleProvider implements Provider against any OpenAI-compatible Chat Completions API
// (such as OpenAI, Ollama, vLLM, or OpenRouter).
type OpenAICompatibleProvider struct {
	config      ProviderConfig
	endpointURL string
	httpClient  *http.Client
}

var (
	_ Provider          = (*OpenAICompatibleProvider)(nil)
	_ PlanningAssistant = (*OpenAICompatibleProvider)(nil)
)

// NewOpenAICompatibleProvider creates a Provider backed by an OpenAI-compatible Chat Completions
// endpoint described by config. If httpClient is nil, a default client is used. Each call streams
// the reply and fails when the provider sends nothing for config.Timeout(), so a slow model that
// keeps sending tokens is not cut off, or when the call runs past four times config.Timeout(). The API key is resolved from config.APIKey on each
// request rather than stored on the provider, so secret rotation takes effect without restarting.
func NewOpenAICompatibleProvider(config ProviderConfig, httpClient *http.Client) (*OpenAICompatibleProvider, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if httpClient == nil {
		// No whole-request timeout: chatCompletion applies config.Timeout() between reads instead.
		httpClient = &http.Client{}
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
	content, err := p.chatCompletion(ctx, recipeSystemPrompt, formatRecipeUserPrompt(request), 0)
	if err != nil {
		return Recipe{}, fmt.Errorf("generate recipe: %w", err)
	}

	var payload recipeJSON
	if err := decodeModelJSON(content, &payload); err != nil {
		return Recipe{}, fmt.Errorf("generate recipe: %w", err)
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
	content, err := p.chatCompletion(ctx, intentSystemPrompt, formatIntentUserPrompt(request), intentMaxTokens)
	if err != nil {
		return Intent{}, fmt.Errorf("classify intent: %w", err)
	}

	var payload intentJSON
	if err := decodeModelJSON(content, &payload); err != nil {
		return Intent{}, fmt.Errorf("classify intent: %w", err)
	}

	return Intent{
		Kind:     IntentKind(payload.Kind),
		MemberID: payload.MemberID,
		Nights:   payload.Nights,
		Request:  payload.Request,
	}, nil
}

// PlanWeek asks the configured model to propose a tailored weekly dinner draft for request.
// Callers must check the returned proposal with ValidatePlanWeek before applying it.
func (p *OpenAICompatibleProvider) PlanWeek(ctx context.Context, request PlanWeekRequest) (PlanWeekProposal, error) {
	content, err := p.chatCompletion(ctx, planWeekSystemPrompt, formatPlanWeekUserPrompt(request), 0)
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

// SuggestReplacement asks the configured model to propose one concrete replacement dinner for
// request. Callers must check the returned proposal with ValidateReplacement before applying it.
func (p *OpenAICompatibleProvider) SuggestReplacement(ctx context.Context, request ReplacementRequest) (ReplacementProposal, error) {
	content, err := p.chatCompletion(ctx, replacementSystemPrompt, formatReplacementUserPrompt(request), 0)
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

// DiscussPlan asks the configured model to answer a conversational planning message and optionally
// propose targeted updates to drafted nights. Callers must check the returned reply with
// ValidatePlanDiscussion before applying any updates.
func (p *OpenAICompatibleProvider) DiscussPlan(ctx context.Context, request PlanDiscussionRequest) (PlanDiscussionReply, error) {
	content, err := p.chatCompletion(ctx, discussionSystemPrompt, formatDiscussionUserPrompt(request), 0)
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

// chatCompletion sends one system and user prompt and returns the reply's content. maxTokens caps the
// reply when positive, and only for providers that get the thinking hints: hosted OpenAI reasoning
// models reject max_tokens. A reply the provider stopped at its token limit returns ErrResponseTruncated.
func (p *OpenAICompatibleProvider) chatCompletion(ctx context.Context, systemPrompt, userPrompt string, maxTokens int) (string, error) {
	var apiKey string
	if p.config.APIKey != "" {
		var err error
		apiKey, err = p.config.APIKey.Resolve()
		if err != nil {
			return "", fmt.Errorf("resolve API key: %w", err)
		}
	}

	request := chatCompletionRequest{
		Model: p.config.Model,
		Messages: []chatMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: userPrompt},
		},
		ResponseFormat: &responseFormat{Type: "json_object"},
		Stream:         true,
	}
	if sendsThinkingHints(p.config) {
		// Every call here expects a short JSON answer, and a Qwen3 model that thinks first can spend
		// minutes and its whole token budget before answering (#390). llama-server and vLLM read
		// chat_template_kwargs; /no_think covers servers that ignore it.
		request.ChatTemplateKwargs = &chatTemplateKwargs{EnableThinking: false}
		request.MaxTokens = maxTokens
		request.Messages[1].Content = strings.TrimRight(userPrompt, "\n") + "\n" + noThinkDirective
	}
	body, err := json.Marshal(request)
	if err != nil {
		return "", fmt.Errorf("marshal chat completion request: %w", err)
	}

	// The timeout applies between reads rather than to the whole call, so a slow model that keeps
	// streaming tokens is not cut off, while one that stops sending anything is (#392). A generous
	// overall deadline still stops a model that streams without end, such as one repeating itself.
	callCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := time.AfterFunc(p.config.Timeout(), func() { cancel(errIdleTimeout) })
	defer idle.Stop()
	overall := time.AfterFunc(callDeadlineFactor*p.config.Timeout(), func() { cancel(errCallDeadline) })
	defer overall.Stop()

	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, p.endpointURL, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("build chat completion request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream, application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("call model provider: %w", redactError(timeoutCause(callCtx, err), apiKey))
	}
	defer resp.Body.Close()
	idle.Reset(p.config.Timeout())
	respBody := &idleResetReader{r: resp.Body, timer: idle, timeout: p.config.Timeout()}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		raw, err := io.ReadAll(io.LimitReader(respBody, maxResponseBodyBytes))
		if err != nil {
			return "", fmt.Errorf("read model provider response: %w", redactError(timeoutCause(callCtx, err), apiKey))
		}
		return "", &providerStatusError{
			StatusCode: resp.StatusCode,
			Detail:     formatProviderErrorDetail(raw, apiKey),
			Model:      p.config.Model,
		}
	}

	var content, finishReason string
	if mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mediaType == "text/event-stream" {
		content, finishReason, err = readChatCompletionStream(ctx, respBody, apiKey)
	} else {
		content, finishReason, err = readChatCompletion(respBody)
	}
	if err != nil {
		return "", redactError(timeoutCause(callCtx, err), apiKey)
	}
	if finishReason == "length" {
		return "", fmt.Errorf("%w: reached the token limit", ErrResponseTruncated)
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return "", fmt.Errorf("model provider response contained empty message content")
	}
	return content, nil
}

// readChatCompletion reads a whole, unstreamed Chat Completions reply, which servers that ignore
// stream: true send.
func readChatCompletion(body io.Reader) (content, finishReason string, err error) {
	raw, err := io.ReadAll(io.LimitReader(body, maxResponseBodyBytes+1))
	if err != nil {
		return "", "", fmt.Errorf("read model provider response: %w", err)
	}
	if len(raw) > maxResponseBodyBytes {
		return "", "", fmt.Errorf("model provider response exceeds %d bytes", maxResponseBodyBytes)
	}
	var completion chatCompletionResponse
	if err := json.Unmarshal(raw, &completion); err != nil {
		return "", "", fmt.Errorf("decode model provider response: %w", err)
	}
	if len(completion.Choices) == 0 {
		return "", "", fmt.Errorf("model provider response contained no choices")
	}
	return completion.Choices[0].Message.Content, completion.Choices[0].FinishReason, nil
}

// readChatCompletionStream reads a streamed Chat Completions reply: Server-Sent Events whose data
// lines each hold a chunk with a delta of the reply, ending with [DONE]. It joins the content
// deltas of the first choice and reports progress to ctx for every chunk that carries content or
// reasoning. Reasoning is counted but left out of the answer.
func readChatCompletionStream(ctx context.Context, body io.Reader, apiKey string) (content, finishReason string, err error) {
	scanner := bufio.NewScanner(io.LimitReader(body, maxStreamBodyBytes))
	scanner.Buffer(make([]byte, 0, 64*1024), maxResponseBodyBytes)
	var answer strings.Builder
	chunks := 0
	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue // a blank line, comment, or other SSE field
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			break
		}
		var chunk chatCompletionChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return "", "", fmt.Errorf("decode model provider stream: %w", err)
		}
		if chunk.Error != nil {
			detail := formatProviderErrorDetail([]byte(chunk.Error.Message), apiKey)
			return "", "", fmt.Errorf("model provider stream failed: %s", detail)
		}
		if len(chunk.Choices) == 0 {
			continue // such as a final usage chunk
		}
		choice := chunk.Choices[0]
		if choice.FinishReason != "" {
			finishReason = choice.FinishReason
		}
		if choice.Delta.Content == "" && choice.Delta.ReasoningContent == "" {
			continue
		}
		answer.WriteString(choice.Delta.Content)
		if answer.Len() > maxResponseBodyBytes {
			return "", "", fmt.Errorf("model provider response exceeds %d bytes", maxResponseBodyBytes)
		}
		chunks++
		ReportProgress(ctx, chunks)
	}
	if err := scanner.Err(); err != nil {
		return "", "", fmt.Errorf("read model provider stream: %w", err)
	}
	return answer.String(), finishReason, nil
}

// errIdleTimeout is the cause a model call is cancelled with when the provider sends nothing for
// the configured timeout. It wraps context.DeadlineExceeded so ClassifyError reports a timeout.
var errIdleTimeout = fmt.Errorf("model provider sent nothing for the configured timeout: %w", context.DeadlineExceeded)

// errCallDeadline is the cause a model call is cancelled with when it runs past
// callDeadlineFactor times the configured timeout, however steadily the provider streams.
var errCallDeadline = fmt.Errorf("model call ran past its overall deadline: %w", context.DeadlineExceeded)

// timeoutCause returns errIdleTimeout or errCallDeadline in place of err when the call was
// cancelled for one of them, since the HTTP client reports that only as a cancellation.
func timeoutCause(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); errors.Is(cause, errIdleTimeout) || errors.Is(cause, errCallDeadline) {
		return fmt.Errorf("%w (%v)", cause, err)
	}
	return err
}

// idleResetReader restarts timer for timeout each time a read returns data.
type idleResetReader struct {
	r       io.Reader
	timer   *time.Timer
	timeout time.Duration
}

func (r *idleResetReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.timer.Reset(r.timeout)
	}
	return n, err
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

// sendsThinkingHints reports whether requests to config's provider carry the Qwen3 hints that turn
// off thinking. Hosted OpenAI-compatible APIs get none: OpenAI rejects request fields it does not
// know, and their models do not read /no_think.
func sendsThinkingHints(config ProviderConfig) bool {
	switch config.Provider {
	case "custom":
		return true
	case "":
		baseURL := strings.TrimRight(config.BaseURL, "/")
		return baseURL != OpenAIPreset.BaseURL && baseURL != OpenRouterPreset.BaseURL
	default:
		return false
	}
}

// decodeModelJSON parses a model's JSON answer into v after removing a leading think block and a
// surrounding code fence. JSON that ends before it is complete returns ErrResponseTruncated.
func decodeModelJSON(content string, v any) error {
	data := stripCodeFence(stripThinkBlock(content))
	if err := json.Unmarshal([]byte(data), v); err != nil {
		var syntaxErr *json.SyntaxError
		if errors.As(err, &syntaxErr) && syntaxErr.Offset >= int64(len(data)) {
			return fmt.Errorf("parse model JSON: %w: %v", ErrResponseTruncated, err)
		}
		return fmt.Errorf("parse model JSON: %w", err)
	}
	return nil
}

// stripThinkBlock removes a leading <think>...</think> block, which Qwen3 emits (empty) even when
// thinking is turned off with /no_think.
func stripThinkBlock(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "<think>") {
		return s
	}
	if _, after, ok := strings.Cut(s, "</think>"); ok {
		return strings.TrimSpace(after)
	}
	return s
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
	Stream         bool            `json:"stream,omitempty"`
	// ChatTemplateKwargs is passed to the model's chat template by llama-server and vLLM.
	ChatTemplateKwargs *chatTemplateKwargs `json:"chat_template_kwargs,omitempty"`
}

type chatTemplateKwargs struct {
	EnableThinking bool `json:"enable_thinking"`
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
		Message      chatMessage `json:"message"`
		FinishReason string      `json:"finish_reason"`
	} `json:"choices"`
}

// chatCompletionChunk is one event of a streamed reply. Error is set instead when the provider
// fails partway through.
type chatCompletionChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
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
- "kind": one of "create_plan", "mark_away", "replace_dinner", "confirm_plan", "unknown"
  - Use "create_plan" when the member asks to plan, generate, or create dinners or a weekly meal plan (for example "plan dinners for this week" or "plan dinners for this week for 2 people, vegetarian on weekdays"). Never classify a request to create or generate a plan as "confirm_plan".
  - Use "confirm_plan" only when the member asks to confirm or approve an existing draft plan.
- "member_id": string member ID from the provided household members (for "mark_away")
- "nights": array of "YYYY-MM-DD" date strings (for "mark_away" or a single night for "replace_dinner")
- "request": string describing the requested replacement dinner (for "replace_dinner") or optional planning preferences (for "create_plan")`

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
	fmt.Fprintf(&b, "Today: %s\n", formatTodayWithWeekday(req.Today))
	if t, err := time.Parse(time.DateOnly, req.Today); err == nil {
		b.WriteString("Upcoming 7 days:\n")
		for i := range 7 {
			d := t.AddDate(0, 0, i)
			fmt.Fprintf(&b, "- %s (%s)\n", d.Format(time.DateOnly), d.Weekday().String())
		}
	}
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
