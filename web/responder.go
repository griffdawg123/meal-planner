package web

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/griffdawg123/meal-planner/auth"
	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/llm"
	"github.com/griffdawg123/meal-planner/recipe"
	"github.com/griffdawg123/meal-planner/shoppinglist"
)

var datePattern = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)

// ProviderResolver resolves the llm.Provider for a household. Returning
// llm.ErrProviderNotConfigured (or a nil provider with nil error) disables LLM fallback for that
// household.
type ProviderResolver func(ctx context.Context, householdID string) (llm.Provider, error)

// ConfirmedDinner summarizes one dinner night resolved during plan confirmation.
type ConfirmedDinner struct {
	Night       string
	DinnerTitle string
	RecipeTitle string
	Portions    int
	Generated   bool
}

// ConfirmedPlanResult holds the resolved dinners and combined weekly shopping list produced when a
// household confirms its draft plan.
type ConfirmedPlanResult struct {
	Week         string
	Dinners      []ConfirmedDinner
	ShoppingList shoppinglist.List
}

// PlanConfirmer resolves exact recipes and builds the weekly shopping list for a confirmed plan.
type PlanConfirmer interface {
	ConfirmPlan(ctx context.Context, householdID, memberID string) (ConfirmedPlanResult, error)
}

// PlanConfirmerFunc adapts a function to PlanConfirmer.
type PlanConfirmerFunc func(ctx context.Context, householdID, memberID string) (ConfirmedPlanResult, error)

// ConfirmPlan calls f.
func (f PlanConfirmerFunc) ConfirmPlan(ctx context.Context, householdID, memberID string) (ConfirmedPlanResult, error) {
	return f(ctx, householdID, memberID)
}

// HouseholdResponder connects web chat messages to real household, planning, recipe, and
// shopping-list operations, scoped to the authenticated principal's household. Shopping lists and
// confirmed plans are stored in the database, so they survive restarts.
type HouseholdResponder struct {
	database        *sql.DB
	households      *household.Service
	planner         *household.Planner
	recipes         *recipe.Service
	confirmer       PlanConfirmer
	resolveProvider ProviderResolver
	providerConfigs *llm.ProviderConfigs
	now             func() time.Time

	// mu serializes shopping-list read-modify-write transactions, so concurrent chat requests
	// neither lose each other's changes nor fail with SQLITE_BUSY.
	mu sync.Mutex
}

// NewHouseholdResponder returns a ChatResponder backed by households, planner, and recipes, which
// stores shopping lists and confirmed plans in database.
func NewHouseholdResponder(database *sql.DB, households *household.Service, planner *household.Planner, recipes *recipe.Service) *HouseholdResponder {
	return &HouseholdResponder{
		database:   database,
		households: households,
		planner:    planner,
		recipes:    recipes,
		now:        time.Now,
	}
}

// WithNow configures the clock used for date checks (such as rejecting past away dates).
func (r *HouseholdResponder) WithNow(now func() time.Time) *HouseholdResponder {
	if now == nil {
		r.now = time.Now
		return r
	}
	r.now = now
	return r
}

func (r *HouseholdResponder) currentTime() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// WithProviderResolver configures an optional per-household LLM provider resolver for unmatched
// free-text messages.
func (r *HouseholdResponder) WithProviderResolver(resolver ProviderResolver) *HouseholdResponder {
	r.resolveProvider = resolver
	r.providerConfigs = nil
	return r
}

// WithProvider configures a single LLM provider for all households.
func (r *HouseholdResponder) WithProvider(provider llm.Provider) *HouseholdResponder {
	r.providerConfigs = nil
	if provider == nil {
		r.resolveProvider = nil
		return r
	}
	r.resolveProvider = func(_ context.Context, _ string) (llm.Provider, error) {
		return provider, nil
	}
	return r
}

// WithPlanConfirmer configures the confirmation workflow used when a household confirms its draft
// plan so exact recipes are resolved/generated and the combined shopping list is persisted.
func (r *HouseholdResponder) WithPlanConfirmer(confirmer PlanConfirmer) *HouseholdResponder {
	r.confirmer = confirmer
	return r
}

// WithProviderConfigs configures per-household provider resolution backed by configs.
func (r *HouseholdResponder) WithProviderConfigs(configs *llm.ProviderConfigs) *HouseholdResponder {
	r.providerConfigs = configs
	if configs == nil {
		r.resolveProvider = nil
		return r
	}
	r.resolveProvider = func(ctx context.Context, householdID string) (llm.Provider, error) {
		cfg, err := configs.ForHousehold(ctx, householdID)
		if err != nil {
			return nil, err
		}
		return llm.NewProvider(cfg, nil)
	}
	return r
}

// Respond parses message and executes the corresponding household action for principal.
func (r *HouseholdResponder) Respond(ctx context.Context, principal auth.Principal, message string) (string, error) {
	trimmed := strings.TrimSpace(message)
	normalized := normalizeCommand(trimmed)
	lower := strings.ToLower(normalized)

	switch {
	case trimmed == "?" || lower == "help":
		return helpText(), nil

	case isViewPlanCommand(lower):
		return r.handleViewPlan(ctx, principal)

	case isCreatePlanCommand(lower):
		return r.handleCreatePlan(ctx, principal, "")

	case isConfirmPlanCommand(lower):
		return r.handleConfirmPlan(ctx, principal)

	case isAwayCommand(lower):
		if !datePattern.MatchString(normalized) {
			if reply, handled := r.tryLLMFallback(ctx, principal, normalized); handled {
				return reply, nil
			}
		}
		return r.handleAwayNights(ctx, principal, normalized)

	case isReplaceDinnerCommand(lower):
		if !datePattern.MatchString(normalized) {
			if reply, handled := r.tryLLMFallback(ctx, principal, normalized); handled {
				return reply, nil
			}
		}
		return r.handleReplaceDinner(ctx, principal, normalized)

	case isListRecipesCommand(lower):
		return r.handleListRecipes(ctx, principal)

	case isViewRecipeCommand(lower):
		return r.handleViewRecipe(ctx, principal, normalized)

	case isViewShoppingListCommand(lower):
		return r.handleViewShoppingList(ctx, principal), nil

	case isClearCheckedShoppingListCommand(lower):
		return r.handleClearCheckedShoppingList(ctx, principal)

	case isClearShoppingListCommand(lower):
		return r.handleClearShoppingList(ctx, principal)

	case isCheckOffItemCommand(lower):
		return r.handleCheckOffItem(ctx, principal, normalized), nil

	case isAddShoppingItemCommand(lower):
		return r.handleAddShoppingItem(ctx, principal, normalized), nil

	default:
		if reply, handled := r.tryLLMFallback(ctx, principal, normalized); handled {
			return reply, nil
		}
		return noProviderReply(), nil
	}
}

func unknownRequestReply() string {
	return "I didn't understand that request. " + helpText()
}

func noProviderReply() string {
	return "I didn't understand that request. No model provider is configured yet — open **Model** settings to connect one for natural-language requests, or type `plan week` to generate a basic 7-night draft.\n" + helpText()
}

func normalizeCommand(message string) string {
	collapsed := strings.Join(strings.Fields(message), " ")
	return strings.TrimSpace(strings.TrimRight(collapsed, "?.!"))
}

func (r *HouseholdResponder) formatLLMFailureReply(ctx context.Context, householdID string, err error) string {
	connErr := llm.ClassifyError(err)
	log.Printf("web: llm fallback failed (household=%s category=%s): %v", householdID, connErr.Category, err)

	reason := connErr.Error()
	if r.providerConfigs != nil && connErr.Category == llm.ConnectionErrSecretUnavailable {
		if _, source, lookupErr := r.providerConfigs.LookupForHousehold(ctx, householdID); lookupErr == nil && source == llm.ProviderSourceDeployment {
			reason = "The deployment's API key secret is unavailable."
		}
	}
	return fmt.Sprintf("Sorry, I couldn't process that right now (%s). %s", strings.TrimRight(reason, "."), helpText())
}

