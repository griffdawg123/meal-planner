package llm

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/griffdawg123/meal-planner/household"
)

// ChatTurn is one recent message in the household's chat thread, passed as conversational context
// so the planning assistant can handle multi-turn back-and-forth about the coming week.
type ChatTurn struct {
	Role    string
	Content string
}

// NightContext describes one dinner night's attendance and resolved preferences.
type NightContext struct {
	Night            string
	Weekday          string
	AttendingMembers []string
	AwayMembers      []string
	HardConstraints  []household.Preference
	SoftPreferences  []household.WeightedPreference
}

// PlannedDinner is one night's proposed meal from the planning assistant.
type PlannedDinner struct {
	Night       string
	Title       string
	Description string
	Satisfies   []string
	Conflicts   []string
}

// Meal converts PlannedDinner into a household.Meal for deterministic constraint checks.
func (d PlannedDinner) Meal() household.Meal {
	return household.Meal{
		Title:       strings.TrimSpace(d.Title),
		Description: strings.TrimSpace(d.Description),
		Satisfies:   d.Satisfies,
		Conflicts:   d.Conflicts,
	}
}

// PlanWeekRequest asks the model to propose a tailored weekly dinner draft for Nights.
type PlanWeekRequest struct {
	Nights         []NightContext
	CurrentDraft   []household.DraftDinner
	StoredRecipes  []household.Meal
	RecentMessages []ChatTurn
	Guidance       string
}

// PlanWeekProposal is the model's proposed weekly dinner plan plus an optional conversational note.
type PlanWeekProposal struct {
	Reply   string
	Dinners []PlannedDinner
}

// ReplacementRequest asks the model to propose one concrete replacement dinner for Night.
type ReplacementRequest struct {
	Night          NightContext
	CurrentDinner  household.DraftDinner
	OtherDinners   []household.DraftDinner
	StoredRecipes  []household.Meal
	RecentMessages []ChatTurn
	Request        string
}

// ReplacementProposal is the model's proposed replacement dinner plus an optional conversational note.
type ReplacementProposal struct {
	Reply string
	Meal  household.Meal
}

// PlanDiscussionRequest asks the model to engage in conversational back-and-forth about the
// household's coming week—answering questions, brainstorming ideas, or proposing targeted updates
// to one or more drafted nights.
type PlanDiscussionRequest struct {
	Message        string
	Today          string
	Sender         household.Member
	Members        []household.Member
	CurrentDraft   []household.DraftDinner
	WeekContext    []NightContext
	StoredRecipes  []household.Meal
	RecentMessages []ChatTurn
}

// PlanDiscussionReply is the model's conversational response and any optional targeted dinner
// updates to apply to the draft plan.
type PlanDiscussionReply struct {
	Reply   string
	Updates []PlannedDinner
}

// PlanningAssistant is an optional interface implemented by model providers that support
// intelligent weekly draft planning, meal replacement suggestions, and multi-turn planning
// discussion. Every returned proposal must be checked with ValidatePlanWeek, ValidateReplacement,
// or ValidatePlanDiscussion and enforced by household.Planner before mutating stored state.
type PlanningAssistant interface {
	PlanWeek(ctx context.Context, request PlanWeekRequest) (PlanWeekProposal, error)
	SuggestReplacement(ctx context.Context, request ReplacementRequest) (ReplacementProposal, error)
	DiscussPlan(ctx context.Context, request PlanDiscussionRequest) (PlanDiscussionReply, error)
}

// ValidatePlanWeek verifies that proposal contains exactly one valid, non-blocked dinner for every
// night in request.Nights.
func ValidatePlanWeek(request PlanWeekRequest, proposal PlanWeekProposal) error {
	if len(request.Nights) == 0 {
		return invalid("plan week request has no nights")
	}
	byNight := make(map[string]NightContext, len(request.Nights))
	for _, n := range request.Nights {
		byNight[n.Night] = n
	}
	if len(proposal.Dinners) != len(request.Nights) {
		return invalid("plan has %d dinners, want %d", len(proposal.Dinners), len(request.Nights))
	}
	seen := make(map[string]struct{}, len(request.Nights))
	for _, d := range proposal.Dinners {
		nightCtx, ok := byNight[d.Night]
		if !ok {
			return invalid("plan includes unexpected night %q", d.Night)
		}
		if _, dup := seen[d.Night]; dup {
			return invalid("plan includes duplicate night %q", d.Night)
		}
		seen[d.Night] = struct{}{}
		meal := d.Meal()
		if meal.Title == "" {
			return invalid("dinner on %s has no title", d.Night)
		}
		if household.Blocked(meal, nightCtx.HardConstraints) {
			return invalid("dinner %q on %s breaks a hard constraint", meal.Title, d.Night)
		}
	}
	return nil
}

