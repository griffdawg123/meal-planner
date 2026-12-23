package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/griffdawg123/meal-planner/auth"
	mealdb "github.com/griffdawg123/meal-planner/db"
	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/llm"
	"github.com/griffdawg123/meal-planner/recipe"
	"github.com/griffdawg123/meal-planner/web"
	_ "modernc.org/sqlite"
)

func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	database, err := sql.Open("sqlite", "file::memory:?cache=shared&_foreign_keys=on")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	database.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = database.Close() })
	if err := mealdb.ApplySchema(context.Background(), database); err != nil {
		t.Fatalf("apply schema: %v", err)
	}
	return database
}

func TestNewWebServerProviderConfig(t *testing.T) {
	t.Run("unconfigured starts cleanly", func(t *testing.T) {
		t.Setenv(llm.ProviderBaseURLEnv, "")
		t.Setenv(llm.ProviderModelEnv, "")
		t.Setenv(llm.ProviderAPIKeyEnv, "")
		t.Setenv(llm.ProviderAPIKeyFileEnv, "")

		srv, err := newWebServer(openTestDB(t), web.LoggingMagicLinkSender)
		if err != nil {
			t.Fatalf("newWebServer returned error when unconfigured: %v", err)
		}
		if srv == nil {
			t.Fatal("newWebServer returned nil server")
		}
	})

	t.Run("invalid env fails fast", func(t *testing.T) {
		t.Setenv(llm.ProviderBaseURLEnv, "https://api.example.com/v1")
		t.Setenv(llm.ProviderModelEnv, "")
		t.Setenv(llm.ProviderAPIKeyEnv, "")
		t.Setenv(llm.ProviderAPIKeyFileEnv, "")

		_, err := newWebServer(openTestDB(t), web.LoggingMagicLinkSender)
		if !errors.Is(err, llm.ErrInvalidProviderConfig) {
			t.Fatalf("newWebServer error = %v, want wrapping ErrInvalidProviderConfig", err)
		}
	})

	t.Run("valid env starts cleanly", func(t *testing.T) {
		t.Setenv(llm.ProviderBaseURLEnv, "https://api.example.com/v1")
		t.Setenv(llm.ProviderModelEnv, "gpt-4o-mini")
		t.Setenv(llm.ProviderAPIKeyEnv, "test-key")
		t.Setenv(llm.ProviderAPIKeyFileEnv, "")

		srv, err := newWebServer(openTestDB(t), web.LoggingMagicLinkSender)
		if err != nil {
			t.Fatalf("newWebServer returned error with valid config: %v", err)
		}
		if srv == nil {
			t.Fatal("newWebServer returned nil server")
		}
	})
}

