package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/llm"
)

func TestValidatePlanWeek(t *testing.T) {
	req := llm.PlanWeekRequest{
		Nights: []llm.NightContext{
			{
				Night:   "2026-12-23",
				Weekday: "Wednesday",
				HardConstraints: []household.Preference{
					{Kind: household.Hard, Category: household.Allergy, Value: "peanuts"},
				},
			},
			{
				Night:   "2026-12-24",
				Weekday: "Thursday",
			},
		},
	}

	t.Run("accepts valid plan", func(t *testing.T) {
		err := llm.ValidatePlanWeek(req, llm.PlanWeekProposal{
			Reply: "Here is your peanut-free plan.",
			Dinners: []llm.PlannedDinner{
				{Night: "2026-12-23", Title: "Tomato Pasta", Description: "Simple pasta"},
				{Night: "2026-12-24", Title: "Black Bean Tacos", Description: "Warm tacos"},
			},
		})
		if err != nil {
			t.Fatalf("ValidatePlanWeek valid: %v", err)
		}
	})

	t.Run("rejects hard constraint violation", func(t *testing.T) {
		err := llm.ValidatePlanWeek(req, llm.PlanWeekProposal{
			Dinners: []llm.PlannedDinner{
				{Night: "2026-12-23", Title: "Pad Thai", Conflicts: []string{"peanuts"}},
				{Night: "2026-12-24", Title: "Black Bean Tacos"},
			},
		})
		if !errors.Is(err, llm.ErrInvalidResponse) {
			t.Fatalf("error = %v, want ErrInvalidResponse", err)
		}
	})

	t.Run("rejects duplicate or missing nights", func(t *testing.T) {
		err := llm.ValidatePlanWeek(req, llm.PlanWeekProposal{
			Dinners: []llm.PlannedDinner{
				{Night: "2026-12-23", Title: "Pasta"},
				{Night: "2026-12-23", Title: "Soup"},
			},
		})
		if !errors.Is(err, llm.ErrInvalidResponse) {
			t.Fatalf("error = %v, want ErrInvalidResponse", err)
		}
	})
}

func TestValidateReplacementAndDiscussion(t *testing.T) {
	night := llm.NightContext{
		Night:   "2026-12-23",
		Weekday: "Wednesday",
		HardConstraints: []household.Preference{
			{Kind: household.Hard, Category: household.Allergy, Value: "fish"},
		},
	}

	if err := llm.ValidateReplacement(
		llm.ReplacementRequest{Night: night, Request: "something light"},
		llm.ReplacementProposal{Meal: household.Meal{Title: "Baked Salmon", Conflicts: []string{"fish"}}},
	); !errors.Is(err, llm.ErrInvalidResponse) {
		t.Fatalf("ValidateReplacement blocked meal: got %v, want ErrInvalidResponse", err)
	}

	if err := llm.ValidatePlanDiscussion(
		llm.PlanDiscussionRequest{WeekContext: []llm.NightContext{night}},
		llm.PlanDiscussionReply{Reply: "How about spicy tofu wraps or lentil soup?"},
	); err != nil {
		t.Fatalf("ValidatePlanDiscussion brainstorming: %v", err)
	}

	if err := llm.ValidatePlanDiscussion(
		llm.PlanDiscussionRequest{WeekContext: []llm.NightContext{night}},
		llm.PlanDiscussionReply{
			Reply: "Swapped Wednesday!",
			Updates: []llm.PlannedDinner{
				{Night: "2026-12-23", Title: "Fish Tacos", Conflicts: []string{"fish"}},
			},
		},
	); !errors.Is(err, llm.ErrInvalidResponse) {
		t.Fatalf("ValidatePlanDiscussion blocked update: got %v, want ErrInvalidResponse", err)
	}
}

