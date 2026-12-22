package web_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/griffdawg123/meal-planner/auth"
	mealdb "github.com/griffdawg123/meal-planner/db"
	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/llm"
	"github.com/griffdawg123/meal-planner/recipe"
	"github.com/griffdawg123/meal-planner/shoppinglist"
	"github.com/griffdawg123/meal-planner/web"
)

// persistentApp is one run of the web app against a SQLite file. Starting a new
// persistentApp on the same path simulates a server restart or redeploy: it opens
// a new connection pool, reapplies the schema, and builds fresh services.
type persistentApp struct {
	*testEnv
	responder *web.HouseholdResponder
}

func startPersistentApp(t *testing.T, path string) *persistentApp {
	t.Helper()
	ctx := context.Background()

	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: "_foreign_keys=on"}).String()
	database, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := mealdb.ApplySchema(ctx, database); err != nil {
		t.Fatalf("apply schema: %v", err)
	}

	households := household.NewService(database)
	planner := household.NewPlanner(households, &household.DraftPlanEvents{})
	responder := web.NewHouseholdResponder(database, households, planner, recipe.NewService(database))

	env := &testEnv{
		db:         database,
		auth:       auth.NewService(database),
		households: households,
		sentLinks:  make(map[string]string),
	}
	env.server = web.NewServer(web.Config{
		Auth:       env.auth,
		Households: households,
		Database:   database,
		MagicLinkSender: web.MagicLinkSenderFunc(func(_ context.Context, email, verifyURL string) error {
			env.sentLinks[email] = verifyURL
			return nil
		}),
		Responder: responder,
	})
	return &persistentApp{testEnv: env, responder: responder}
}

// stop closes the app's connection pool, as a process exit would.
func (a *persistentApp) stop(t *testing.T) {
	t.Helper()
	if err := a.db.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}
}

func (a *persistentApp) chat(t *testing.T, cookie *http.Cookie, message string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"message": message})
	req := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	a.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/chat %q status = %d: %s", message, rec.Code, rec.Body.String())
	}
	var out struct {
		Reply web.Message `json:"reply"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatalf("decode chat response: %v", err)
	}
	return out.Reply.Content
}

func (a *persistentApp) messages(t *testing.T, cookie *http.Cookie) []web.Message {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/messages", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	a.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/messages status = %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Messages []web.Message `json:"messages"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatalf("decode messages: %v", err)
	}
	return out.Messages
}

// respond calls the responder directly, so reading state does not add chat history.
func (a *persistentApp) respond(t *testing.T, principal auth.Principal, message string) string {
	t.Helper()
	reply, err := a.responder.Respond(context.Background(), principal, message)
	if err != nil {
		t.Fatalf("Respond(%q): %v", message, err)
	}
	return reply
}

func assertMessagesEqual(t *testing.T, label string, got, want []web.Message) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %d messages, want %d:\ngot  %+v\nwant %+v", label, len(got), len(want), got, want)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.ID != w.ID || g.HouseholdID != w.HouseholdID || g.MemberID != w.MemberID ||
			g.Role != w.Role || g.Content != w.Content || !g.CreatedAt.Equal(w.CreatedAt) {
			t.Errorf("%s: message %d = %+v, want %+v", label, i, g, w)
		}
	}
}