func (r *HouseholdResponder) tryLLMFallback(ctx context.Context, principal auth.Principal, message string) (string, bool) {
	if r.resolveProvider == nil || message == "" {
		return "", false
	}
	provider, err := r.resolveProvider(ctx, principal.HouseholdID)
	if errors.Is(err, llm.ErrProviderNotConfigured) || (err == nil && provider == nil) {
		return "", false
	}
	if err != nil {
		return r.formatLLMFailureReply(ctx, principal.HouseholdID, err), true
	}

	members, err := r.households.ListMembers(ctx, principal.HouseholdID)
	if err != nil {
		return formatHouseholdError(err), true
	}
	sender := household.Member{ID: principal.MemberID, HouseholdID: principal.HouseholdID}
	for _, m := range members {
		if m.ID == principal.MemberID {
			sender = m
			break
		}
	}

	req := llm.IntentRequest{
		Message: message,
		Sender:  sender,
		Members: members,
		Today:   r.currentTime().UTC().Format(time.DateOnly),
	}

	intent, err := provider.ClassifyIntent(ctx, req)
	if err != nil {
		return r.formatLLMFailureReply(ctx, principal.HouseholdID, err), true
	}

	switch intent.Kind {
	case llm.IntentCreatePlan:
		if err := llm.ValidateIntent(req, intent); err != nil {
			return unknownRequestReply(), true
		}
		reply, _ := r.handleCreatePlan(ctx, principal, intent.Request)
		return reply, true

	case llm.IntentConfirmPlan:
		if err := llm.ValidateIntent(req, intent); err != nil {
			return unknownRequestReply(), true
		}
		reply, _ := r.handleConfirmPlan(ctx, principal)
		return reply, true

	case llm.IntentMarkAway:
		change, err := llm.ChangeFor(req, intent)
		if err != nil {
			return unknownRequestReply(), true
		}
		away := change.(household.AwayNightChange)
		if err := r.households.AuthorizeMember(ctx, principal.HouseholdID, principal.MemberID); err != nil {
			return formatHouseholdError(err), true
		}
		newNights, alreadyMarked, errReply := r.applyAwayNights(ctx, principal.HouseholdID, away.MemberID, away.Nights)
		if errReply != "" {
			return errReply, true
		}
		if away.MemberID == principal.MemberID {
			return formatAwayReply("you", "You're", "you were", newNights, alreadyMarked), true
		}
		targetName := away.MemberID
		for _, m := range members {
			if m.ID == away.MemberID && strings.TrimSpace(m.Name) != "" {
				targetName = m.Name
				break
			}
		}
		return formatAwayReply(targetName, targetName+" is", targetName+" was", newNights, alreadyMarked), true

	case llm.IntentReplaceDinner:
		change, err := llm.ChangeFor(req, intent)
		if err != nil {
			return unknownRequestReply(), true
		}
		rep := change.(household.ReplacementChange)
		if err := r.households.AuthorizeMember(ctx, principal.HouseholdID, principal.MemberID); err != nil {
			return formatHouseholdError(err), true
		}
		reply := r.applyDinnerReplacement(ctx, principal.HouseholdID, rep.Night, rep.Request, provider)
		return reply, true

	default:
		if assistant, ok := provider.(llm.PlanningAssistant); ok {
			return r.handlePlanDiscussion(ctx, principal, message, sender, members, assistant), true
		}
		return unknownRequestReply(), true
	}
}

func helpText() string {
	return "You can try:\n" +
		"- plan (view current draft plan)\n" +
		"- plan week (generate a 7-night draft plan)\n" +
		"- away YYYY-MM-DD (mark away nights)\n" +
		"- replace YYYY-MM-DD with <Meal Title> (replace a dinner)\n" +
		"- confirm plan (confirm the current draft)\n" +
		"- recipes / recipe <name> (list or view stored recipes)\n" +
		"- shopping list / add <item> / check <item> / clear shopping list (manage shopping list)"
}

func (r *HouseholdResponder) handleCreatePlan(ctx context.Context, principal auth.Principal, guidance string) (string, error) {
	if err := r.households.AuthorizeMember(ctx, principal.HouseholdID, principal.MemberID); err != nil {
		return formatHouseholdError(err), nil
	}

	start := r.currentTime().UTC()
	nights := make([]string, 7)
	for i := range nights {
		nights[i] = start.AddDate(0, 0, i).Format(time.DateOnly)
	}

	if assistant := r.resolvePlanningAssistant(ctx, principal.HouseholdID); assistant != nil {
		if reply, ok := r.handleIntelligentCreatePlan(ctx, principal.HouseholdID, nights, guidance, assistant); ok {
			return reply, nil
		}
	}

	candidates := r.planCandidates(ctx, principal.HouseholdID)
	dinners, err := r.planner.CreateDraftPlan(ctx, principal.HouseholdID, nights, candidates, nil)
	if err != nil {
		return formatHouseholdError(err), nil
	}

	draft := make([]household.DraftDinner, len(dinners))
	for i, d := range dinners {
		draft[i] = household.DraftDinner{
			Night:       nights[i],
			Title:       d.Title,
			Description: d.Description,
		}
	}
	return FormatDraftPlan(draft), nil
}

func (r *HouseholdResponder) resolvePlanningAssistant(ctx context.Context, householdID string) llm.PlanningAssistant {
	if r.resolveProvider == nil {
		return nil
	}
	provider, err := r.resolveProvider(ctx, householdID)
	if err != nil || provider == nil {
		return nil
	}
	assistant, _ := provider.(llm.PlanningAssistant)
	return assistant
}

func (r *HouseholdResponder) handleIntelligentCreatePlan(ctx context.Context, householdID string, nights []string, guidance string, assistant llm.PlanningAssistant) (string, bool) {
	weekCtx, err := r.buildWeekContext(ctx, householdID, nights)
	if err != nil {
		log.Printf("web: build week context for PlanWeek (household=%s): %v; falling back to deterministic planner", householdID, err)
		return "", false
	}
	currentDraft, _ := r.households.DraftDinners(ctx, householdID)
	storedMeals := r.storedRecipeMeals(ctx, householdID)
	req := llm.PlanWeekRequest{
		Nights:         weekCtx,
		CurrentDraft:   currentDraft,
		StoredRecipes:  storedMeals,
		RecentMessages: r.recentChatTurns(ctx, householdID, 10),
		Guidance:       strings.TrimSpace(guidance),
	}

	proposal, err := assistant.PlanWeek(ctx, req)
	if err != nil {
		log.Printf("web: llm PlanWeek failed (household=%s): %v; falling back to deterministic planner", householdID, err)
		return "", false
	}
	for i := range proposal.Dinners {
		enriched := enrichMealFromStoredRecipes(proposal.Dinners[i].Meal(), storedMeals)
		proposal.Dinners[i].Title = enriched.Title
		proposal.Dinners[i].Description = enriched.Description
		proposal.Dinners[i].Satisfies = enriched.Satisfies
		proposal.Dinners[i].Conflicts = enriched.Conflicts
	}
	if err := llm.ValidatePlanWeek(req, proposal); err != nil {
		log.Printf("web: llm PlanWeek validation failed (household=%s): %v; falling back to deterministic planner", householdID, err)
		return "", false
	}

	byNight := make(map[string]llm.PlannedDinner, len(proposal.Dinners))
	for _, d := range proposal.Dinners {
		byNight[d.Night] = d
	}
	meals := make([]household.Meal, len(nights))
	for i, night := range nights {
		meals[i] = byNight[night].Meal()
	}

	savedMeals, err := r.planner.ApplyDraftPlan(ctx, householdID, nights, meals)
	if err != nil {
		log.Printf("web: ApplyDraftPlan failed (household=%s): %v; falling back to deterministic planner", householdID, err)
		return "", false
	}

	draft := make([]household.DraftDinner, len(savedMeals))
	for i, m := range savedMeals {
		draft[i] = household.DraftDinner{
			Night:       nights[i],
			Title:       m.Title,
			Description: m.Description,
		}
	}
	if note := strings.TrimSpace(proposal.Reply); note != "" {
		return note + "\n\n" + FormatDraftPlan(draft), true
	}
	return FormatDraftPlan(draft), true
}

