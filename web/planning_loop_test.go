package web_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/llm"
	"github.com/griffdawg123/meal-planner/recipe"
	"github.com/griffdawg123/meal-planner/web"
)

type stubPlanningAssistant struct {
	classifyFn   func(ctx context.Context, req llm.IntentRequest) (llm.Intent, error)
	planWeekFn   func(ctx context.Context, req llm.PlanWeekRequest) (llm.PlanWeekProposal, error)
	replaceFn    func(ctx context.Context, req llm.ReplacementRequest) (llm.ReplacementProposal, error)
	discussFn    func(ctx context.Context, req llm.PlanDiscussionRequest) (llm.PlanDiscussionReply, error)
	planWeekReqs []llm.PlanWeekRequest
	replaceReqs  []llm.ReplacementRequest
	discussReqs  []llm.PlanDiscussionRequest
}

func (s *stubPlanningAssistant) GenerateRecipe(_ context.Context, _ llm.RecipeRequest) (llm.Recipe, error) {
	return llm.Recipe{}, nil
}

func (s *stubPlanningAssistant) ClassifyIntent(ctx context.Context, req llm.IntentRequest) (llm.Intent, error) {
	return s.classifyFn(ctx, req)
}

func (s *stubPlanningAssistant) PlanWeek(ctx context.Context, req llm.PlanWeekRequest) (llm.PlanWeekProposal, error) {
	s.planWeekReqs = append(s.planWeekReqs, req)
	return s.planWeekFn(ctx, req)
}

func (s *stubPlanningAssistant) SuggestReplacement(ctx context.Context, req llm.ReplacementRequest) (llm.ReplacementProposal, error) {
	s.replaceReqs = append(s.replaceReqs, req)
	return s.replaceFn(ctx, req)
}

func (s *stubPlanningAssistant) DiscussPlan(ctx context.Context, req llm.PlanDiscussionRequest) (llm.PlanDiscussionReply, error) {
	s.discussReqs = append(s.discussReqs, req)
	return s.discussFn(ctx, req)
}