func TestChatShoppingListAndConfirmedPlanSurviveRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "meal-planner.db")

	app := startPersistentApp(t, path)
	hhA, memberA := app.createLinkedMember(t, "House A", "Alice", "alice@example.com")
	hhB, memberB := app.createLinkedMember(t, "House B", "Bob", "bob@example.com")
	alice := auth.Principal{HouseholdID: hhA, MemberID: memberA}
	bob := auth.Principal{HouseholdID: hhB, MemberID: memberB}
	aliceCookie := app.signIn(t, "alice@example.com")
	bobCookie := app.signIn(t, "bob@example.com")

	// Both households have the same draft, so a confirmed-plan record that is not scoped by
	// household would make Bob's first confirmation look like a repeat.
	sameDraft := []household.DraftDinner{
		{Night: "2026-04-20", Title: "Roast Chicken", Description: "Lemon and herbs"},
		{Night: "2026-04-21", Title: "Pasta Marinara"},
	}
	for _, hh := range []string{hhA, hhB} {
		if err := app.households.SaveDraftDinners(ctx, hh, sameDraft...); err != nil {
			t.Fatalf("save draft dinners: %v", err)
		}
	}

	if err := app.server.PostAssistantMessage(ctx, hhA, "Your draft plan is ready."); err != nil {
		t.Fatalf("PostAssistantMessage: %v", err)
	}
	for _, msg := range []string{
		"add milk", "add milk", "add milk", // merges to quantity 3
		"add eggs", "check eggs", // stays checked
		"add bread", "check bread", "add bread", // re-adding a checked item unchecks it at quantity 1
		"add dishwashing liquid",
		"confirm plan",
	} {
		app.chat(t, aliceCookie, msg)
	}
	app.chat(t, bobCookie, "add apples")

	wantAliceList := "Shopping list:\n" +
		"- [ ] milk (3)\n" +
		"- [x] eggs\n" +
		"- [ ] bread\n" +
		"- [ ] dishwashing liquid"
	wantBobList := "Shopping list:\n- [ ] apples"
	if got := app.respond(t, alice, "shopping list"); got != wantAliceList {
		t.Fatalf("Alice's list before restart = %q, want %q", got, wantAliceList)
	}
	aliceHistory := app.messages(t, aliceCookie)
	bobHistory := app.messages(t, bobCookie)
	if len(aliceHistory) != 21 { // 1 posted draft + 10 user/assistant pairs
		t.Fatalf("Alice history before restart has %d messages, want 21", len(aliceHistory))
	}
	if aliceHistory[0].Role != "assistant" || aliceHistory[0].Content != "Your draft plan is ready." {
		t.Fatalf("Alice history[0] = %+v, want the posted assistant message", aliceHistory[0])
	}
	if aliceHistory[1].Role != "user" || aliceHistory[1].MemberID != memberA || aliceHistory[1].Content != "add milk" {
		t.Fatalf("Alice history[1] = %+v, want Alice's first message", aliceHistory[1])
	}
	app.stop(t)

	// First restart: everything written before it is read back from SQLite.
	app = startPersistentApp(t, path)
	assertMessagesEqual(t, "Alice history after restart", app.messages(t, aliceCookie), aliceHistory)
	assertMessagesEqual(t, "Bob history after restart", app.messages(t, bobCookie), bobHistory)
	if len(bobHistory) != 2 || bobHistory[0].Content != "add apples" || bobHistory[0].HouseholdID != hhB {
		t.Fatalf("Bob history = %+v, want only his own message and reply", bobHistory)
	}

	if got := app.respond(t, alice, "shopping list"); got != wantAliceList {
		t.Errorf("Alice's list after restart = %q, want %q", got, wantAliceList)
	}
	if got := app.respond(t, bob, "shopping list"); got != wantBobList {
		t.Errorf("Bob's list after restart = %q, want %q", got, wantBobList)
	}
	if got := app.respond(t, alice, "check eggs"); got != `"eggs" is already checked off on your shopping list.` {
		t.Errorf("re-checking eggs after restart = %q, want already checked", got)
	}
	if got := app.respond(t, alice, "add milk"); got != `Updated "milk" on your shopping list (quantity: 4).` {
		t.Errorf("adding milk after restart = %q, want quantity 4", got)
	}
	if got := app.respond(t, alice, "confirm plan"); got != "The current draft plan is already confirmed." {
		t.Errorf("Alice re-confirming after restart = %q, want already confirmed", got)
	}
	if got := app.respond(t, bob, "confirm plan"); !strings.HasPrefix(got, "Thanks, the plan is confirmed.") {
		t.Errorf("Bob's first confirm after restart = %q, want a new confirmation", got)
	}

	// Removing items must also persist, not only adding and updating them.
	if got := app.respond(t, alice, "clear checked"); got != "Cleared checked items from your shopping list." {
		t.Fatalf("clear checked = %q", got)
	}
	if got := app.respond(t, bob, "clear shopping list"); got != "Cleared your shopping list." {
		t.Fatalf("clear shopping list = %q", got)
	}
	if err := app.server.PostAssistantMessage(ctx, hhB, "Bob's draft is ready."); err != nil {
		t.Fatalf("PostAssistantMessage: %v", err)
	}
	app.stop(t)

	// Second restart: changes made after the first restart persisted too.
	app = startPersistentApp(t, path)
	wantAliceList = "Shopping list:\n" +
		"- [ ] milk (4)\n" +
		"- [ ] bread\n" +
		"- [ ] dishwashing liquid"
	if got := app.respond(t, alice, "shopping list"); got != wantAliceList {
		t.Errorf("Alice's list after second restart = %q, want %q", got, wantAliceList)
	}
	if got := app.respond(t, bob, "shopping list"); got != "Your shopping list is empty." {
		t.Errorf("Bob's list after second restart = %q, want empty", got)
	}
	if got := app.respond(t, bob, "confirm plan"); got != "The current draft plan is already confirmed." {
		t.Errorf("Bob re-confirming after second restart = %q, want already confirmed", got)
	}
	bobAfter := app.messages(t, bobCookie)
	assertMessagesEqual(t, "Bob history prefix after second restart", bobAfter[:len(bobHistory)], bobHistory)
	if last := bobAfter[len(bobAfter)-1]; len(bobAfter) != 3 || last.Content != "Bob's draft is ready." || last.Role != "assistant" {
		t.Errorf("Bob history after second restart = %+v, want his pair then the posted draft", bobAfter)
	}
	assertMessagesEqual(t, "Alice history after second restart", app.messages(t, aliceCookie), aliceHistory)
}