// ValidateReplacement verifies that proposal has a non-blank title and does not break any hard
// constraint for request.Night.
func ValidateReplacement(request ReplacementRequest, proposal ReplacementProposal) error {
	title := strings.TrimSpace(proposal.Meal.Title)
	if title == "" {
		return invalid("replacement dinner has no title")
	}
	if household.Blocked(proposal.Meal, request.Night.HardConstraints) {
		return invalid("replacement dinner %q on %s breaks a hard constraint", title, request.Night.Night)
	}
	return nil
}

// ValidatePlanDiscussion verifies that reply has a non-blank conversational Reply and that any
// optional dinner Updates have valid, unique YYYY-MM-DD nights, non-blank titles, and do not break
// hard constraints for nights present in request.WeekContext.
func ValidatePlanDiscussion(request PlanDiscussionRequest, reply PlanDiscussionReply) error {
	if strings.TrimSpace(reply.Reply) == "" {
		return invalid("discussion reply is empty")
	}
	byNight := make(map[string]NightContext, len(request.WeekContext))
	for _, n := range request.WeekContext {
		byNight[n.Night] = n
	}
	seen := make(map[string]struct{}, len(reply.Updates))
	for _, u := range reply.Updates {
		if _, err := time.Parse(time.DateOnly, u.Night); err != nil {
			return invalid("update night %q is not a YYYY-MM-DD date", u.Night)
		}
		if _, dup := seen[u.Night]; dup {
			return invalid("discussion reply has duplicate update for %s", u.Night)
		}
		seen[u.Night] = struct{}{}
		meal := u.Meal()
		if meal.Title == "" {
			return invalid("update on %s has no title", u.Night)
		}
		if nightCtx, ok := byNight[u.Night]; ok {
			if household.Blocked(meal, nightCtx.HardConstraints) {
				return invalid("update %q on %s breaks a hard constraint", meal.Title, u.Night)
			}
		} else if len(request.WeekContext) > 0 {
			return invalid("update night %q is not in the current week context", u.Night)
		}
	}
	return nil
}