func TestOpenAIAndAnthropicPlanningAssistantAdapters(t *testing.T) {
	t.Setenv("TEST_PLAN_KEY", "secret-test-key")

	t.Run("OpenAICompatibleProvider implements PlanWeek, SuggestReplacement, DiscussPlan", func(t *testing.T) {
		var sawPrompts []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			userMsg := body.Messages[len(body.Messages)-1].Content
			sawPrompts = append(sawPrompts, userMsg)

			var replyJSON string
			switch {
			case strings.Contains(userMsg, "Nights to plan:"):
				replyJSON = `{"reply":"Planned a light week!","dinners":[{"night":"2026-12-23","title":"Family Pasta","description":"Reused recipe","satisfies":["italian"],"conflicts":[]}]}`
			case strings.Contains(userMsg, "Target night:"):
				replyJSON = `{"reply":"Swapped to something zesty!","title":"Spicy Tofu Wraps","description":"Crisp lettuce wraps","satisfies":["spicy"],"conflicts":[]}`
			default:
				replyJSON = `{"reply":"You could swap Wednesday to a light soup.","updates":[]}`
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]string{"role": "assistant", "content": replyJSON}},
				},
			})
		}))
		defer srv.Close()

		p, err := llm.NewOpenAICompatibleProvider(llm.ProviderConfig{
			Provider: "custom",
			BaseURL:  srv.URL,
			Model:    "chat",
		}, srv.Client())
		if err != nil {
			t.Fatalf("NewOpenAICompatibleProvider: %v", err)
		}

		plan, err := p.PlanWeek(context.Background(), llm.PlanWeekRequest{
			Nights:        []llm.NightContext{{Night: "2026-12-23", Weekday: "Wednesday"}},
			StoredRecipes: []household.Meal{{Title: "Family Pasta"}},
			Guidance:      "keep it light",
		})
		if err != nil || len(plan.Dinners) != 1 || plan.Dinners[0].Title != "Family Pasta" {
			t.Fatalf("PlanWeek = %+v, err = %v", plan, err)
		}

		rep, err := p.SuggestReplacement(context.Background(), llm.ReplacementRequest{
			Night:   llm.NightContext{Night: "2026-12-23", Weekday: "Wednesday"},
			Request: "something light and spicy",
		})
		if err != nil || rep.Meal.Title != "Spicy Tofu Wraps" {
			t.Fatalf("SuggestReplacement = %+v, err = %v", rep, err)
		}

		disc, err := p.DiscussPlan(context.Background(), llm.PlanDiscussionRequest{
			Message: "Wednesday feels heavy",
			Today:   "2026-12-23",
			Sender:  household.Member{Name: "Alex"},
		})
		if err != nil || !strings.Contains(disc.Reply, "light soup") {
			t.Fatalf("DiscussPlan = %+v, err = %v", disc, err)
		}
		if len(sawPrompts) != 3 || !strings.Contains(sawPrompts[0], "keep it light") {
			t.Errorf("unexpected prompts sent: %v", sawPrompts)
		}
	})

	t.Run("AnthropicProvider implements PlanWeek, SuggestReplacement, DiscussPlan", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			userMsg := body.Messages[0].Content
			var replyJSON string
			switch {
			case strings.Contains(userMsg, "Nights to plan:"):
				replyJSON = `{"reply":"Here you go.","dinners":[{"night":"2026-12-23","title":"Herb Chicken","description":"Sheet-pan dinner","satisfies":[],"conflicts":[]}]}`
			case strings.Contains(userMsg, "Target night:"):
				replyJSON = `{"reply":"Updated!","title":"Thai Green Curry","description":"Fragrant curry","satisfies":["spicy"],"conflicts":[]}`
			default:
				replyJSON = `{"reply":"Looks balanced!","updates":[]}`
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"content": []map[string]string{{"type": "text", "text": replyJSON}},
			})
		}))
		defer srv.Close()

		p, err := llm.NewAnthropicProvider(llm.ProviderConfig{
			Provider: "anthropic",
			BaseURL:  srv.URL,
			Model:    "claude-sonnet-4-20250514",
			APIKey:   "env:TEST_PLAN_KEY",
		}, srv.Client())
		if err != nil {
			t.Fatalf("NewAnthropicProvider: %v", err)
		}

		plan, err := p.PlanWeek(context.Background(), llm.PlanWeekRequest{
			Nights: []llm.NightContext{{Night: "2026-12-23", Weekday: "Wednesday"}},
		})
		if err != nil || len(plan.Dinners) != 1 || plan.Dinners[0].Title != "Herb Chicken" {
			t.Fatalf("Anthropic PlanWeek = %+v, err = %v", plan, err)
		}
		rep, err := p.SuggestReplacement(context.Background(), llm.ReplacementRequest{
			Night:   llm.NightContext{Night: "2026-12-23", Weekday: "Wednesday"},
			Request: "something spicy",
		})
		if err != nil || rep.Meal.Title != "Thai Green Curry" {
			t.Fatalf("Anthropic SuggestReplacement = %+v, err = %v", rep, err)
		}
		disc, err := p.DiscussPlan(context.Background(), llm.PlanDiscussionRequest{
			Message: "How does this week look?",
			Today:   "2026-12-23",
			Sender:  household.Member{Name: "Alex"},
		})
		if err != nil || disc.Reply != "Looks balanced!" {
			t.Fatalf("Anthropic DiscussPlan = %+v, err = %v", disc, err)
		}
	})
}