func (r *HouseholdResponder) applyDinnerReplacement(ctx context.Context, householdID, night, request string, provider llm.Provider) string {
	// If the member named a stored recipe directly or supplied explicit conflict tags, apply it
	// directly without an extra model round-trip.
	if meal, exact := r.matchDirectMeal(ctx, householdID, request); exact {
		if err := r.planner.ReviseDinner(ctx, householdID, night, meal); err != nil {
			return formatHouseholdError(err)
		}
		return fmt.Sprintf("Updated %s to %s.", night, meal.Title)
	}

	assistant, hasAssistant := provider.(llm.PlanningAssistant)
	if !hasAssistant || assistant == nil {
		assistant = r.resolvePlanningAssistant(ctx, householdID)
	}
	if assistant == nil {
		meal := r.resolveMeal(ctx, householdID, request)
		if err := r.planner.ReviseDinner(ctx, householdID, night, meal); err != nil {
			return formatHouseholdError(err)
		}
		return fmt.Sprintf("Updated %s to %s.", night, meal.Title)
	}

	currentDraft, err := r.households.DraftDinners(ctx, householdID)
	if err != nil {
		return formatHouseholdError(err)
	}
	var (
		currentDinner household.DraftDinner
		otherDinners  []household.DraftDinner
		foundNight    bool
	)
	for _, d := range currentDraft {
		if d.Night == night {
			currentDinner = d
			foundNight = true
		} else {
			otherDinners = append(otherDinners, d)
		}
	}
	if !foundNight {
		return formatHouseholdError(household.ErrNightNotDrafted)
	}

	weekCtx, err := r.buildWeekContext(ctx, householdID, []string{night})
	if err != nil {
		return formatHouseholdError(err)
	}
	storedMeals := r.storedRecipeMeals(ctx, householdID)
	req := llm.ReplacementRequest{
		Night:          weekCtx[0],
		CurrentDinner:  currentDinner,
		OtherDinners:   otherDinners,
		StoredRecipes:  storedMeals,
		RecentMessages: r.recentChatTurns(ctx, householdID, 10),
		Request:        request,
	}

	proposal, err := assistant.SuggestReplacement(ctx, req)
	if err != nil {
		return r.formatLLMFailureReply(ctx, householdID, err)
	}
	proposal.Meal = enrichMealFromStoredRecipes(proposal.Meal, storedMeals)
	if err := llm.ValidateReplacement(req, proposal); err != nil {
		return r.formatLLMFailureReply(ctx, householdID, err)
	}
	if err := r.planner.ReviseDinner(ctx, householdID, night, proposal.Meal); err != nil {
		return formatHouseholdError(err)
	}
	if note := strings.TrimSpace(proposal.Reply); note != "" {
		return note
	}
	if desc := strings.TrimSpace(proposal.Meal.Description); desc != "" {
		return fmt.Sprintf("Updated %s to %s — %s", night, proposal.Meal.Title, desc)
	}
	return fmt.Sprintf("Updated %s to %s.", night, proposal.Meal.Title)
}

func (r *HouseholdResponder) handlePlanDiscussion(ctx context.Context, principal auth.Principal, message string, sender household.Member, members []household.Member, assistant llm.PlanningAssistant) string {
	currentDraft, err := r.households.DraftDinners(ctx, principal.HouseholdID)
	if err != nil {
		return formatHouseholdError(err)
	}
	today := r.currentTime().UTC().Format(time.DateOnly)

	nights := make([]string, 0, len(currentDraft))
	for _, d := range currentDraft {
		nights = append(nights, d.Night)
	}
	if len(nights) == 0 {
		start := r.currentTime().UTC()
		for i := range 7 {
			nights = append(nights, start.AddDate(0, 0, i).Format(time.DateOnly))
		}
	}
	weekCtx, err := r.buildWeekContext(ctx, principal.HouseholdID, nights)
	if err != nil {
		return formatHouseholdError(err)
	}

	storedMeals := r.storedRecipeMeals(ctx, principal.HouseholdID)
	req := llm.PlanDiscussionRequest{
		Message:        message,
		Today:          today,
		Sender:         sender,
		Members:        members,
		CurrentDraft:   currentDraft,
		WeekContext:    weekCtx,
		StoredRecipes:  storedMeals,
		RecentMessages: r.recentChatTurns(ctx, principal.HouseholdID, 10),
	}

	discReply, err := assistant.DiscussPlan(ctx, req)
	if err != nil {
		return r.formatLLMFailureReply(ctx, principal.HouseholdID, err)
	}
	for i := range discReply.Updates {
		enriched := enrichMealFromStoredRecipes(discReply.Updates[i].Meal(), storedMeals)
		discReply.Updates[i].Title = enriched.Title
		discReply.Updates[i].Description = enriched.Description
		discReply.Updates[i].Satisfies = enriched.Satisfies
		discReply.Updates[i].Conflicts = enriched.Conflicts
	}
	if err := llm.ValidatePlanDiscussion(req, discReply); err != nil {
		return r.formatLLMFailureReply(ctx, principal.HouseholdID, err)
	}

	if len(discReply.Updates) > 0 {
		if err := r.households.AuthorizeMember(ctx, principal.HouseholdID, principal.MemberID); err != nil {
			return formatHouseholdError(err)
		}
		draftNights := make(map[string]bool, len(currentDraft))
		for _, d := range currentDraft {
			draftNights[d.Night] = true
		}
		for _, u := range discReply.Updates {
			if !draftNights[u.Night] {
				return formatHouseholdError(household.ErrNightNotDrafted)
			}
		}
		for _, u := range discReply.Updates {
			if err := r.planner.ReviseDinner(ctx, principal.HouseholdID, u.Night, u.Meal()); err != nil {
				return formatHouseholdError(err)
			}
		}
		updatedDraft, err := r.households.DraftDinners(ctx, principal.HouseholdID)
		if err == nil && len(updatedDraft) > 0 {
			return strings.TrimSpace(discReply.Reply) + "\n\n" + FormatDraftPlan(updatedDraft)
		}
	}

	return strings.TrimSpace(discReply.Reply)
}

func (r *HouseholdResponder) buildWeekContext(ctx context.Context, householdID string, nights []string) ([]llm.NightContext, error) {
	if len(nights) == 0 {
		return nil, nil
	}
	members, err := r.households.ListMembers(ctx, householdID)
	if err != nil {
		return nil, err
	}
	minNight, maxNight := nights[0], nights[0]
	for _, n := range nights[1:] {
		if n < minNight {
			minNight = n
		}
		if n > maxNight {
			maxNight = n
		}
	}
	awayRows, err := r.households.ListAwayNights(ctx, householdID, minNight, maxNight)
	if err != nil {
		return nil, err
	}
	awayByNight := make(map[string]map[string]bool)
	for _, a := range awayRows {
		if awayByNight[a.Night] == nil {
			awayByNight[a.Night] = make(map[string]bool)
		}
		awayByNight[a.Night][a.MemberID] = true
	}

	out := make([]llm.NightContext, 0, len(nights))
	for _, night := range nights {
		prefs, err := r.households.NightPreferences(ctx, householdID, night)
		if err != nil {
			return nil, err
		}
		weekday := ""
		if t, err := time.Parse(time.DateOnly, night); err == nil {
			weekday = t.Weekday().String()
		}
		var attending, away []string
		for _, m := range members {
			if awayByNight[night][m.ID] {
				away = append(away, m.Name)
			} else {
				attending = append(attending, m.Name)
			}
		}
		out = append(out, llm.NightContext{
			Night:            night,
			Weekday:          weekday,
			AttendingMembers: attending,
			AwayMembers:      away,
			HardConstraints:  prefs.HardConstraints,
			SoftPreferences:  prefs.SoftPreferences,
		})
	}
	return out, nil
}

