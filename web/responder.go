package web

import (
	"context"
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

// HouseholdResponder connects web chat messages to real household, planning, recipe, and
// shopping-list operations, scoped to the authenticated principal's household.
type HouseholdResponder struct {
	households      *household.Service
	planner         *household.Planner
	recipes         *recipe.Service
	resolveProvider ProviderResolver
	providerConfigs *llm.ProviderConfigs
	now             func() time.Time

	mu             sync.RWMutex
	lists          map[string]*shoppinglist.List
	confirmedPlans map[string]string
}

// NewHouseholdResponder returns a ChatResponder backed by households, planner, and recipes.
func NewHouseholdResponder(households *household.Service, planner *household.Planner, recipes *recipe.Service) *HouseholdResponder {
	return &HouseholdResponder{
		households:     households,
		planner:        planner,
		recipes:        recipes,
		now:            time.Now,
		lists:          make(map[string]*shoppinglist.List),
		confirmedPlans: make(map[string]string),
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
		return llm.NewOpenAICompatibleProvider(cfg, nil)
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
		return r.handleViewShoppingList(principal), nil

	case isClearCheckedShoppingListCommand(lower):
		return r.handleClearCheckedShoppingList(ctx, principal)

	case isClearShoppingListCommand(lower):
		return r.handleClearShoppingList(ctx, principal)

	case isCheckOffItemCommand(lower):
		return r.handleCheckOffItem(principal, normalized), nil

	case isAddShoppingItemCommand(lower):
		return r.handleAddShoppingItem(principal, normalized), nil

	default:
		if reply, handled := r.tryLLMFallback(ctx, principal, normalized); handled {
			return reply, nil
		}
		return unknownRequestReply(), nil
	}
}

func unknownRequestReply() string {
	return "I didn't understand that request. " + helpText()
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
		Today:   time.Now().UTC().Format(time.DateOnly),
	}

	intent, err := provider.ClassifyIntent(ctx, req)
	if err != nil {
		return r.formatLLMFailureReply(ctx, principal.HouseholdID, err), true
	}

	switch intent.Kind {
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
		meal := r.resolveMeal(ctx, principal.HouseholdID, rep.Request)
		if err := r.planner.ReviseDinner(ctx, principal.HouseholdID, rep.Night, meal); err != nil {
			return formatHouseholdError(err), true
		}
		return fmt.Sprintf("Updated %s to %s.", rep.Night, meal.Title), true

	default:
		return unknownRequestReply(), true
	}
}

func helpText() string {
	return "You can try:\n" +
		"- plan (view current draft plan)\n" +
		"- away YYYY-MM-DD (mark away nights)\n" +
		"- replace YYYY-MM-DD with <Meal Title> (replace a dinner)\n" +
		"- confirm plan (confirm the current draft)\n" +
		"- recipes / recipe <name> (list or view stored recipes)\n" +
		"- shopping list / add <item> / check <item> / clear shopping list (manage shopping list)"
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

	meal := r.resolveMeal(ctx, principal.HouseholdID, rest)
	if err := r.planner.ReviseDinner(ctx, principal.HouseholdID, night, meal); err != nil {
		return formatHouseholdError(err), nil
	}
	return fmt.Sprintf("Updated %s to %s.", night, meal.Title), nil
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
	r.mu.RLock()
	alreadyConfirmed := r.confirmedPlans[principal.HouseholdID] == fp
	r.mu.RUnlock()
	if alreadyConfirmed {
		return "The current draft plan is already confirmed.", nil
	}

	if err := r.planner.ConfirmPlan(ctx, principal.HouseholdID, principal.MemberID); err != nil {
		return formatHouseholdError(err), nil
	}

	r.mu.Lock()
	r.confirmedPlans[principal.HouseholdID] = fp
	r.mu.Unlock()

	return "Thanks, the plan is confirmed. I'll let everyone know when the recipes and shopping list are ready.", nil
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
	return b.String()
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

func (r *HouseholdResponder) handleViewShoppingList(principal auth.Principal) string {
	r.mu.RLock()
	list := r.lists[principal.HouseholdID]
	var items []shoppinglist.Item
	if list != nil {
		items = append(items, list.Items...)
	}
	r.mu.RUnlock()

	if len(items) == 0 {
		return "Your shopping list is empty."
	}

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

func (r *HouseholdResponder) handleAddShoppingItem(principal auth.Principal, message string) string {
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

	r.mu.Lock()
	list := r.lists[principal.HouseholdID]
	if list == nil {
		list = &shoppinglist.List{
			ID:          uuid.NewString(),
			HouseholdID: principal.HouseholdID,
			Week:        r.currentTime().UTC().Format("2006-01-02"),
			Status:      shoppinglist.ListOpen,
		}
		r.lists[principal.HouseholdID] = list
	}
	updated, result, merged := list.AddItem(item)
	*list = updated
	r.mu.Unlock()

	if merged && result.Quantity > 1 {
		return fmt.Sprintf("Updated %q on your shopping list (quantity: %s).", result.Name, formatQuantity(result.Quantity))
	}
	return fmt.Sprintf("Added %q to your shopping list.", result.Name)
}

func (r *HouseholdResponder) handleCheckOffItem(principal auth.Principal, message string) string {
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

	r.mu.Lock()
	defer r.mu.Unlock()

	list := r.lists[principal.HouseholdID]
	if list == nil {
		return fmt.Sprintf("I couldn't find %q on your shopping list.", name)
	}
	updated, matched, result := list.CheckOff(name)
	switch result {
	case shoppinglist.CheckChecked:
		*list = updated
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

	r.mu.Lock()
	defer r.mu.Unlock()

	list := r.lists[principal.HouseholdID]
	if list == nil || len(list.Items) == 0 {
		return "Your shopping list is already empty.", nil
	}
	*list = list.Clear()
	return "Cleared your shopping list.", nil
}

func (r *HouseholdResponder) handleClearCheckedShoppingList(ctx context.Context, principal auth.Principal) (string, error) {
	if err := r.households.AuthorizeMember(ctx, principal.HouseholdID, principal.MemberID); err != nil {
		return formatHouseholdError(err), nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	list := r.lists[principal.HouseholdID]
	if list == nil || len(list.Items) == 0 {
		return "There are no checked items on your shopping list.", nil
	}
	cleared := list.ClearChecked()
	if len(cleared.Items) == len(list.Items) {
		return "There are no checked items on your shopping list.", nil
	}
	*list = cleared
	return "Cleared checked items from your shopping list.", nil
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