// Concurrent chat requests write chat history and shopping lists from several pooled
// connections at once. Without a busy timeout and immediate transactions, SQLite rejects the
// overlapping writes with SQLITE_BUSY and the requests fail with 500s.
func TestConcurrentChatRequestsAgainstFileDatabase(t *testing.T) {
	ctx := context.Background()
	t.Setenv(llm.ProviderBaseURLEnv, "")
	t.Setenv(llm.ProviderModelEnv, "")
	t.Setenv(llm.ProviderAPIKeyEnv, "")
	t.Setenv(llm.ProviderAPIKeyFileEnv, "")

	database, err := openDatabase(ctx, filepath.Join(t.TempDir(), "meal-planner.db"))
	if err != nil {
		t.Fatalf("openDatabase: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	srv, err := newWebServer(database, web.LoggingMagicLinkSender)
	if err != nil {
		t.Fatalf("newWebServer: %v", err)
	}

	households := household.NewService(database)
	authentication := auth.NewService(database)
	var cookies []*http.Cookie
	for _, email := range []string{"alice@example.com", "bob@example.com"} {
		hh, err := households.CreateHousehold(ctx, "Home "+email, "UTC", "Member")
		if err != nil {
			t.Fatalf("create household: %v", err)
		}
		if err := authentication.LinkEmail(ctx, hh.ID, hh.CreatorID, email); err != nil {
			t.Fatalf("link email: %v", err)
		}
		link, err := authentication.RequestMagicLink(ctx, email)
		if err != nil {
			t.Fatalf("request magic link: %v", err)
		}
		session, err := authentication.VerifyMagicLink(ctx, link)
		if err != nil {
			t.Fatalf("verify magic link: %v", err)
		}
		cookies = append(cookies, &http.Cookie{Name: web.SessionCookieName, Value: session.Token})
	}

	const perHousehold = 25
	var wg sync.WaitGroup
	failures := make(chan string, perHousehold*len(cookies))
	for _, cookie := range cookies {
		for i := range perHousehold {
			wg.Add(1)
			go func() {
				defer wg.Done()
				body := fmt.Sprintf(`{"message":"add item %d"}`, i)
				req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				req.AddCookie(cookie)
				rec := httptest.NewRecorder()
				srv.ServeHTTP(rec, req)
				if rec.Code != http.StatusOK {
					failures <- fmt.Sprintf("%s: status %d: %s", body, rec.Code, rec.Body.String())
				}
			}()
		}
	}
	wg.Wait()
	close(failures)
	for f := range failures {
		t.Error(f)
	}

	for _, cookie := range cookies {
		req := httptest.NewRequest(http.MethodGet, "/api/messages", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var out struct {
			Messages []web.Message `json:"messages"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
			t.Fatalf("decode messages: %v", err)
		}
		if len(out.Messages) != 2*perHousehold {
			t.Errorf("household history has %d messages, want %d", len(out.Messages), 2*perHousehold)
		}

		body := `{"message":"shopping list"}`
		req = httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(body))
		req.AddCookie(cookie)
		rec = httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var chat struct {
			Reply web.Message `json:"reply"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&chat); err != nil {
			t.Fatalf("decode chat: %v", err)
		}
		if got := strings.Count(chat.Reply.Content, "\n- [ ] item "); got != perHousehold {
			t.Errorf("shopping list has %d items, want %d:\n%s", got, perHousehold, chat.Reply.Content)
		}
	}
}

func TestWebServerPlanConfirmationGeneratesPersistedShoppingList(t *testing.T) {
	ctx := context.Background()
	t.Setenv(llm.ProviderBaseURLEnv, "")
	t.Setenv(llm.ProviderModelEnv, "")
	t.Setenv(llm.ProviderAPIKeyEnv, "")
	t.Setenv(llm.ProviderAPIKeyFileEnv, "")

	database := openTestDB(t)
	srv, err := newWebServer(database, web.LoggingMagicLinkSender)
	if err != nil {
		t.Fatalf("newWebServer: %v", err)
	}

	households := household.NewService(database)
	authentication := auth.NewService(database)
	recipes := recipe.NewService(database)

	hh, err := households.CreateHousehold(ctx, "Home", "Australia/Melbourne", "Alice")
	if err != nil {
		t.Fatalf("create household: %v", err)
	}
	if err := authentication.LinkEmail(ctx, hh.ID, hh.CreatorID, "alice@example.com"); err != nil {
		t.Fatalf("link email: %v", err)
	}
	link, err := authentication.RequestMagicLink(ctx, "alice@example.com")
	if err != nil {
		t.Fatalf("request magic link: %v", err)
	}
	session, err := authentication.VerifyMagicLink(ctx, link)
	if err != nil {
		t.Fatalf("verify magic link: %v", err)
	}
	cookie := &http.Cookie{Name: web.SessionCookieName, Value: session.Token}

	if _, err := households.AddStaple(ctx, hh.ID, "salt"); err != nil {
		t.Fatalf("add staple: %v", err)
	}
	if _, err := recipes.Create(ctx, hh.ID, recipe.Recipe{
		Title:    "Pasta Marinara",
		Portions: 2,
		Ingredients: []recipe.Ingredient{
			{Name: "Spaghetti", Quantity: 250, Unit: "g"},
			{Name: "Tomatoes", Quantity: 2, Unit: "cans"},
			{Name: "Salt", Quantity: 1, Unit: "tsp"},
		},
		Instructions: []string{"Cook pasta and toss with tomato sauce."},
		Source:       recipe.Source{Type: recipe.Manual},
	}); err != nil {
		t.Fatalf("create recipe: %v", err)
	}
	if err := households.ReplaceDraftDinners(ctx, hh.ID, household.DraftDinner{
		Night:       "2026-05-01",
		Title:       "Pasta Marinara",
		Description: "Simple weeknight pasta",
	}); err != nil {
		t.Fatalf("replace draft dinners: %v", err)
	}

	sendChat := func(msg string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(fmt.Sprintf(`{"message":%q}`, msg)))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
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

	reply := sendChat("confirm plan")
	for _, want := range []string{
		"Thanks, the plan is confirmed!",
		"2026-05-01: Pasta Marinara (2 servings, saved)",
		"- [ ] Spaghetti (250 g)",
		"- [ ] Tomatoes (2 can)",
	} {
		if !strings.Contains(reply, want) {
			t.Errorf("confirm plan reply missing %q:\n%s", want, reply)
		}
	}
	if strings.Contains(strings.ToLower(reply), "salt") {
		t.Errorf("confirm plan reply included excluded staple salt:\n%s", reply)
	}

	listReply := sendChat("shopping list")
	for _, want := range []string{"- [ ] Spaghetti (250 g)", "- [ ] Tomatoes (2 can)"} {
		if !strings.Contains(listReply, want) {
			t.Errorf("shopping list reply missing %q:\n%s", want, listReply)
		}
	}

	// Re-confirming the same draft reports already confirmed.
	if got := sendChat("confirm plan"); got != "The current draft plan is already confirmed." {
		t.Errorf("second confirm plan = %q, want already confirmed", got)
	}
}

func TestWebServerPlanWeekDoesNotDuplicateDraftMessage(t *testing.T) {
	ctx := context.Background()
	t.Setenv(llm.ProviderBaseURLEnv, "")
	t.Setenv(llm.ProviderModelEnv, "")
	t.Setenv(llm.ProviderAPIKeyEnv, "")
	t.Setenv(llm.ProviderAPIKeyFileEnv, "")

	database := openTestDB(t)
	srv, err := newWebServer(database, web.LoggingMagicLinkSender)
	if err != nil {
		t.Fatalf("newWebServer: %v", err)
	}

	households := household.NewService(database)
	authentication := auth.NewService(database)
	hh, err := households.CreateHousehold(ctx, "Home", "Australia/Melbourne", "Alice")
	if err != nil {
		t.Fatalf("create household: %v", err)
	}
	if err := authentication.LinkEmail(ctx, hh.ID, hh.CreatorID, "alice@example.com"); err != nil {
		t.Fatalf("link email: %v", err)
	}
	link, err := authentication.RequestMagicLink(ctx, "alice@example.com")
	if err != nil {
		t.Fatalf("request magic link: %v", err)
	}
	session, err := authentication.VerifyMagicLink(ctx, link)
	if err != nil {
		t.Fatalf("verify magic link: %v", err)
	}
	cookie := &http.Cookie{Name: web.SessionCookieName, Value: session.Token}

	chatReq := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"message":"plan week"}`))
	chatReq.Header.Set("Content-Type", "application/json")
	chatReq.AddCookie(cookie)
	chatRec := httptest.NewRecorder()
	srv.ServeHTTP(chatRec, chatReq)
	if chatRec.Code != http.StatusOK {
		t.Fatalf("POST /api/chat plan week: status %d: %s", chatRec.Code, chatRec.Body.String())
	}

	listReq := httptest.NewRequest(http.MethodGet, "/api/messages", nil)
	listReq.AddCookie(cookie)
	listRec := httptest.NewRecorder()
	srv.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/messages: status %d: %s", listRec.Code, listRec.Body.String())
	}
	var out struct {
		Messages []web.Message `json:"messages"`
	}
	if err := json.NewDecoder(listRec.Body).Decode(&out); err != nil {
		t.Fatalf("decode messages: %v", err)
	}
	if len(out.Messages) != 2 {
		t.Fatalf("GET /api/messages returned %d messages, want 2: %+v", len(out.Messages), out.Messages)
	}
	if out.Messages[0].Role != "user" || out.Messages[0].Content != "plan week" {
		t.Errorf("message[0] = %+v, want user 'plan week'", out.Messages[0])
	}
	if out.Messages[1].Role != "assistant" || !strings.HasPrefix(out.Messages[1].Content, "Current draft plan:") {
		t.Errorf("message[1] = %+v, want assistant draft plan", out.Messages[1])
	}
}