func (r *HouseholdResponder) storedRecipeMeals(ctx context.Context, householdID string) []household.Meal {
	if r.recipes == nil {
		return nil
	}
	stored, err := r.recipes.List(ctx, householdID)
	if err != nil {
		return nil
	}
	meals := make([]household.Meal, 0, len(stored))
	for _, rec := range stored {
		meals = append(meals, household.Meal{
			Title:       rec.Title,
			Description: rec.Description,
			Satisfies:   append([]string(nil), rec.Satisfies...),
			Conflicts:   append([]string(nil), rec.Conflicts...),
		})
	}
	return meals
}

func (r *HouseholdResponder) recentChatTurns(ctx context.Context, householdID string, limit int) []llm.ChatTurn {
	if r.database == nil || limit <= 0 {
		return nil
	}
	rows, err := r.database.QueryContext(ctx, `
		SELECT role, content
		FROM web_chat_message
		WHERE household_id = ?
		ORDER BY rowid DESC
		LIMIT ?
	`, householdID, limit)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var reversed []llm.ChatTurn
	for rows.Next() {
		var turn llm.ChatTurn
		if err := rows.Scan(&turn.Role, &turn.Content); err != nil {
			return nil
		}
		reversed = append(reversed, turn)
	}
	for i, j := 0, len(reversed)-1; i < j; i, j = i+1, j-1 {
		reversed[i], reversed[j] = reversed[j], reversed[i]
	}
	return reversed
}

func enrichMealFromStoredRecipes(meal household.Meal, stored []household.Meal) household.Meal {
	title := strings.TrimSpace(meal.Title)
	for _, rec := range stored {
		if strings.EqualFold(strings.TrimSpace(rec.Title), title) {
			out := meal
			out.Title = rec.Title
			if strings.TrimSpace(out.Description) == "" {
				out.Description = rec.Description
			}
			out.Satisfies = mergeTags(rec.Satisfies, meal.Satisfies)
			out.Conflicts = mergeTags(rec.Conflicts, meal.Conflicts)
			return out
		}
	}
	return meal
}

func mergeTags(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, tag := range list {
			trimmed := strings.TrimSpace(tag)
			if trimmed == "" {
				continue
			}
			key := strings.ToLower(trimmed)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, trimmed)
		}
	}
	return out
}

func (r *HouseholdResponder) matchDirectMeal(ctx context.Context, householdID, spec string) (household.Meal, bool) {
	title := strings.TrimSpace(spec)
	// Explicit inline conflict tags "(peanuts, dairy)" are always treated as a direct meal spec.
	if open := strings.LastIndex(title, "("); open > 0 && strings.HasSuffix(title, ")") {
		return r.resolveMeal(ctx, householdID, spec), true
	}
	if r.recipes != nil {
		if stored, err := r.recipes.List(ctx, householdID); err == nil {
			for _, rec := range stored {
				if strings.EqualFold(strings.TrimSpace(rec.Title), title) {
					return household.Meal{
						Title:       rec.Title,
						Description: rec.Description,
						Satisfies:   append([]string(nil), rec.Satisfies...),
						Conflicts:   append([]string(nil), rec.Conflicts...),
					}, true
				}
			}
		}
	}
	return household.Meal{}, false
}

func (r *HouseholdResponder) planCandidates(ctx context.Context, householdID string) []household.Meal {
	seen := make(map[string]struct{})
	var candidates []household.Meal

	add := func(m household.Meal) {
		key := strings.ToLower(strings.TrimSpace(m.Title))
		if key == "" {
			return
		}
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		candidates = append(candidates, m)
	}

	if r.recipes != nil {
		if stored, err := r.recipes.List(ctx, householdID); err == nil {
			for _, rec := range stored {
				add(household.Meal{
					Title:       rec.Title,
					Description: rec.Description,
					Satisfies:   append([]string(nil), rec.Satisfies...),
					Conflicts:   append([]string(nil), rec.Conflicts...),
				})
			}
		}
	}

	for _, m := range defaultMealCatalog {
		add(m)
	}
	return candidates
}

// defaultMealCatalog provides a balanced fallback set of weeknight dinners so households without
// stored recipes or a configured LLM can still generate a 7-night draft plan out of the box.
var defaultMealCatalog = []household.Meal{
	{Title: "Roasted Chickpea & Veggie Bowls", Description: "Spiced chickpeas over rice with roasted vegetables", Satisfies: []string{"vegetarian", "vegan", "gluten-free", "dairy-free"}},
	{Title: "Lemon Herb Baked Salmon", Description: "Oven-baked salmon with roasted potatoes and greens", Satisfies: []string{"pescatarian", "gluten-free", "dairy-free"}, Conflicts: []string{"fish"}},
	{Title: "Black Bean & Corn Tacos", Description: "Warm corn tortillas with seasoned black beans and salsa", Satisfies: []string{"vegetarian", "vegan", "gluten-free", "dairy-free", "mexican"}},
	{Title: "Garlic Ginger Tofu Stir-Fry", Description: "Crispy tofu and broccoli in a light ginger-tamari glaze", Satisfies: []string{"vegetarian", "vegan", "gluten-free", "dairy-free", "asian"}, Conflicts: []string{"soy"}},
	{Title: "Mediterranean Lentil Soup", Description: "Hearty red lentil soup with lemon and herbs", Satisfies: []string{"vegetarian", "vegan", "gluten-free", "dairy-free", "mediterranean"}},
	{Title: "Herb Roasted Chicken & Vegetables", Description: "Sheet-pan chicken thighs with carrots and sweet potato", Satisfies: []string{"gluten-free", "dairy-free"}},
	{Title: "Tomato Basil Pasta", Description: "Simmered garlic tomato sauce tossed with pasta and fresh basil", Satisfies: []string{"vegetarian", "vegan", "dairy-free", "italian"}, Conflicts: []string{"gluten"}},
	{Title: "Sweet Potato & Spinach Curry", Description: "Coconut curry with tender sweet potato and baby spinach", Satisfies: []string{"vegetarian", "vegan", "gluten-free", "dairy-free", "indian"}},
	{Title: "Mushroom Risotto", Description: "Creamy arborio rice with sautéed mushrooms and herbs", Satisfies: []string{"vegetarian", "gluten-free", "italian"}, Conflicts: []string{"dairy"}},
	{Title: "Quinoa Stuffed Bell Peppers", Description: "Roasted peppers filled with herbed quinoa, tomatoes, and beans", Satisfies: []string{"vegetarian", "vegan", "gluten-free", "dairy-free"}},
}

func (r *HouseholdResponder) handleViewPlan(ctx context.Context, principal auth.Principal) (string, error) {
	dinners, err := r.households.DraftDinners(ctx, principal.HouseholdID)
	if err != nil {
		return formatHouseholdError(err), nil
	}
	if len(dinners) == 0 {
		return "There is no draft plan yet for your household.", nil
	}
	return FormatDraftPlan(dinners), nil
}

// FormatDraftPlan renders a household's draft dinners as a readable chat message.
func FormatDraftPlan(dinners []household.DraftDinner) string {
	var b strings.Builder
	b.WriteString("Current draft plan:")
	for _, d := range dinners {
		b.WriteString("\n- ")
		b.WriteString(d.Night)
		b.WriteString(": ")
		b.WriteString(d.Title)
		if desc := strings.TrimSpace(d.Description); desc != "" {
			b.WriteString(" — ")
			b.WriteString(desc)
		}
	}
	return b.String()
}