type plannedDinnerJSON struct {
	Night       string   `json:"night"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Satisfies   []string `json:"satisfies"`
	Conflicts   []string `json:"conflicts"`
}

type planWeekJSON struct {
	Reply   string              `json:"reply"`
	Dinners []plannedDinnerJSON `json:"dinners"`
}

type replacementJSON struct {
	Reply       string   `json:"reply"`
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Satisfies   []string `json:"satisfies"`
	Conflicts   []string `json:"conflicts"`
}

type discussionJSON struct {
	Reply   string              `json:"reply"`
	Updates []plannedDinnerJSON `json:"updates"`
}

const planWeekSystemPrompt = `You are a thoughtful household meal-planning assistant. Propose a varied, practical weekly dinner plan for the requested nights.
Rules:
- Honor EVERY hard constraint for each night without exception. Never include an allergen or break a hard dietary restriction for anyone attending that night.
- Favor soft preferences by weight, and respect any member guidance (such as quick weeknights, vegetarian days, or specific cuisines).
- Prefer reusing suitable stored recipes from the household's recipe book when they fit (using their exact title), and propose fresh, concrete, appetizing dinner ideas for remaining nights.
- Avoid repeating the same meal across the week.
- Return only a single JSON object with keys:
  - "reply": short, friendly 1-2 sentence note summarizing how the plan fits the household's preferences/request
  - "dinners": array with exactly one object per requested night:
    {"night": "YYYY-MM-DD", "title": string, "description": string, "satisfies": [string], "conflicts": [string]}`

const replacementSystemPrompt = `You are a thoughtful household meal-planning assistant proposing a concrete replacement dinner for one night of a household's draft plan.
Rules:
- Honor EVERY hard constraint for that night without exception.
- Match the member's request (for example "something lighter and spicy" -> propose an actual concrete dish, never copy the description verbatim as the title).
- Prefer a suitable stored recipe from the household's recipe book if one fits the request, otherwise invent a delicious, practical dinner that complements the rest of the week without repeating another drafted night.
- Return only a single JSON object with keys:
  - "reply": short, friendly 1-2 sentence conversational confirmation explaining the new choice
  - "title": concrete dish title
  - "description": short 1-sentence description
  - "satisfies": array of preference values this meal fulfills
  - "conflicts": array of preference values this meal violates (must not violate any hard constraint)`

const discussionSystemPrompt = `You are a helpful, conversational household meal-planning assistant collaborating with a household on their coming week's dinner plan.
Rules:
- You can answer questions about the current plan, brainstorm meal ideas, suggest swaps, discuss dietary trade-offs, or apply specific dinner changes the user asked for.
- Honor EVERY hard constraint for each night without exception.
- If the user is asking for ideas, opinions, or brainstorming without asking to change a specific night yet, leave "updates" as an empty array [] and give a concise, helpful conversational reply.
- If the user asks to update, swap, or change one or more specific nights in the current draft (for example "swap Tuesday and Thursday to quick meals" or "make Friday Thai instead"), include those concrete updated dinners in "updates" using exact YYYY-MM-DD dates from the current draft.
- Never invent dates outside the current draft in "updates".
- Return only a single JSON object with keys:
  - "reply": helpful, natural conversational reply (concise, warm, and practical)
  - "updates": array (usually empty unless the user asked to change specific drafted nights) of:
    {"night": "YYYY-MM-DD", "title": string, "description": string, "satisfies": [string], "conflicts": [string]}`

func formatNightContext(b *strings.Builder, n NightContext) {
	if n.Weekday != "" {
		fmt.Fprintf(b, "- %s (%s)", n.Night, n.Weekday)
	} else {
		fmt.Fprintf(b, "- %s", n.Night)
	}
	if len(n.AttendingMembers) > 0 {
		fmt.Fprintf(b, " | attending: %s", strings.Join(n.AttendingMembers, ", "))
	}
	if len(n.AwayMembers) > 0 {
		fmt.Fprintf(b, " | away: %s", strings.Join(n.AwayMembers, ", "))
	}
	b.WriteByte('\n')
	if len(n.HardConstraints) > 0 {
		var parts []string
		for _, c := range n.HardConstraints {
			parts = append(parts, fmt.Sprintf("[%s] %s", c.Category, c.Value))
		}
		fmt.Fprintf(b, "  Hard constraints (MUST honor): %s\n", strings.Join(parts, "; "))
	}
	if len(n.SoftPreferences) > 0 {
		var parts []string
		for _, p := range n.SoftPreferences {
			parts = append(parts, fmt.Sprintf("[%s] %s (%.1f)", p.Category, p.Value, p.Weight))
		}
		fmt.Fprintf(b, "  Soft preferences: %s\n", strings.Join(parts, "; "))
	}
}

func formatStoredRecipesSection(b *strings.Builder, recipes []household.Meal) {
	if len(recipes) == 0 {
		return
	}
	b.WriteString("Stored household recipes (reuse exact titles when suitable):\n")
	for _, rec := range recipes {
		fmt.Fprintf(b, "- %s", rec.Title)
		if desc := strings.TrimSpace(rec.Description); desc != "" {
			fmt.Fprintf(b, " — %s", desc)
		}
		if len(rec.Satisfies) > 0 {
			fmt.Fprintf(b, " [satisfies: %s]", strings.Join(rec.Satisfies, ", "))
		}
		if len(rec.Conflicts) > 0 {
			fmt.Fprintf(b, " [conflicts: %s]", strings.Join(rec.Conflicts, ", "))
		}
		b.WriteByte('\n')
	}
}

func formatRecentChatSection(b *strings.Builder, turns []ChatTurn) {
	if len(turns) == 0 {
		return
	}
	b.WriteString("Recent conversation:\n")
	for _, t := range turns {
		content := strings.TrimSpace(t.Content)
		if content == "" {
			continue
		}
		if runes := []rune(content); len(runes) > 400 {
			content = string(runes[:400]) + "..."
		}
		fmt.Fprintf(b, "- %s: %s\n", t.Role, content)
	}
}

func formatPlanWeekUserPrompt(req PlanWeekRequest) string {
	var b strings.Builder
	b.WriteString("Nights to plan:\n")
	for _, n := range req.Nights {
		formatNightContext(&b, n)
	}
	if len(req.CurrentDraft) > 0 {
		b.WriteString("Current draft plan:\n")
		for _, d := range req.CurrentDraft {
			fmt.Fprintf(&b, "- %s: %s", d.Night, d.Title)
			if desc := strings.TrimSpace(d.Description); desc != "" {
				fmt.Fprintf(&b, " — %s", desc)
			}
			b.WriteByte('\n')
		}
	}
	formatStoredRecipesSection(&b, req.StoredRecipes)
	formatRecentChatSection(&b, req.RecentMessages)
	if guidance := strings.TrimSpace(req.Guidance); guidance != "" {
		fmt.Fprintf(&b, "Member guidance: %s\n", guidance)
	}
	return b.String()
}

func formatReplacementUserPrompt(req ReplacementRequest) string {
	var b strings.Builder
	b.WriteString("Target night:\n")
	formatNightContext(&b, req.Night)
	if strings.TrimSpace(req.CurrentDinner.Title) != "" {
		fmt.Fprintf(&b, "Current dinner on %s: %s", req.CurrentDinner.Night, req.CurrentDinner.Title)
		if desc := strings.TrimSpace(req.CurrentDinner.Description); desc != "" {
			fmt.Fprintf(&b, " — %s", desc)
		}
		b.WriteByte('\n')
	}
	if len(req.OtherDinners) > 0 {
		b.WriteString("Other nights in this week's draft (avoid duplicates):\n")
		for _, d := range req.OtherDinners {
			fmt.Fprintf(&b, "- %s: %s\n", d.Night, d.Title)
		}
	}
	formatStoredRecipesSection(&b, req.StoredRecipes)
	formatRecentChatSection(&b, req.RecentMessages)
	fmt.Fprintf(&b, "Member request: %s\n", req.Request)
	return b.String()
}

func formatDiscussionUserPrompt(req PlanDiscussionRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Today: %s\n", formatTodayWithWeekday(req.Today))
	fmt.Fprintf(&b, "Sender: %s\n", req.Sender.Name)
	if len(req.Members) > 0 {
		var names []string
		for _, m := range req.Members {
			names = append(names, m.Name)
		}
		fmt.Fprintf(&b, "Household members: %s\n", strings.Join(names, ", "))
	}
	if len(req.CurrentDraft) > 0 {
		b.WriteString("Current draft plan:\n")
		for _, d := range req.CurrentDraft {
			fmt.Fprintf(&b, "- %s: %s", d.Night, d.Title)
			if desc := strings.TrimSpace(d.Description); desc != "" {
				fmt.Fprintf(&b, " — %s", desc)
			}
			b.WriteByte('\n')
		}
	} else {
		b.WriteString("Current draft plan: none yet.\n")
	}
	if len(req.WeekContext) > 0 {
		b.WriteString("Week constraints & attendance:\n")
		for _, n := range req.WeekContext {
			formatNightContext(&b, n)
		}
	}
	formatStoredRecipesSection(&b, req.StoredRecipes)
	formatRecentChatSection(&b, req.RecentMessages)
	fmt.Fprintf(&b, "Latest message from %s: %s\n", req.Sender.Name, req.Message)
	return b.String()
}

func formatTodayWithWeekday(today string) string {
	if t, err := time.Parse(time.DateOnly, today); err == nil {
		return fmt.Sprintf("%s (%s)", today, t.Weekday().String())
	}
	return today
}

func decodePlannedDinners(items []plannedDinnerJSON) []PlannedDinner {
	out := make([]PlannedDinner, len(items))
	for i, item := range items {
		out[i] = PlannedDinner{
			Night:       strings.TrimSpace(item.Night),
			Title:       strings.TrimSpace(item.Title),
			Description: strings.TrimSpace(item.Description),
			Satisfies:   item.Satisfies,
			Conflicts:   item.Conflicts,
		}
	}
	return out
}
