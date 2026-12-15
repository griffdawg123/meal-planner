package web_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/griffdawg123/meal-planner/auth"
	mealdb "github.com/griffdawg123/meal-planner/db"
	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/recipe"
	"github.com/griffdawg123/meal-planner/web"
	_ "modernc.org/sqlite"
)

type uatEnv struct {
	auth       *auth.Service
	households *household.Service
	recipes    *recipe.Service
	events     *household.DraftPlanEvents
	planner    *household.Planner
	sentLinks  map[string]string
	server     *web.Server
}

func newUATEnv(t *testing.T) *uatEnv {
	t.Helper()

	database, err := sql.Open("sqlite", "file::memory:?_foreign_keys=on")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	database.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = database.Close() })

	if err := mealdb.ApplySchema(context.Background(), database); err != nil {
		t.Fatalf("apply schema: %v", err)
	}

	events := &household.DraftPlanEvents{}
	households := household.NewService(database)
	recipes := recipe.NewService(database)
	planner := household.NewPlanner(households, events)
	authentication := auth.NewService(database)

	env := &uatEnv{
		auth:       authentication,
		households: households,
		recipes:    recipes,
		events:     events,
		planner:    planner,
		sentLinks:  make(map[string]string),
	}
	responder := web.NewHouseholdResponder(database, households, planner, recipes)
	env.server = web.NewServer(web.Config{
		Auth:       authentication,
		Households: households,
		Database:   database,
		MagicLinkSender: web.MagicLinkSenderFunc(func(_ context.Context, email, verifyURL string) error {
			env.sentLinks[email] = verifyURL
			return nil
		}),
		Responder: responder,
	})
	events.Subscribe(func(ctx context.Context, event household.DraftPlanCreated) error {
		return env.server.PostAssistantMessage(ctx, event.HouseholdID, web.FormatDraftPlan(event.Dinners))
	})
	return env
}

func (e *uatEnv) createLinkedMember(t *testing.T, householdName, memberName, email string) (string, string) {
	t.Helper()
	ctx := context.Background()
	hh, err := e.households.CreateHousehold(ctx, householdName, "UTC", memberName)
	if err != nil {
		t.Fatalf("create household: %v", err)
	}
	members, err := e.households.ListMembers(ctx, hh.ID)
	if err != nil || len(members) == 0 {
		t.Fatalf("list members: %v (count=%d)", err, len(members))
	}
	member := members[0]
	if err := e.auth.LinkEmail(ctx, hh.ID, member.ID, email); err != nil {
		t.Fatalf("link email: %v", err)
	}
	return hh.ID, member.ID
}