func (r *HouseholdResponder) handleAwayNights(ctx context.Context, principal auth.Principal, message string) (string, error) {
	rawNights := datePattern.FindAllString(message, -1)
	if len(rawNights) == 0 {
		return "Please include at least one date in YYYY-MM-DD format, for example: away 2026-04-20", nil
	}
	if err := r.households.AuthorizeMember(ctx, principal.HouseholdID, principal.MemberID); err != nil {
		return formatHouseholdError(err), nil
	}
	newNights, alreadyMarked, errReply := r.applyAwayNights(ctx, principal.HouseholdID, principal.MemberID, rawNights)
	if errReply != "" {
		return errReply, nil
	}
	return formatAwayReply("you", "You're", "you were", newNights, alreadyMarked), nil
}

func (r *HouseholdResponder) applyAwayNights(ctx context.Context, householdID, memberID string, rawNights []string) (newNights, alreadyMarked []string, errReply string) {
	seen := make(map[string]struct{}, len(rawNights))
	nights := make([]string, 0, len(rawNights))
	for _, n := range rawNights {
		if _, ok := seen[n]; ok {
			continue
		}
		seen[n] = struct{}{}
		nights = append(nights, n)
	}

	today := r.currentTime().UTC().Format(time.DateOnly)
	var pastNights []string
	minNight, maxNight := nights[0], nights[0]
	for _, n := range nights {
		if _, err := time.Parse(time.DateOnly, n); err != nil {
			return nil, nil, fmt.Sprintf("Date %q isn't a valid YYYY-MM-DD date, so nothing was changed.", n)
		}
		if n < today {
			pastNights = append(pastNights, n)
		}
		if n < minNight {
			minNight = n
		}
		if n > maxNight {
			maxNight = n
		}
	}
	if len(pastNights) > 0 {
		return nil, nil, fmt.Sprintf("I can't mark past dates as away (%s). Please use today (%s) or a future date.", strings.Join(pastNights, ", "), today)
	}

	existing, err := r.households.ListAwayNights(ctx, householdID, minNight, maxNight)
	if err != nil {
		return nil, nil, formatHouseholdError(err)
	}
	alreadySet := make(map[string]struct{}, len(existing))
	for _, a := range existing {
		if a.MemberID == memberID {
			alreadySet[a.Night] = struct{}{}
		}
	}

	for _, n := range nights {
		if _, ok := alreadySet[n]; ok {
			alreadyMarked = append(alreadyMarked, n)
		} else {
			newNights = append(newNights, n)
		}
	}

	if len(newNights) == 0 {
		return nil, alreadyMarked, ""
	}
	if err := r.households.RecordAwayNights(ctx, householdID, memberID, newNights...); err != nil {
		return nil, nil, formatHouseholdError(err)
	}
	return newNights, alreadyMarked, ""
}

func formatAwayReply(object, presentSubject, pastSubject string, newNights, alreadyMarked []string) string {
	if len(newNights) == 0 {
		return fmt.Sprintf("%s already marked away on %s.", presentSubject, strings.Join(alreadyMarked, ", "))
	}
	if len(alreadyMarked) > 0 {
		return fmt.Sprintf("Got it, I've marked %s away on %s (%s already marked away on %s).", object, strings.Join(newNights, ", "), pastSubject, strings.Join(alreadyMarked, ", "))
	}
	return fmt.Sprintf("Got it, I've marked %s away on %s.", object, strings.Join(newNights, ", "))
}

func (r *HouseholdResponder) handleReplaceDinner(ctx context.Context, principal auth.Principal, message string) (string, error) {
	night := datePattern.FindString(message)
	if night == "" {
		return "Please specify the night and replacement meal, for example: replace 2026-04-20 with Veggie Tacos", nil
	}

	idx := strings.Index(message, night)
	rest := strings.TrimSpace(message[idx+len(night):])
	lowerRest := strings.ToLower(rest)
	for _, sep := range []string{"with ", "to ", ": "} {
		if strings.HasPrefix(lowerRest, sep) {
			rest = strings.TrimSpace(rest[len(sep):])
			break
		}
	}
	if rest == "" {
		return "Please specify the replacement meal, for example: replace " + night + " with Veggie Tacos", nil
	}

	if err := r.households.AuthorizeMember(ctx, principal.HouseholdID, principal.MemberID); err != nil {
		return formatHouseholdError(err), nil
	}

	return r.applyDinnerReplacement(ctx, principal.HouseholdID, night, rest, nil), nil
}

func (r *HouseholdResponder) resolveMeal(ctx context.Context, householdID, spec string) household.Meal {
	title := spec
	var conflicts []string

	// Support optional inline conflict tags: "Peanut Noodles (peanuts, dairy)"
	if open := strings.LastIndex(title, "("); open > 0 && strings.HasSuffix(title, ")") {
		raw := strings.TrimSpace(title[open+1 : len(title)-1])
		raw = strings.TrimPrefix(strings.ToLower(raw), "conflicts:")
		for _, t := range strings.Split(raw, ",") {
			if cleaned := strings.TrimSpace(t); cleaned != "" {
				conflicts = append(conflicts, cleaned)
			}
		}
		title = strings.TrimSpace(title[:open])
	}

	// If a stored recipe in this household matches the title, use its description and preference tags.
	if r.recipes != nil {
		if stored, err := r.recipes.List(ctx, householdID); err == nil {
			for _, rec := range stored {
				if strings.EqualFold(strings.TrimSpace(rec.Title), title) {
					mergedConflicts := append([]string(nil), rec.Conflicts...)
					mergedConflicts = append(mergedConflicts, conflicts...)
					return household.Meal{
						Title:       rec.Title,
						Description: rec.Description,
						Satisfies:   append([]string(nil), rec.Satisfies...),
						Conflicts:   mergedConflicts,
					}
				}
			}
		}
	}

	return household.Meal{
		Title:     title,
		Conflicts: conflicts,
	}
}

func (r *HouseholdResponder) handleConfirmPlan(ctx context.Context, principal auth.Principal) (string, error) {
	if err := r.households.AuthorizeMember(ctx, principal.HouseholdID, principal.MemberID); err != nil {
		return formatHouseholdError(err), nil
	}
	dinners, err := r.households.DraftDinners(ctx, principal.HouseholdID)
	if err != nil {
		return formatHouseholdError(err), nil
	}
	if len(dinners) == 0 {
		return "There is no draft plan to confirm yet for your household.", nil
	}

	fp := draftPlanFingerprint(dinners)
	var confirmed string
	err = r.database.QueryRowContext(ctx,
		`SELECT fingerprint FROM confirmed_plan WHERE household_id = ?`, principal.HouseholdID,
	).Scan(&confirmed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return formatStorageError("read confirmed plan", err), nil
	}
	if confirmed == fp {
		return "The current draft plan is already confirmed.", nil
	}

	if r.confirmer == nil {
		if err := r.planner.ConfirmPlan(ctx, principal.HouseholdID, principal.MemberID); err != nil {
			return formatHouseholdError(err), nil
		}

		if _, err := r.database.ExecContext(ctx, `
			INSERT INTO confirmed_plan (household_id, fingerprint) VALUES (?, ?)
			ON CONFLICT (household_id) DO UPDATE
			SET fingerprint = excluded.fingerprint, confirmed_at = excluded.confirmed_at
		`, principal.HouseholdID, fp); err != nil {
			return formatStorageError("save confirmed plan", err), nil
		}

		return "Thanks, the plan is confirmed. I'll let everyone know when the recipes and shopping list are ready.", nil
	}

	result, err := r.confirmer.ConfirmPlan(ctx, principal.HouseholdID, principal.MemberID)
	if err != nil {
		return r.formatConfirmationError(ctx, principal.HouseholdID, err), nil
	}

	if err := r.planner.ConfirmPlan(ctx, principal.HouseholdID, principal.MemberID); err != nil {
		return formatHouseholdError(err), nil
	}

	savedList, err := r.saveConfirmedShoppingList(ctx, principal.HouseholdID, result.ShoppingList)
	if err != nil {
		return formatStorageError("save confirmed shopping list", err), nil
	}
	result.ShoppingList = savedList

	if _, err := r.database.ExecContext(ctx, `
		INSERT INTO confirmed_plan (household_id, fingerprint) VALUES (?, ?)
		ON CONFLICT (household_id) DO UPDATE
		SET fingerprint = excluded.fingerprint, confirmed_at = excluded.confirmed_at
	`, principal.HouseholdID, fp); err != nil {
		return formatStorageError("save confirmed plan", err), nil
	}

	return formatConfirmedPlanReply(result), nil
}