func TestIntelligentBackAndForthPlanningLoop(t *testing.T) {
	ctx := context.Background()
	fixedNow := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC) // Wednesday

	assistant := &stubPlanningAssistant{
		classifyFn: func(_ context.Context, req llm.IntentRequest) (llm.Intent, error) {
			lower := strings.ToLower(req.Message)
			switch {
			case strings.Contains(lower, "plan"):
				return llm.Intent{Kind: llm.IntentCreatePlan, Request: req.Message}, nil
			case strings.Contains(lower, "swap wednesday to something lighter"):
				return llm.Intent{
					Kind:    llm.IntentReplaceDinner,
					Nights:  []string{"2026-12-23"},
					Request: "something lighter and spicy",
				}, nil
			default:
				return llm.Intent{Kind: llm.IntentUnknown}, nil
			}
		},
		planWeekFn: func(_ context.Context, req llm.PlanWeekRequest) (llm.PlanWeekProposal, error) {
			dinners := make([]llm.PlannedDinner, len(req.Nights))
			titles := []string{
				"Creamy Mushroom Pasta",
				"Chickpea Tacos",
				"Ginger Tofu Stir-Fry",
				"Veggie Fajita Bowls",
				"Margherita Flatbread",
				"Roasted Red Pepper Soup",
				"Cozy Lentil Stew",
			}
			for i, n := range req.Nights {
				dinners[i] = llm.PlannedDinner{
					Night:       n.Night,
					Title:       titles[i],
					Description: "Tailored dinner",
					Satisfies:   []string{"vegetarian"},
				}
			}
			return llm.PlanWeekProposal{
				Reply:   "Built a vegetarian week with a cozy stew on Sunday!",
				Dinners: dinners,
			}, nil
		},
		replaceFn: func(_ context.Context, req llm.ReplacementRequest) (llm.ReplacementProposal, error) {
			return llm.ReplacementProposal{
				Reply: "Swapped Wednesday to Spicy Thai Basil Tofu Wraps — light and zesty.",
				Meal: household.Meal{
					Title:       "Spicy Thai Basil Tofu Wraps",
					Description: "Crisp lettuce wraps with spiced tofu",
					Satisfies:   []string{"vegetarian", "spicy"},
				},
			}, nil
		},
		discussFn: func(_ context.Context, req llm.PlanDiscussionRequest) (llm.PlanDiscussionReply, error) {
			if strings.Contains(strings.ToLower(req.Message), "swap thursday and friday") {
				return llm.PlanDiscussionReply{
					Reply: "Done — switched Thursday and Friday to quick 20-minute meals.",
					Updates: []llm.PlannedDinner{
						{Night: "2026-12-24", Title: "20-Minute Sesame Noodles", Description: "Fast weeknight noodles"},
						{Night: "2026-12-25", Title: "Crispy Black Bean Quesadillas", Description: "Quick skillet quesadillas"},
					},
				}, nil
			}
			return llm.PlanDiscussionReply{
				Reply: "Wednesday's Creamy Mushroom Pasta is rich — we could swap it for spicy tofu wraps or a citrus quinoa salad.",
			}, nil
		},
	}

	env := newTestEnv(t, nil)
	recipes := recipe.NewService(env.db)
	planner := household.NewPlanner(env.households, &household.DraftPlanEvents{})
	responder := web.NewHouseholdResponder(env.db, env.households, planner, recipes).
		WithNow(func() time.Time { return fixedNow }).
		WithProvider(assistant)
	env.server = web.NewServer(web.Config{
		Auth:       env.auth,
		Households: env.households,
		Recipes:    recipes,
		Database:   env.db,
		MagicLinkSender: web.MagicLinkSenderFunc(func(_ context.Context, email, verifyURL string) error {
			env.sentLinks[email] = verifyURL
			return nil
		}),
		Responder: responder,
	})

	hhID, _ := env.createLinkedMember(t, "Home", "Alex", "alex@example.com")
	cookie := env.signIn(t, "alex@example.com")

	if _, err := env.households.AddPreference(ctx, hhID, "", sql.NullInt16{}, "peanuts", household.Allergy, household.Hard); err != nil {
		t.Fatalf("add hard allergy: %v", err)
	}

	sendChat := func(msg string) string {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"message": msg})
		req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		env.server.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/chat %q: status %d: %s", msg, rec.Code, rec.Body.String())
		}
		var out struct {
			Reply web.Message `json:"reply"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
			t.Fatalf("decode reply: %v", err)
		}
		return out.Reply.Content
	}

	// Turn 1: Natural-language weekly plan generation with guidance.
	reply1 := sendChat("Plan a vegetarian week with cozy Sunday stew")
	if !strings.Contains(reply1, "Built a vegetarian week") || !strings.Contains(reply1, "2026-12-23: Creamy Mushroom Pasta") {
		t.Fatalf("Turn 1 reply = %q", reply1)
	}
	if len(assistant.planWeekReqs) != 1 || len(assistant.planWeekReqs[0].Nights[0].HardConstraints) != 1 {
		t.Fatalf("PlanWeek did not receive hard constraints: %+v", assistant.planWeekReqs)
	}

	// Turn 2: Conversational brainstorming back-and-forth (no draft mutation).
	reply2 := sendChat("Wednesday feels a bit heavy, what lighter ideas do you have?")
	if !strings.Contains(reply2, "spicy tofu wraps") {
		t.Fatalf("Turn 2 reply = %q", reply2)
	}
	if len(assistant.discussReqs) != 1 || len(assistant.discussReqs[0].RecentMessages) < 2 {
		t.Fatalf("DiscussPlan did not receive recent chat history: %+v", assistant.discussReqs)
	}

	// Turn 3: Intelligent single-night replacement from natural description.
	reply3 := sendChat("Swap Wednesday to something lighter and spicy")
	if !strings.Contains(reply3, "Spicy Thai Basil Tofu Wraps") {
		t.Fatalf("Turn 3 reply = %q", reply3)
	}

	// Turn 4: Multi-night conversational update via DiscussPlan.
	reply4 := sendChat("Also swap Thursday and Friday to quick 20-minute meals")
	if !strings.Contains(reply4, "20-Minute Sesame Noodles") || !strings.Contains(reply4, "Crispy Black Bean Quesadillas") {
		t.Fatalf("Turn 4 reply = %q", reply4)
	}

	// Verify final persisted draft reflects all revisions cleanly.
	draft, err := env.households.DraftDinners(ctx, hhID)
	if err != nil {
		t.Fatalf("DraftDinners: %v", err)
	}
	byNight := make(map[string]string, len(draft))
	for _, d := range draft {
		byNight[d.Night] = d.Title
	}
	if byNight["2026-12-23"] != "Spicy Thai Basil Tofu Wraps" ||
		byNight["2026-12-24"] != "20-Minute Sesame Noodles" ||
		byNight["2026-12-25"] != "Crispy Black Bean Quesadillas" {
		t.Fatalf("unexpected final draft: %+v", byNight)
	}

	// Turn 5: Deterministic hard-constraint enforcement blocks unsafe model proposals.
	assistant.replaceFn = func(_ context.Context, _ llm.ReplacementRequest) (llm.ReplacementProposal, error) {
		return llm.ReplacementProposal{
			Reply: "How about peanut noodles?",
			Meal:  household.Meal{Title: "Peanut Noodles", Conflicts: []string{"peanuts"}},
		}, nil
	}
	reply5 := sendChat("Swap Wednesday to something lighter and spicy")
	if strings.Contains(reply5, "Peanut Noodles") {
		t.Fatalf("unsafe peanut meal was not rejected: %q", reply5)
	}
	draftAfter, _ := env.households.DraftDinners(ctx, hhID)
	if draftAfter[0].Title != "Spicy Thai Basil Tofu Wraps" {
		t.Fatalf("draft was mutated by rejected replacement: %+v", draftAfter[0])
	}
}