func (e *uatEnv) signIn(t *testing.T, email string) *http.Cookie {
	t.Helper()

	body, _ := json.Marshal(map[string]string{"email": email})
	req := httptest.NewRequest(http.MethodPost, "http://uat.test/auth/magic-link", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("magic-link status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}

	verifyURL, ok := e.sentLinks[email]
	if !ok {
		t.Fatalf("expected magic link for %q", email)
	}

	verifyReq := httptest.NewRequest(http.MethodGet, verifyURL, nil)
	verifyRec := httptest.NewRecorder()
	e.server.ServeHTTP(verifyRec, verifyReq)
	if verifyRec.Code != http.StatusSeeOther {
		t.Fatalf("verify status = %d, want %d: %s", verifyRec.Code, http.StatusSeeOther, verifyRec.Body.String())
	}
	for _, c := range verifyRec.Result().Cookies() {
		if c.Name == web.SessionCookieName {
			return c
		}
	}
	t.Fatalf("session cookie not set")
	return nil
}

func (e *uatEnv) sendChat(t *testing.T, cookie *http.Cookie, message string) string {
	t.Helper()

	body, _ := json.Marshal(map[string]string{"message": message})
	req := httptest.NewRequest(http.MethodPost, "http://uat.test/api/chat", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	e.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/chat (%q) status = %d, want %d: %s", message, rec.Code, http.StatusOK, rec.Body.String())
	}

	var resp struct {
		Reply web.Message `json:"reply"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode chat reply: %v", err)
	}
	return resp.Reply.Content
}

func TestEndToEndWebChatUAT(t *testing.T) {
	ctx := context.Background()
	env := newUATEnv(t)

	hhID, memberID := env.createLinkedMember(t, "Smiths", "Alex", "alex@example.com")

	// Add a hard allergy constraint (peanuts) for Alex.
	if _, err := env.households.AddPreference(
		ctx, hhID, memberID,
		sql.NullInt16{}, "peanuts",
		household.Allergy, household.Hard,
	); err != nil {
		t.Fatalf("add hard preference: %v", err)
	}

	// Store a recipe in the household's recipe book.
	if _, err := env.recipes.Create(ctx, hhID, recipe.Recipe{
		Title:       "Roast Chicken",
		Description: "Crispy herb chicken with potatoes",
		Portions:    4,
		Ingredients: []recipe.Ingredient{
			{Name: "chicken", Quantity: 1.5, Unit: "kg"},
			{Name: "potatoes", Quantity: 800, Unit: "g"},
		},
		Instructions: []string{"Season the chicken.", "Roast at 200C for 60 minutes."},
		Satisfies:    []string{"poultry"},
		Source:       recipe.Source{Type: recipe.Manual},
	}); err != nil {
		t.Fatalf("create recipe: %v", err)
	}

	// Create a weekly draft plan via the planner (publishes DraftPlanCreated into web chat).
	_, err := env.planner.CreateDraftPlan(
		ctx, hhID,
		[]string{"2026-04-20", "2026-04-21"},
		[]household.Meal{
			{Title: "Roast Chicken", Description: "Crispy herb chicken with potatoes", Satisfies: []string{"poultry"}},
			{Title: "Tomato Pasta", Description: "Simple basil tomato pasta", Satisfies: []string{"vegetarian"}},
		},
		nil,
	)
	if err != nil {
		t.Fatalf("create draft plan: %v", err)
	}

	// Sign in via magic link.
	cookie := env.signIn(t, "alex@example.com")

	// Story #81: Draft plan appears in web chat history automatically and via "plan" command.
	listReq := httptest.NewRequest(http.MethodGet, "http://uat.test/api/messages", nil)
	listReq.AddCookie(cookie)
	listRec := httptest.NewRecorder()
	env.server.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("GET /api/messages status = %d, want %d", listRec.Code, http.StatusOK)
	}
	var history struct {
		Messages []web.Message `json:"messages"`
	}
	if err := json.NewDecoder(listRec.Body).Decode(&history); err != nil {
		t.Fatalf("decode messages: %v", err)
	}
	if len(history.Messages) != 1 || !strings.Contains(history.Messages[0].Content, "2026-04-20") {
		t.Fatalf("expected delivered draft plan in chat history, got: %+v", history.Messages)
	}

	planReply := env.sendChat(t, cookie, "plan")
	if !strings.Contains(planReply, "2026-04-20") || !strings.Contains(planReply, "2026-04-21") {
		t.Errorf("plan reply = %q, want both drafted nights", planReply)
	}

	// Story #82: Mark away nights.
	futureNight := time.Now().UTC().AddDate(0, 0, 7).Format(time.DateOnly)
	awayReply := env.sendChat(t, cookie, "away "+futureNight)
	if !strings.Contains(awayReply, futureNight) {
		t.Errorf("away reply = %q, want confirmation for %s", awayReply, futureNight)
	}
	awayNights, err := env.households.ListAwayNights(ctx, hhID, futureNight, futureNight)
	if err != nil || len(awayNights) != 1 || awayNights[0].Night != futureNight {
		t.Fatalf("expected away night %s persisted, got %+v (err=%v)", futureNight, awayNights, err)
	}

	// Story #82: Replacement violating hard constraint is rejected deterministically.
	badReplaceReply := env.sendChat(t, cookie, "replace 2026-04-20 with Peanut Noodles (peanuts)")
	if !strings.Contains(strings.ToLower(badReplaceReply), "strict requirement") {
		t.Errorf("hard constraint reply = %q, want strict requirement refusal", badReplaceReply)
	}

	// Story #82: Valid replacement updates the draft plan.
	okReplaceReply := env.sendChat(t, cookie, "replace 2026-04-20 with Veggie Tacos")
	if !strings.Contains(okReplaceReply, "2026-04-20") || !strings.Contains(okReplaceReply, "Veggie Tacos") {
		t.Errorf("replace reply = %q, want updated dinner confirmation", okReplaceReply)
	}
	dinners, err := env.households.DraftDinners(ctx, hhID)
	if err != nil {
		t.Fatalf("draft dinners: %v", err)
	}
	if dinners[0].Title != "Veggie Tacos" {
		t.Errorf("2026-04-20 dinner = %q, want Veggie Tacos", dinners[0].Title)
	}

	// Story #82: Unparseable request gets a clarifying reply.
	unknownReply := env.sendChat(t, cookie, "flibbertigibbet")
	if !strings.Contains(strings.ToLower(unknownReply), "didn't understand") {
		t.Errorf("unparseable reply = %q, want clarifying reply", unknownReply)
	}

	// Story #83: Confirm the plan and verify PlanConfirmed event fires.
	var confirmedCount int
	env.planner.PlanConfirmedEvents().Subscribe(func(_ context.Context, event household.PlanConfirmed) error {
		if event.HouseholdID == hhID && event.MemberID == memberID {
			confirmedCount++
		}
		return nil
	})
	confirmReply := env.sendChat(t, cookie, "confirm plan")
	if !strings.Contains(strings.ToLower(confirmReply), "confirmed") {
		t.Errorf("confirm reply = %q, want confirmation acknowledgement", confirmReply)
	}
	if confirmedCount != 1 {
		t.Errorf("PlanConfirmed event count = %d, want 1", confirmedCount)
	}

	// Story #84: List and view stored recipes.
	recipesReply := env.sendChat(t, cookie, "recipes")
	if !strings.Contains(recipesReply, "Roast Chicken") {
		t.Errorf("recipes reply = %q, want Roast Chicken", recipesReply)
	}
	recipeReply := env.sendChat(t, cookie, "recipe Roast Chicken")
	for _, want := range []string{"Roast Chicken", "Servings: 4", "1.5 kg chicken", "Season the chicken."} {
		if !strings.Contains(recipeReply, want) {
			t.Errorf("recipe reply missing %q:\n%s", want, recipeReply)
		}
	}

	// Story #84: View, add, and check off shopping list items.
	emptyListReply := env.sendChat(t, cookie, "shopping list")
	if !strings.Contains(strings.ToLower(emptyListReply), "empty") {
		t.Errorf("empty shopping list reply = %q, want empty notice", emptyListReply)
	}

	addReply := env.sendChat(t, cookie, "add dishwashing liquid")
	if !strings.Contains(addReply, "dishwashing liquid") {
		t.Errorf("add reply = %q, want dishwashing liquid", addReply)
	}
	_ = env.sendChat(t, cookie, "we are out of olive oil")

	checkReply := env.sendChat(t, cookie, "check off dishwashing liquid")
	if !strings.Contains(checkReply, "Checked off") {
		t.Errorf("check reply = %q, want Checked off", checkReply)
	}

	listReply := env.sendChat(t, cookie, "shopping list")
	if !strings.Contains(listReply, "[x] dishwashing liquid") || !strings.Contains(listReply, "[ ] olive oil") {
		t.Errorf("shopping list reply = %q, want checked dishwashing liquid and unchecked olive oil", listReply)
	}
}

func TestUATHouseholdScopingIsolation(t *testing.T) {
	ctx := context.Background()
	env := newUATEnv(t)

	hhA, _ := env.createLinkedMember(t, "Household A", "Alice", "alice@example.com")
	_, _ = env.createLinkedMember(t, "Household B", "Bob", "bob@example.com")

	if err := env.households.SaveDraftDinners(ctx, hhA, household.DraftDinner{
		Night: "2026-04-20", Title: "Secret Stew", Description: "Household A only",
	}); err != nil {
		t.Fatalf("save draft dinner: %v", err)
	}
	if _, err := env.recipes.Create(ctx, hhA, recipe.Recipe{
		Title:        "Secret Stew",
		Portions:     2,
		Ingredients:  []recipe.Ingredient{{Name: "beef", Quantity: 500, Unit: "g"}},
		Instructions: []string{"Simmer."},
		Source:       recipe.Source{Type: recipe.Manual},
	}); err != nil {
		t.Fatalf("create recipe: %v", err)
	}

	cookieA := env.signIn(t, "alice@example.com")
	cookieB := env.signIn(t, "bob@example.com")

	_ = env.sendChat(t, cookieA, "add milk")

	// Bob in Household B must not see Alice's draft plan, recipes, or shopping list.
	if reply := env.sendChat(t, cookieB, "plan"); strings.Contains(reply, "Secret Stew") {
		t.Errorf("Bob saw Household A draft plan: %q", reply)
	}
	if reply := env.sendChat(t, cookieB, "recipes"); strings.Contains(reply, "Secret Stew") {
		t.Errorf("Bob saw Household A recipes: %q", reply)
	}
	if reply := env.sendChat(t, cookieB, "shopping list"); strings.Contains(reply, "milk") {
		t.Errorf("Bob saw Household A shopping list: %q", reply)
	}
}

func TestUATTwoPersonSelfServiceOnboarding(t *testing.T) {
	env := newUATEnv(t)

	// 1. User 1 registers a brand-new household via POST /auth/register.
	regBody, _ := json.Marshal(map[string]string{
		"household_name": "The Kitchen Crew",
		"member_name":    "Alice",
		"email":          "alice@example.com",
		"timezone":       "Australia/Sydney",
	})
	regReq := httptest.NewRequest(http.MethodPost, "http://uat.test/auth/register", bytes.NewReader(regBody))
	regReq.Header.Set("Content-Type", "application/json")
	regRec := httptest.NewRecorder()
	env.server.ServeHTTP(regRec, regReq)
	if regRec.Code != http.StatusOK {
		t.Fatalf("Alice register status = %d, want %d: %s", regRec.Code, http.StatusOK, regRec.Body.String())
	}

	// 2. User 1 verifies her magic link.
	aliceVerifyURL, ok := env.sentLinks["alice@example.com"]
	if !ok {
		t.Fatal("expected magic link for Alice after registration")
	}
	aliceVerifyReq := httptest.NewRequest(http.MethodGet, aliceVerifyURL, nil)
	aliceVerifyRec := httptest.NewRecorder()
	env.server.ServeHTTP(aliceVerifyRec, aliceVerifyReq)
	if aliceVerifyRec.Code != http.StatusSeeOther {
		t.Fatalf("Alice verify status = %d, want %d", aliceVerifyRec.Code, http.StatusSeeOther)
	}
	var aliceCookie *http.Cookie
	for _, c := range aliceVerifyRec.Result().Cookies() {
		if c.Name == web.SessionCookieName {
			aliceCookie = c
		}
	}
	if aliceCookie == nil {
		t.Fatal("expected session cookie for Alice")
	}

	// 3. User 1 invites User 2 via POST /api/members.
	inviteBody, _ := json.Marshal(map[string]string{
		"name":  "Bob",
		"email": "bob@example.com",
	})
	inviteReq := httptest.NewRequest(http.MethodPost, "http://uat.test/api/members", bytes.NewReader(inviteBody))
	inviteReq.Header.Set("Content-Type", "application/json")
	inviteReq.AddCookie(aliceCookie)
	inviteRec := httptest.NewRecorder()
	env.server.ServeHTTP(inviteRec, inviteReq)
	if inviteRec.Code != http.StatusCreated {
		t.Fatalf("Alice invite Bob status = %d, want %d: %s", inviteRec.Code, http.StatusCreated, inviteRec.Body.String())
	}

	// 4. User 2 verifies his magic link.
	bobVerifyURL, ok := env.sentLinks["bob@example.com"]
	if !ok {
		t.Fatal("expected magic link for Bob after invite")
	}
	bobVerifyReq := httptest.NewRequest(http.MethodGet, bobVerifyURL, nil)
	bobVerifyRec := httptest.NewRecorder()
	env.server.ServeHTTP(bobVerifyRec, bobVerifyReq)
	if bobVerifyRec.Code != http.StatusSeeOther {
		t.Fatalf("Bob verify status = %d, want %d", bobVerifyRec.Code, http.StatusSeeOther)
	}
	var bobCookie *http.Cookie
	for _, c := range bobVerifyRec.Result().Cookies() {
		if c.Name == web.SessionCookieName {
			bobCookie = c
		}
	}
	if bobCookie == nil {
		t.Fatal("expected session cookie for Bob")
	}

	// 5. Both interact in the same household chat and see shared data.
	_ = env.sendChat(t, aliceCookie, "add olive oil")
	if reply := env.sendChat(t, bobCookie, "shopping list"); !strings.Contains(strings.ToLower(reply), "olive oil") {
		t.Fatalf("Bob shopping list reply = %q, expected to contain olive oil added by Alice", reply)
	}

	// 6. Both appear in GET /api/members for Bob.
	membersReq := httptest.NewRequest(http.MethodGet, "http://uat.test/api/members", nil)
	membersReq.AddCookie(bobCookie)
	membersRec := httptest.NewRecorder()
	env.server.ServeHTTP(membersRec, membersReq)
	if membersRec.Code != http.StatusOK {
		t.Fatalf("Bob GET /api/members status = %d, want %d", membersRec.Code, http.StatusOK)
	}
	var membersResp struct {
		Members []struct {
			Name string `json:"name"`
		} `json:"members"`
	}
	if err := json.NewDecoder(membersRec.Body).Decode(&membersResp); err != nil {
		t.Fatalf("decode members: %v", err)
	}
	if len(membersResp.Members) != 2 {
		t.Fatalf("expected 2 household members, got %+v", membersResp.Members)
	}
}

func TestUATClearShoppingListFlow(t *testing.T) {
	env := newUATEnv(t)

	env.createLinkedMember(t, "Clear List Home", "Alice", "alice-clear@example.com")
	cookie := env.signIn(t, "alice-clear@example.com")

	if reply := env.sendChat(t, cookie, "add eggs"); !strings.Contains(reply, "eggs") {
		t.Fatalf("add eggs reply = %q", reply)
	}
	if reply := env.sendChat(t, cookie, "add milk"); !strings.Contains(reply, "milk") {
		t.Fatalf("add milk reply = %q", reply)
	}

	listReply := env.sendChat(t, cookie, "shopping list")
	if !strings.Contains(listReply, "eggs") || !strings.Contains(listReply, "milk") {
		t.Fatalf("shopping list reply = %q, want eggs and milk", listReply)
	}

	clearReply := env.sendChat(t, cookie, "clear shopping list")
	if clearReply != "Cleared your shopping list." {
		t.Fatalf("clear shopping list reply = %q, want %q", clearReply, "Cleared your shopping list.")
	}

	emptyReply := env.sendChat(t, cookie, "shopping list")
	if emptyReply != "Your shopping list is empty." {
		t.Fatalf("shopping list after clear = %q, want %q", emptyReply, "Your shopping list is empty.")
	}

	againReply := env.sendChat(t, cookie, "clear shopping list")
	if againReply != "Your shopping list is already empty." {
		t.Fatalf("second clear reply = %q, want %q", againReply, "Your shopping list is already empty.")
	}
}

func TestUATPlanWeekSwapConfirmFlow(t *testing.T) {
	env := newUATEnv(t)

	env.createLinkedMember(t, "Weekly Plan Home", "Alice", "alice-plan@example.com")
	cookie := env.signIn(t, "alice-plan@example.com")

	// 1. Natural-language request without a configured model provider gives clear Model settings onboarding.
	nlReply := env.sendChat(t, cookie, "plan dinners for this week for 2 people")
	if !strings.Contains(nlReply, "Model") || !strings.Contains(nlReply, "plan week") {
		t.Fatalf("no-provider NL reply = %q, want Model settings and plan week guidance", nlReply)
	}

	// 2. Generate a 7-night draft plan deterministically via `plan week`.
	planReply := env.sendChat(t, cookie, "plan week")
	if !strings.Contains(planReply, "Current draft plan:") {
		t.Fatalf("plan week reply = %q, want formatted draft plan", planReply)
	}
	today := time.Now().UTC().Format(time.DateOnly)
	if !strings.Contains(planReply, today) {
		t.Fatalf("plan week reply = %q, want today (%s)", planReply, today)
	}

	// 3. Swap tonight's dinner using `replace`.
	swapReply := env.sendChat(t, cookie, "replace "+today+" with Veggie Tacos")
	if !strings.Contains(swapReply, "Veggie Tacos") {
		t.Fatalf("replace reply = %q, want Veggie Tacos", swapReply)
	}

	// 4. Confirm the draft plan.
	confirmReply := env.sendChat(t, cookie, "confirm plan")
	if !strings.Contains(strings.ToLower(confirmReply), "confirmed") {
		t.Fatalf("confirm plan reply = %q, want confirmation", confirmReply)
	}
}