func TestDeleteHouseholdRemovesPersistedChatAndShoppingList(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "meal-planner.db")

	app := startPersistentApp(t, path)
	hhA, memberA := app.createLinkedMember(t, "House A", "Alice", "alice@example.com")
	hhB, memberB := app.createLinkedMember(t, "House B", "Bob", "bob@example.com")
	aliceCookie := app.signIn(t, "alice@example.com")
	bobCookie := app.signIn(t, "bob@example.com")
	for _, hh := range []string{hhA, hhB} {
		if err := app.households.SaveDraftDinners(ctx, hh, household.DraftDinner{Night: "2026-04-20", Title: "Tacos"}); err != nil {
			t.Fatalf("save draft dinners: %v", err)
		}
	}
	for _, c := range []*http.Cookie{aliceCookie, bobCookie} {
		app.chat(t, c, "add milk")
		app.chat(t, c, "check milk")
		app.chat(t, c, "confirm plan")
	}
	if err := app.server.PostAssistantMessage(ctx, hhA, "Draft ready."); err != nil {
		t.Fatalf("PostAssistantMessage: %v", err)
	}
	bobHistory := app.messages(t, bobCookie)

	if err := app.households.DeleteHousehold(ctx, hhA); err != nil {
		t.Fatalf("DeleteHousehold: %v", err)
	}
	for _, q := range []struct{ table, query string }{
		{"web_chat_message", `SELECT count(*) FROM web_chat_message WHERE household_id = ?`},
		{"shopping_list", `SELECT count(*) FROM shopping_list WHERE household_id = ?`},
		{"shopping_list_item", `SELECT count(*) FROM shopping_list_item i
			WHERE NOT EXISTS (SELECT 1 FROM shopping_list l WHERE l.id = i.list_id)`},
		{"confirmed_plan", `SELECT count(*) FROM confirmed_plan WHERE household_id = ?`},
	} {
		var n int
		if err := app.db.QueryRowContext(ctx, q.query, hhA).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", q.table, err)
		}
		if n != 0 {
			t.Errorf("%s rows left for the deleted household: %d, want 0", q.table, n)
		}
	}
	app.stop(t)

	app = startPersistentApp(t, path)
	req := httptest.NewRequest(http.MethodGet, "/api/messages", nil)
	req.AddCookie(aliceCookie)
	rec := httptest.NewRecorder()
	app.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("deleted household's session GET /api/messages status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}

	// The other household's data is untouched, and nothing of the deleted one remains.
	bob := auth.Principal{HouseholdID: hhB, MemberID: memberB}
	assertMessagesEqual(t, "Bob history after deleting House A", app.messages(t, bobCookie), bobHistory)
	if got := app.respond(t, bob, "shopping list"); got != "Shopping list:\n- [x] milk" {
		t.Errorf("Bob's list after deleting House A = %q", got)
	}
	if got := app.respond(t, bob, "confirm plan"); got != "The current draft plan is already confirmed." {
		t.Errorf("Bob re-confirming after deleting House A = %q, want already confirmed", got)
	}
	if got := app.respond(t, auth.Principal{HouseholdID: hhA, MemberID: memberA}, "shopping list"); got != "Your shopping list is empty." {
		t.Errorf("deleted household's list = %q, want empty", got)
	}
}