func (r *HouseholdResponder) formatConfirmationError(ctx context.Context, householdID string, err error) string {
	switch {
	case errors.Is(err, llm.ErrProviderNotConfigured) && errors.Is(err, recipe.ErrNoSuitableRecipe):
		return "I couldn't confirm the plan yet because some drafted dinners don't match saved recipes and no model provider is configured. Open **Model** settings to connect one (or add matching recipes to your recipe book), then confirm again."
	case errors.Is(err, household.ErrPermissionDenied),
		errors.Is(err, household.ErrHardConstraint),
		errors.Is(err, household.ErrHouseholdNotFound),
		errors.Is(err, household.ErrMemberNotFound),
		errors.Is(err, household.ErrInvalidInput),
		errors.Is(err, recipe.ErrInvalidInput):
		return formatHouseholdError(err)
	default:
		return r.formatLLMFailureReply(ctx, householdID, err)
	}
}

func formatConfirmedPlanReply(result ConfirmedPlanResult) string {
	var b strings.Builder
	b.WriteString("Thanks, the plan is confirmed! Your recipes and shopping list are ready.")
	if len(result.Dinners) > 0 {
		b.WriteString("\n\nRecipes:")
		for _, d := range result.Dinners {
			b.WriteString("\n- ")
			b.WriteString(d.Night)
			b.WriteString(": ")
			title := strings.TrimSpace(d.RecipeTitle)
			if title == "" {
				title = strings.TrimSpace(d.DinnerTitle)
			}
			b.WriteString(title)
			source := "saved"
			if d.Generated {
				source = "generated"
			}
			if d.Portions > 0 {
				b.WriteString(fmt.Sprintf(" (%d servings, %s)", d.Portions, source))
			} else {
				b.WriteString(fmt.Sprintf(" (%s)", source))
			}
		}
	}
	if len(result.ShoppingList.Items) == 0 {
		b.WriteString("\n\nShopping list: no additional items needed (all ingredients are covered by your household staples).")
		return b.String()
	}
	b.WriteString("\n\n")
	b.WriteString(formatShoppingListItems(result.ShoppingList.Items))
	return b.String()
}

func formatShoppingListItems(items []shoppinglist.Item) string {
	var b strings.Builder
	b.WriteString("Shopping list:")
	for _, item := range items {
		mark := "[ ]"
		if item.Checked {
			mark = "[x]"
		}
		b.WriteString("\n- ")
		b.WriteString(mark)
		b.WriteString(" ")
		b.WriteString(item.Name)
		if item.Quantity != 1 || strings.TrimSpace(item.Unit) != "" {
			b.WriteString(" (")
			b.WriteString(formatQuantity(item.Quantity))
			if u := strings.TrimSpace(item.Unit); u != "" {
				b.WriteString(" ")
				b.WriteString(u)
			}
			b.WriteString(")")
		}
	}
	return b.String()
}