func TestChatEndpointsWithoutDatabaseFailCleanly(t *testing.T) {
	env := newTestEnv(t, nil)
	_, _ = env.createLinkedMember(t, "House A", "Alice", "alice@example.com")
	cookie := env.signIn(t, "alice@example.com")
	srv := web.NewServer(web.Config{Auth: env.auth})

	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/messages", ""},
		{http.MethodPost, "/api/chat", `{"message":"hi"}`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s without Database status = %d, want %d", tc.method, tc.path, rec.Code, http.StatusServiceUnavailable)
		}
	}
	if err := srv.PostAssistantMessage(context.Background(), "household", "hi"); err == nil {
		t.Error("PostAssistantMessage without Database: got nil error, want error")
	}
}

func TestConfirmedPlanPersistsGeneratedShoppingListSourcesAndArchivesPreviousWeek(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "meal-planner.db")

	app := startPersistentApp(t, path)
	fixedWeek1 := time.Date(2026, 4, 20, 10, 0, 0, 0, time.UTC)
	app.responder.WithNow(func() time.Time { return fixedWeek1 })

	hhID, memberID := app.createLinkedMember(t, "House A", "Alice", "alice@example.com")
	alice := auth.Principal{HouseholdID: hhID, MemberID: memberID}

	if err := app.households.SaveDraftDinners(ctx, hhID,
		household.DraftDinner{Night: "2026-04-20", Title: "Pasta"},
	); err != nil {
		t.Fatalf("save draft dinners: %v", err)
	}

	// Failing confirmation (e.g. unconfigured provider) must not mark the draft as confirmed.
	app.responder.WithPlanConfirmer(web.PlanConfirmerFunc(func(_ context.Context, _, _ string) (web.ConfirmedPlanResult, error) {
		return web.ConfirmedPlanResult{}, fmt.Errorf("%w: %w", llm.ErrProviderNotConfigured, recipe.ErrNoSuitableRecipe)
	}))
	failReply := app.respond(t, alice, "confirm plan")
	if !strings.Contains(failReply, "Model") {
		t.Fatalf("unconfigured confirm reply = %q, want guidance to Model settings", failReply)
	}

	// Add manual items (one unchecked, one checked) for the same week before confirming.
	app.respond(t, alice, "add dishwashing liquid")
	app.respond(t, alice, "add paper towels")
	app.respond(t, alice, "check paper towels")

	generatedWeek1, err := shoppinglist.Build(hhID, "2026-04-20", []shoppinglist.RecipeInput{
		{
			RecipeID:    "recipe-pasta-1",
			Night:       "2026-04-20",
			DinnerTitle: "Pasta",
			Ingredients: []shoppinglist.Ingredient{
				{Name: "Spaghetti", Quantity: 250, Unit: "g"},
				{Name: "Tomatoes", Quantity: 2, Unit: "cans"},
			},
		},
	}, shoppinglist.BuildOptions{})
	if err != nil {
		t.Fatalf("shoppinglist.Build week 1: %v", err)
	}

	app.responder.WithPlanConfirmer(web.PlanConfirmerFunc(func(_ context.Context, _, _ string) (web.ConfirmedPlanResult, error) {
		return web.ConfirmedPlanResult{
			Week: "2026-04-20",
			Dinners: []web.ConfirmedDinner{
				{Night: "2026-04-20", DinnerTitle: "Pasta", RecipeTitle: "Pasta", Portions: 2, Generated: false},
			},
			ShoppingList: *generatedWeek1,
		}, nil
	}))

	confirmReply := app.respond(t, alice, "confirm plan")
	for _, want := range []string{
		"Thanks, the plan is confirmed!",
		"2026-04-20: Pasta (2 servings, saved)",
		"- [ ] Spaghetti (250 g)",
		"- [ ] Tomatoes (2 can)",
		"- [ ] dishwashing liquid",
		"- [x] paper towels",
	} {
		if !strings.Contains(confirmReply, want) {
			t.Errorf("confirm reply missing %q:\n%s", want, confirmReply)
		}
	}

	// Verify recipe sources were persisted in shopping_list_item_source.
	var sourceCount int
	if err := app.db.QueryRowContext(ctx, `SELECT count(*) FROM shopping_list_item_source`).Scan(&sourceCount); err != nil {
		t.Fatalf("count shopping_list_item_source: %v", err)
	}
	if sourceCount != 2 {
		t.Fatalf("shopping_list_item_source count = %d, want 2", sourceCount)
	}

	// Check off a generated item and verify sources survive the update + restart.
	if got := app.respond(t, alice, "check spaghetti"); got != `Checked off "Spaghetti" on your shopping list.` {
		t.Fatalf("check spaghetti = %q", got)
	}
	app.stop(t)

	app = startPersistentApp(t, path)
	afterRestart := app.respond(t, alice, "shopping list")
	for _, want := range []string{
		"- [x] Spaghetti (250 g)",
		"- [ ] Tomatoes (2 can)",
		"- [ ] dishwashing liquid",
		"- [x] paper towels",
	} {
		if !strings.Contains(afterRestart, want) {
			t.Errorf("shopping list after restart missing %q:\n%s", want, afterRestart)
		}
	}
	if err := app.db.QueryRowContext(ctx, `SELECT count(*) FROM shopping_list_item_source`).Scan(&sourceCount); err != nil {
		t.Fatalf("count shopping_list_item_source after restart: %v", err)
	}
	if sourceCount != 2 {
		t.Fatalf("shopping_list_item_source count after restart = %d, want 2", sourceCount)
	}

	// Confirming a later week archives the previous week's open list.
	if err := app.households.ReplaceDraftDinners(ctx, hhID,
		household.DraftDinner{Night: "2026-04-27", Title: "Tacos"},
	); err != nil {
		t.Fatalf("replace draft dinners week 2: %v", err)
	}
	generatedWeek2, err := shoppinglist.Build(hhID, "2026-04-27", []shoppinglist.RecipeInput{
		{
			RecipeID:    "recipe-tacos-1",
			Night:       "2026-04-27",
			DinnerTitle: "Tacos",
			Ingredients: []shoppinglist.Ingredient{
				{Name: "Black beans", Quantity: 1, Unit: "can"},
			},
		},
	}, shoppinglist.BuildOptions{})
	if err != nil {
		t.Fatalf("shoppinglist.Build week 2: %v", err)
	}
	app.responder.WithPlanConfirmer(web.PlanConfirmerFunc(func(_ context.Context, _, _ string) (web.ConfirmedPlanResult, error) {
		return web.ConfirmedPlanResult{
			Week: "2026-04-27",
			Dinners: []web.ConfirmedDinner{
				{Night: "2026-04-27", DinnerTitle: "Tacos", RecipeTitle: "Tacos", Portions: 2, Generated: true},
			},
			ShoppingList: *generatedWeek2,
		}, nil
	}))
	week2Reply := app.respond(t, alice, "confirm plan")
	if !strings.Contains(week2Reply, "Black beans (1 can)") {
		t.Fatalf("week 2 confirm reply = %q, want Black beans", week2Reply)
	}

	var archivedCount int
	if err := app.db.QueryRowContext(ctx, `
		SELECT count(*) FROM shopping_list WHERE household_id = ? AND week = '2026-04-20' AND status = 'archived'
	`, hhID).Scan(&archivedCount); err != nil {
		t.Fatalf("count archived shopping list: %v", err)
	}
	if archivedCount != 1 {
		t.Errorf("week 1 archived list count = %d, want 1", archivedCount)
	}
	if got := app.respond(t, alice, "shopping list"); got != "Shopping list:\n- [ ] Black beans (1 can)" {
		t.Errorf("open shopping list for week 2 = %q", got)
	}
}