func draftPlanFingerprint(dinners []household.DraftDinner) string {
	var b strings.Builder
	for _, d := range dinners {
		b.WriteString(d.Night)
		b.WriteByte('\x00')
		b.WriteString(d.Title)
		b.WriteByte('\x00')
		b.WriteString(d.Description)
		b.WriteByte('\n')
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

func (r *HouseholdResponder) handleListRecipes(ctx context.Context, principal auth.Principal) (string, error) {
	if r.recipes == nil {
		return "Recipe storage is not configured.", nil
	}
	stored, err := r.recipes.List(ctx, principal.HouseholdID)
	if err != nil {
		return formatHouseholdError(err), nil
	}
	if len(stored) == 0 {
		return "Your household recipe book is empty.", nil
	}
	var b strings.Builder
	b.WriteString("Stored recipes:")
	for _, rec := range stored {
		b.WriteString("\n- ")
		b.WriteString(rec.Title)
		if desc := strings.TrimSpace(rec.Description); desc != "" {
			b.WriteString(" — ")
			b.WriteString(desc)
		}
	}
	return b.String(), nil
}

func (r *HouseholdResponder) handleViewRecipe(ctx context.Context, principal auth.Principal, message string) (string, error) {
	if r.recipes == nil {
		return "Recipe storage is not configured.", nil
	}
	query := stripCommandPrefix(message, []string{"view recipe ", "show recipe ", "recipe ", "view recipe", "show recipe", "recipe"})
	if query == "" {
		return "Please name the recipe you want to view, for example: recipe Roast Chicken", nil
	}

	stored, err := r.recipes.List(ctx, principal.HouseholdID)
	if err != nil {
		return formatHouseholdError(err), nil
	}

	var matched *recipe.Recipe
	for i := range stored {
		if strings.EqualFold(stored[i].ID, query) || strings.EqualFold(strings.TrimSpace(stored[i].Title), query) {
			matched = &stored[i]
			break
		}
	}
	if matched == nil {
		return fmt.Sprintf("I couldn't find a recipe named %q in your household recipe book.", query), nil
	}

	var b strings.Builder
	b.WriteString(matched.Title)
	if desc := strings.TrimSpace(matched.Description); desc != "" {
		b.WriteString("\n")
		b.WriteString(desc)
	}
	b.WriteString(fmt.Sprintf("\nServings: %d", matched.Portions))
	if len(matched.Ingredients) > 0 {
		b.WriteString("\nIngredients:")
		for _, ing := range matched.Ingredients {
			b.WriteString("\n- ")
			b.WriteString(formatQuantity(ing.Quantity))
			if u := strings.TrimSpace(ing.Unit); u != "" {
				b.WriteString(" ")
				b.WriteString(u)
			}
			b.WriteString(" ")
			b.WriteString(ing.Name)
		}
	}
	if len(matched.Instructions) > 0 {
		b.WriteString("\nInstructions:")
		for i, step := range matched.Instructions {
			b.WriteString(fmt.Sprintf("\n%d. %s", i+1, step))
		}
	}
	return b.String(), nil
}

func (r *HouseholdResponder) handleViewShoppingList(ctx context.Context, principal auth.Principal) string {
	list, err := loadOpenList(ctx, r.database, principal.HouseholdID)
	if err != nil {
		return formatStorageError("load shopping list", err)
	}
	var items []shoppinglist.Item
	if list != nil {
		items = list.Items
	}

	if len(items) == 0 {
		return "Your shopping list is empty."
	}

	return formatShoppingListItems(items)
}

func (r *HouseholdResponder) handleAddShoppingItem(ctx context.Context, principal auth.Principal, message string) string {
	name := stripCommandPrefix(message, []string{
		"shopping list add ",
		"add to the shopping list ",
		"add to my shopping list ",
		"add to shopping list ",
		"add to the list ",
		"add to my list ",
		"add to list ",
		"we are out of ",
		"we're out of ",
		"out of ",
		"add ",
		"put ",
		"buy ",
		"need ",
		"shopping list add",
		"add",
	})
	name = stripCommandSuffix(name, shoppingListAddSuffixes)
	if name == "" {
		return "Please tell me what item to add, for example: add dishwashing liquid"
	}

	item := shoppinglist.Item{
		ID:       uuid.NewString(),
		Name:     name,
		Quantity: 1,
		Origin:   shoppinglist.ItemManual,
	}
	if err := item.Validate(); err != nil {
		return "That shopping list item isn't valid, so nothing was added."
	}

	var (
		result shoppinglist.Item
		merged bool
	)
	err := r.updateOpenList(ctx, principal.HouseholdID, func(list *shoppinglist.List) *shoppinglist.List {
		if list == nil {
			list = &shoppinglist.List{
				ID:          uuid.NewString(),
				HouseholdID: principal.HouseholdID,
				Week:        r.currentTime().UTC().Format("2006-01-02"),
				Status:      shoppinglist.ListOpen,
			}
		}
		var updated shoppinglist.List
		updated, result, merged = list.AddItem(item)
		return &updated
	})
	if err != nil {
		return formatStorageError("add shopping list item", err)
	}

	if merged && result.Quantity > 1 {
		return fmt.Sprintf("Updated %q on your shopping list (quantity: %s).", result.Name, formatQuantity(result.Quantity))
	}
	return fmt.Sprintf("Added %q to your shopping list.", result.Name)
}

func (r *HouseholdResponder) handleCheckOffItem(ctx context.Context, principal auth.Principal, message string) string {
	name := stripCommandPrefix(message, []string{
		"shopping list check off ",
		"shopping list check ",
		"check off ",
		"check ",
		"mark ",
		"bought ",
		"got ",
	})
	name = stripCommandSuffix(name, shoppingListCheckSuffixes)
	if name == "" {
		return "Please tell me which item to check off, for example: check dishwashing liquid"
	}

	var (
		matched shoppinglist.Item
		result  = shoppinglist.CheckNotFound
	)
	err := r.updateOpenList(ctx, principal.HouseholdID, func(list *shoppinglist.List) *shoppinglist.List {
		if list == nil {
			return nil
		}
		var updated shoppinglist.List
		updated, matched, result = list.CheckOff(name)
		if result != shoppinglist.CheckChecked {
			return nil
		}
		return &updated
	})
	if err != nil {
		return formatStorageError("check off shopping list item", err)
	}
	switch result {
	case shoppinglist.CheckChecked:
		return fmt.Sprintf("Checked off %q on your shopping list.", matched.Name)
	case shoppinglist.CheckAlreadyChecked:
		return fmt.Sprintf("%q is already checked off on your shopping list.", matched.Name)
	default:
		return fmt.Sprintf("I couldn't find %q on your shopping list.", name)
	}
}

func (r *HouseholdResponder) handleClearShoppingList(ctx context.Context, principal auth.Principal) (string, error) {
	if err := r.households.AuthorizeMember(ctx, principal.HouseholdID, principal.MemberID); err != nil {
		return formatHouseholdError(err), nil
	}

	cleared := false
	err := r.updateOpenList(ctx, principal.HouseholdID, func(list *shoppinglist.List) *shoppinglist.List {
		if list == nil || len(list.Items) == 0 {
			return nil
		}
		cleared = true
		updated := list.Clear()
		return &updated
	})
	if err != nil {
		return formatStorageError("clear shopping list", err), nil
	}
	if !cleared {
		return "Your shopping list is already empty.", nil
	}
	return "Cleared your shopping list.", nil
}

func (r *HouseholdResponder) handleClearCheckedShoppingList(ctx context.Context, principal auth.Principal) (string, error) {
	if err := r.households.AuthorizeMember(ctx, principal.HouseholdID, principal.MemberID); err != nil {
		return formatHouseholdError(err), nil
	}

	cleared := false
	err := r.updateOpenList(ctx, principal.HouseholdID, func(list *shoppinglist.List) *shoppinglist.List {
		if list == nil {
			return nil
		}
		updated := list.ClearChecked()
		if len(updated.Items) == len(list.Items) {
			return nil
		}
		cleared = true
		return &updated
	})
	if err != nil {
		return formatStorageError("clear checked shopping list items", err), nil
	}
	if !cleared {
		return "There are no checked items on your shopping list.", nil
	}
	return "Cleared checked items from your shopping list.", nil
}

// queryer is satisfied by both *sql.DB and *sql.Tx.
type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// loadOpenList returns householdID's open shopping list with its items in order, or nil when the
// household has none.
func loadOpenList(ctx context.Context, q queryer, householdID string) (*shoppinglist.List, error) {
	list := shoppinglist.List{HouseholdID: householdID}
	err := q.QueryRowContext(ctx, `
		SELECT id, week, status FROM shopping_list WHERE household_id = ? AND status = 'open'
	`, householdID).Scan(&list.ID, &list.Week, &list.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	rows, err := q.QueryContext(ctx, `
		SELECT id, name, quantity, unit, checked, origin
		FROM shopping_list_item WHERE list_id = ? ORDER BY position
	`, list.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item shoppinglist.Item
		if err := rows.Scan(&item.ID, &item.Name, &item.Quantity, &item.Unit, &item.Checked, &item.Origin); err != nil {
			return nil, err
		}
		list.Items = append(list.Items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for i := range list.Items {
		srcRows, err := q.QueryContext(ctx, `
			SELECT recipe_id, night, dinner_title
			FROM shopping_list_item_source WHERE item_id = ? ORDER BY position
		`, list.Items[i].ID)
		if err != nil {
			return nil, err
		}
		for srcRows.Next() {
			var src shoppinglist.RecipeReference
			if err := srcRows.Scan(&src.RecipeID, &src.Night, &src.DinnerTitle); err != nil {
				_ = srcRows.Close()
				return nil, err
			}
			list.Items[i].Sources = append(list.Items[i].Sources, src)
		}
		if err := srcRows.Err(); err != nil {
			_ = srcRows.Close()
			return nil, err
		}
		_ = srcRows.Close()
	}

	return &list, nil
}

// saveConfirmedShoppingList persists generated as householdID's open shopping list. Any existing
// open list for a different week is archived; manual items on an existing open list for the same
// week are preserved alongside the newly generated items.
func (r *HouseholdResponder) saveConfirmedShoppingList(ctx context.Context, householdID string, generated shoppinglist.List) (shoppinglist.List, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	tx, err := r.database.BeginTx(ctx, nil)
	if err != nil {
		return shoppinglist.List{}, err
	}
	defer func() { _ = tx.Rollback() }()

	existingOpen, err := loadOpenList(ctx, tx, householdID)
	if err != nil {
		return shoppinglist.List{}, err
	}

	var preservedManual []shoppinglist.Item
	if existingOpen != nil {
		if existingOpen.Week != generated.Week {
			if _, err := tx.ExecContext(ctx, `
				UPDATE shopping_list SET status = ? WHERE id = ?
			`, shoppinglist.ListArchived, existingOpen.ID); err != nil {
				return shoppinglist.List{}, err
			}
		} else {
			for _, item := range existingOpen.Items {
				if item.Origin == shoppinglist.ItemManual {
					preservedManual = append(preservedManual, item)
				}
			}
		}
	}

	listID := generated.ID
	if listID == "" {
		listID = uuid.NewString()
	}
	var existingWeekID string
	err = tx.QueryRowContext(ctx, `
		SELECT id FROM shopping_list WHERE household_id = ? AND week = ?
	`, householdID, generated.Week).Scan(&existingWeekID)
	if err == nil {
		listID = existingWeekID
	} else if !errors.Is(err, sql.ErrNoRows) {
		return shoppinglist.List{}, err
	}

	merged := shoppinglist.List{
		ID:          listID,
		HouseholdID: householdID,
		Week:        generated.Week,
		Status:      shoppinglist.ListOpen,
		Items:       append([]shoppinglist.Item(nil), generated.Items...),
	}
	for _, manual := range preservedManual {
		if manual.Checked {
			merged.Items = append(merged.Items, manual)
			continue
		}
		merged, _, _ = merged.AddItem(manual)
	}

	if err := writeShoppingListTx(ctx, tx, merged); err != nil {
		return shoppinglist.List{}, err
	}
	if err := tx.Commit(); err != nil {
		return shoppinglist.List{}, err
	}
	return merged, nil
}

func writeShoppingListTx(ctx context.Context, tx *sql.Tx, list shoppinglist.List) error {
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO shopping_list (id, household_id, week, status) VALUES (?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET week = excluded.week, status = excluded.status
	`, list.ID, list.HouseholdID, list.Week, list.Status); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM shopping_list_item WHERE list_id = ?`, list.ID); err != nil {
		return err
	}
	for i, item := range list.Items {
		itemID := item.ID
		if itemID == "" {
			itemID = uuid.NewString()
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO shopping_list_item (list_id, position, id, name, quantity, unit, checked, origin)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		`, list.ID, i, itemID, item.Name, item.Quantity, item.Unit, item.Checked, item.Origin); err != nil {
			return err
		}
		for j, src := range item.Sources {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO shopping_list_item_source (item_id, position, recipe_id, night, dinner_title)
				VALUES (?, ?, ?, ?, ?)
			`, itemID, j, src.RecipeID, src.Night, src.DinnerTitle); err != nil {
				return err
			}
		}
	}
	return nil
}

// updateOpenList passes householdID's open shopping list (nil when it has none) to change and, in
// the same transaction, stores the list change returns. When change returns nil, nothing is
// written.
func (r *HouseholdResponder) updateOpenList(ctx context.Context, householdID string, change func(*shoppinglist.List) *shoppinglist.List) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	tx, err := r.database.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	list, err := loadOpenList(ctx, tx, householdID)
	if err != nil {
		return err
	}
	updated := change(list)
	if updated == nil {
		return nil
	}
	updated.HouseholdID = householdID
	if err := writeShoppingListTx(ctx, tx, *updated); err != nil {
		return err
	}
	return tx.Commit()
}

func formatStorageError(action string, err error) string {
	log.Printf("web: %s: %v", action, err)
	return "Sorry, something went wrong on my end. Please try again later."
}

var shoppingListAddSuffixes = []string{
	" to the shopping list",
	" to my shopping list",
	" to shopping list",
	" to the list",
	" to my list",
	" to list",
	" on the shopping list",
	" on my shopping list",
	" on shopping list",
	" on the list",
	" on my list",
	" on list",
}

var shoppingListCheckSuffixes = []string{
	" off the shopping list",
	" off my shopping list",
	" off shopping list",
	" off the list",
	" off my list",
	" off list",
	" from the shopping list",
	" from my shopping list",
	" from shopping list",
	" from the list",
	" from my list",
	" from list",
	" as bought",
	" as done",
	" bought",
	" done",
}

func isViewPlanCommand(lower string) bool {
	switch lower {
	case "plan", "draft", "show plan", "view plan", "current plan",
		"show current plan", "view current plan",
		"show draft", "view draft", "show current draft", "view current draft",
		"menu", "what's for dinner", "whats for dinner":
		return true
	}
	return false
}

func isCreatePlanCommand(lower string) bool {
	switch lower {
	case "plan week", "plan the week", "plan this week", "plan my week", "plan dinners",
		"generate plan", "generate a plan", "generate weekly plan", "generate draft", "generate draft plan",
		"new plan", "new weekly plan", "new draft", "new draft plan",
		"create plan", "create a plan", "create weekly plan", "create draft", "create draft plan":
		return true
	}
	return false
}

func isConfirmPlanCommand(lower string) bool {
	switch lower {
	case "confirm", "confirm plan", "confirm draft", "approve", "approve plan":
		return true
	}
	return false
}

func isAwayCommand(lower string) bool {
	return strings.HasPrefix(lower, "away ") ||
		lower == "away" ||
		strings.HasPrefix(lower, "mark away") ||
		strings.HasPrefix(lower, "i'm away") ||
		strings.HasPrefix(lower, "im away") ||
		strings.HasPrefix(lower, "not home")
}

func isReplaceDinnerCommand(lower string) bool {
	return strings.HasPrefix(lower, "replace ") ||
		strings.HasPrefix(lower, "swap ") ||
		strings.HasPrefix(lower, "change ")
}

func isListRecipesCommand(lower string) bool {
	switch lower {
	case "recipes", "list recipes", "show recipes", "recipe book":
		return true
	}
	return false
}

func isViewRecipeCommand(lower string) bool {
	return lower == "recipe" ||
		lower == "view recipe" ||
		lower == "show recipe" ||
		strings.HasPrefix(lower, "recipe ") ||
		strings.HasPrefix(lower, "view recipe ") ||
		strings.HasPrefix(lower, "show recipe ")
}

func isViewShoppingListCommand(lower string) bool {
	switch lower {
	case "shopping list",
		"show shopping list", "show my shopping list", "show the shopping list",
		"view shopping list", "view my shopping list", "view the shopping list",
		"what's on shopping list", "what's on the shopping list", "what's on my shopping list",
		"whats on shopping list", "whats on the shopping list", "whats on my shopping list",
		"groceries", "list":
		return true
	}
	return false
}

func isClearShoppingListCommand(lower string) bool {
	switch lower {
	case "clear shopping list", "clear the shopping list", "clear my shopping list",
		"shopping list clear",
		"empty shopping list", "empty the shopping list", "empty my shopping list",
		"clear list", "clear the list", "clear my list",
		"empty list", "empty the list", "empty my list",
		"clear groceries", "empty groceries":
		return true
	}
	return false
}

func isClearCheckedShoppingListCommand(lower string) bool {
	switch lower {
	case "clear checked", "clear checked items", "clear bought", "clear completed",
		"remove checked", "remove checked items",
		"shopping list clear checked":
		return true
	}
	return false
}

func isAddShoppingItemCommand(lower string) bool {
	if lower == "add" || lower == "shopping list add" {
		return true
	}
	for _, prefix := range []string{
		"shopping list add ",
		"add ",
		"buy ",
		"need ",
		"we are out of ",
		"we're out of ",
		"out of ",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	if strings.HasPrefix(lower, "put ") {
		for _, suffix := range shoppingListAddSuffixes {
			if strings.HasSuffix(lower, suffix) {
				return true
			}
		}
	}
	return false
}

func isCheckOffItemCommand(lower string) bool {
	for _, prefix := range []string{
		"shopping list check off ",
		"shopping list check ",
		"check off ",
		"check ",
		"bought ",
		"got ",
	} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	if strings.HasPrefix(lower, "mark ") {
		for _, suffix := range []string{" as bought", " as done", " bought", " done"} {
			if strings.HasSuffix(lower, suffix) {
				return true
			}
		}
	}
	return false
}

func stripCommandPrefix(message string, prefixes []string) string {
	lower := strings.ToLower(message)
	for _, p := range prefixes {
		if strings.HasPrefix(lower, p) {
			return strings.TrimSpace(message[len(p):])
		}
	}
	return strings.TrimSpace(message)
}

func stripCommandSuffix(message string, suffixes []string) string {
	lower := strings.ToLower(message)
	for _, s := range suffixes {
		if strings.HasSuffix(lower, s) {
			return strings.TrimSpace(message[:len(message)-len(s)])
		}
	}
	return strings.TrimSpace(message)
}

func formatQuantity(q float64) string {
	return strconv.FormatFloat(q, 'f', -1, 64)
}

func formatHouseholdError(err error) string {
	switch {
	case errors.Is(err, household.ErrPermissionDenied):
		return "Sorry, you don't have permission to do that, so nothing was changed."
	case errors.Is(err, household.ErrHardConstraint):
		return "I can't do that because it would break a strict requirement, such as someone's allergy or diet, so nothing was changed."
	case errors.Is(err, household.ErrNoSuitableMeal):
		return "I couldn't find a meal that meets everyone's strict requirements."
	case errors.Is(err, household.ErrNightNotDrafted):
		return "That night isn't part of your current draft plan, so nothing was changed."
	case errors.Is(err, household.ErrMemberNotFound):
		return "I couldn't find that person in your household."
	case errors.Is(err, household.ErrHouseholdNotFound):
		return "I couldn't find your household."
	case errors.Is(err, household.ErrInvalidInput), errors.Is(err, recipe.ErrInvalidInput):
		return "Some details were missing or not valid, so nothing was changed."
	default:
		return "Sorry, something went wrong on my end. Please try again later."
	}
}
