package web_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/griffdawg123/meal-planner/auth"
	mealdb "github.com/griffdawg123/meal-planner/db"
	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/web"
	_ "modernc.org/sqlite"
)

type testEnv struct {
	auth       *auth.Service
	households *household.Service
	sentLinks  map[string]string
	server     *web.Server
}

func newTestEnv(t *testing.T, responder web.ChatResponder) *testEnv {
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

	env := &testEnv{
		auth:       auth.NewService(database),
		households: household.NewService(database),
		sentLinks:  make(map[string]string),
	}
	env.server = web.NewServer(web.Config{
		Auth: env.auth,
		MagicLinkSender: web.MagicLinkSenderFunc(func(_ context.Context, email, verifyURL string) error {
			env.sentLinks[email] = verifyURL
			return nil
		}),
		Responder: responder,
	})
	return env
}

func (e *testEnv) createLinkedMember(t *testing.T, householdName, memberName, email string) (string, string) {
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

func (e *testEnv) signIn(t *testing.T, email string) *http.Cookie {
	t.Helper()

	body, _ := json.Marshal(map[string]string{"email": email})
	req := httptest.NewRequest(http.MethodPost, "http://example.test/auth/magic-link", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("magic-link request status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}

	verifyURL, ok := e.sentLinks[email]
	if !ok {
		t.Fatalf("expected magic link to be sent to %q", email)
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
	t.Fatalf("session cookie %q not set on verify response", web.SessionCookieName)
	return nil
}

func TestIndexAndStaticAssets(t *testing.T) {
	env := newTestEnv(t, nil)

	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want %d", rec.Code, http.StatusOK)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("GET / Content-Type = %q, want text/html", ct)
	}
	if !strings.Contains(rec.Body.String(), "signin-form") || !strings.Contains(rec.Body.String(), "chat-form") {
		t.Errorf("GET / body missing expected sign-in and chat elements")
	}

	for _, asset := range []string{"/static/style.css", "/static/app.js"} {
		rec := httptest.NewRecorder()
		env.server.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, asset, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s status = %d, want %d", asset, rec.Code, http.StatusOK)
		}
	}
}

func TestUnauthenticatedRejection(t *testing.T) {
	env := newTestEnv(t, nil)

	cases := []struct {
		name   string
		method string
		path   string
		body   string
		cookie *http.Cookie
	}{
		{name: "messages without cookie", method: http.MethodGet, path: "/api/messages"},
		{name: "chat without cookie", method: http.MethodPost, path: "/api/chat", body: `{"message":"hi"}`},
		{
			name:   "messages with invalid cookie",
			method: http.MethodGet,
			path:   "/api/messages",
			cookie: &http.Cookie{Name: web.SessionCookieName, Value: "not-a-valid-session"},
		},
		{
			name:   "chat with invalid cookie",
			method: http.MethodPost,
			path:   "/api/chat",
			body:   `{"message":"hi"}`,
			cookie: &http.Cookie{Name: web.SessionCookieName, Value: "not-a-valid-session"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			if tc.cookie != nil {
				req.AddCookie(tc.cookie)
			}
			rec := httptest.NewRecorder()
			env.server.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusUnauthorized, rec.Body.String())
			}
		})
	}
}

func TestMagicLinkSignInFlowAndCookieAttributes(t *testing.T) {
	env := newTestEnv(t, nil)
	env.createLinkedMember(t, "Smiths", "Alex", "alex@example.com")

	// Invalid email is rejected with 400.
	badReq := httptest.NewRequest(http.MethodPost, "/auth/magic-link", strings.NewReader(`{"email":"not-an-email"}`))
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	env.server.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid email status = %d, want %d", badRec.Code, http.StatusBadRequest)
	}

	// Unknown email returns 200 without sending a link (no account enumeration).
	unknownReq := httptest.NewRequest(http.MethodPost, "/auth/magic-link", strings.NewReader(`{"email":"nobody@example.com"}`))
	unknownReq.Header.Set("Content-Type", "application/json")
	unknownRec := httptest.NewRecorder()
	env.server.ServeHTTP(unknownRec, unknownReq)
	if unknownRec.Code != http.StatusOK {
		t.Fatalf("unknown email status = %d, want %d", unknownRec.Code, http.StatusOK)
	}
	if _, sent := env.sentLinks["nobody@example.com"]; sent {
		t.Fatalf("did not expect magic link to be sent to unknown email")
	}

	// Linked email sends a magic link; verifying sets HttpOnly, SameSite=Lax cookie and redirects to /.
	cookie := env.signIn(t, "alex@example.com")
	if !cookie.HttpOnly {
		t.Errorf("session cookie HttpOnly = false, want true")
	}
	if cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("session cookie SameSite = %v, want SameSiteLaxMode", cookie.SameSite)
	}
	if cookie.Path != "/" {
		t.Errorf("session cookie Path = %q, want /", cookie.Path)
	}

	// Reusing the same magic link is rejected (single-use).
	reuseReq := httptest.NewRequest(http.MethodGet, env.sentLinks["alex@example.com"], nil)
	reuseRec := httptest.NewRecorder()
	env.server.ServeHTTP(reuseRec, reuseReq)
	if reuseRec.Code != http.StatusUnauthorized {
		t.Fatalf("reused magic link status = %d, want %d", reuseRec.Code, http.StatusUnauthorized)
	}

	// Missing token is rejected.
	emptyVerify := httptest.NewRecorder()
	env.server.ServeHTTP(emptyVerify, httptest.NewRequest(http.MethodGet, "/auth/verify", nil))
	if emptyVerify.Code != http.StatusUnauthorized {
		t.Fatalf("missing token status = %d, want %d", emptyVerify.Code, http.StatusUnauthorized)
	}
}

func TestSessionPersistenceAndLogout(t *testing.T) {
	env := newTestEnv(t, nil)
	env.createLinkedMember(t, "Smiths", "Alex", "alex@example.com")
	cookie := env.signIn(t, "alex@example.com")

	// Session persists across multiple requests (simulating page reloads).
	for i := range 2 {
		req := httptest.NewRequest(http.MethodGet, "/api/messages", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		env.server.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("reload %d: GET /api/messages status = %d, want %d", i+1, rec.Code, http.StatusOK)
		}
	}

	// Logout clears the cookie and revokes the session server-side.
	logoutReq := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	logoutReq.AddCookie(cookie)
	logoutRec := httptest.NewRecorder()
	env.server.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("POST /auth/logout status = %d, want %d", logoutRec.Code, http.StatusOK)
	}

	var cleared *http.Cookie
	for _, c := range logoutRec.Result().Cookies() {
		if c.Name == web.SessionCookieName {
			cleared = c
		}
	}
	if cleared == nil || cleared.MaxAge >= 0 || !cleared.HttpOnly || cleared.SameSite != http.SameSiteLaxMode {
		t.Fatalf("unexpected cleared cookie: %+v", cleared)
	}

	// Replaying the revoked session token is rejected.
	afterLogoutReq := httptest.NewRequest(http.MethodGet, "/api/messages", nil)
	afterLogoutReq.AddCookie(cookie)
	afterLogoutRec := httptest.NewRecorder()
	env.server.ServeHTTP(afterLogoutRec, afterLogoutReq)
	if afterLogoutRec.Code != http.StatusUnauthorized {
		t.Fatalf("after logout GET /api/messages status = %d, want %d", afterLogoutRec.Code, http.StatusUnauthorized)
	}
}

func TestChatSendReceiveAndHouseholdIsolation(t *testing.T) {
	env := newTestEnv(t, web.ChatResponderFunc(func(_ context.Context, p auth.Principal, msg string) (string, error) {
		return "Echo(" + p.HouseholdID + "): " + msg, nil
	}))
	hhA, memberA := env.createLinkedMember(t, "Household A", "Alice", "alice@example.com")
	hhB, _ := env.createLinkedMember(t, "Household B", "Bob", "bob@example.com")

	cookieA := env.signIn(t, "alice@example.com")
	cookieB := env.signIn(t, "bob@example.com")

	// Empty message is rejected.
	emptyReq := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"message":"   "}`))
	emptyReq.Header.Set("Content-Type", "application/json")
	emptyReq.AddCookie(cookieA)
	emptyRec := httptest.NewRecorder()
	env.server.ServeHTTP(emptyRec, emptyReq)
	if emptyRec.Code != http.StatusBadRequest {
		t.Fatalf("empty chat status = %d, want %d", emptyRec.Code, http.StatusBadRequest)
	}

	// Alice sends a message.
	chatReq := httptest.NewRequest(http.MethodPost, "/api/chat", strings.NewReader(`{"message":"Plan tacos for Tuesday"}`))
	chatReq.Header.Set("Content-Type", "application/json")
	chatReq.AddCookie(cookieA)
	chatRec := httptest.NewRecorder()
	env.server.ServeHTTP(chatRec, chatReq)
	if chatRec.Code != http.StatusOK {
		t.Fatalf("POST /api/chat status = %d, want %d: %s", chatRec.Code, http.StatusOK, chatRec.Body.String())
	}

	var chatResp struct {
		Message web.Message `json:"message"`
		Reply   web.Message `json:"reply"`
	}
	if err := json.NewDecoder(chatRec.Body).Decode(&chatResp); err != nil {
		t.Fatalf("decode chat response: %v", err)
	}
	if chatResp.Message.Role != "user" || chatResp.Message.Content != "Plan tacos for Tuesday" || chatResp.Message.MemberID != memberA || chatResp.Message.HouseholdID != hhA {
		t.Errorf("unexpected user message: %+v", chatResp.Message)
	}
	wantReply := "Echo(" + hhA + "): Plan tacos for Tuesday"
	if chatResp.Reply.Role != "assistant" || chatResp.Reply.Content != wantReply || chatResp.Reply.HouseholdID != hhA {
		t.Errorf("unexpected assistant reply: %+v", chatResp.Reply)
	}

	// Alice sees her household's 2 messages.
	listAReq := httptest.NewRequest(http.MethodGet, "/api/messages", nil)
	listAReq.AddCookie(cookieA)
	listARec := httptest.NewRecorder()
	env.server.ServeHTTP(listARec, listAReq)
	if listARec.Code != http.StatusOK {
		t.Fatalf("Alice GET /api/messages status = %d, want %d", listARec.Code, http.StatusOK)
	}
	var listA struct {
		Messages []web.Message `json:"messages"`
	}
	if err := json.NewDecoder(listARec.Body).Decode(&listA); err != nil {
		t.Fatalf("decode Alice messages: %v", err)
	}
	if len(listA.Messages) != 2 {
		t.Fatalf("Alice message count = %d, want 2", len(listA.Messages))
	}

	// Bob (in Household B) sees 0 messages, not Alice's.
	listBReq := httptest.NewRequest(http.MethodGet, "/api/messages", nil)
	listBReq.AddCookie(cookieB)
	listBRec := httptest.NewRecorder()
	env.server.ServeHTTP(listBRec, listBReq)
	if listBRec.Code != http.StatusOK {
		t.Fatalf("Bob GET /api/messages status = %d, want %d", listBRec.Code, http.StatusOK)
	}
	var listB struct {
		Messages []web.Message `json:"messages"`
	}
	if err := json.NewDecoder(listBRec.Body).Decode(&listB); err != nil {
		t.Fatalf("decode Bob messages: %v", err)
	}
	if len(listB.Messages) != 0 {
		t.Fatalf("Bob (household %s) saw %d messages from another household: %+v", hhB, len(listB.Messages), listB.Messages)
	}

	// Verify form-encoded magic-link request also works.
	form := url.Values{"email": {"bob@example.com"}}
	formReq := httptest.NewRequest(http.MethodPost, "http://example.test/auth/magic-link", strings.NewReader(form.Encode()))
	formReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	formRec := httptest.NewRecorder()
	env.server.ServeHTTP(formRec, formReq)
	if formRec.Code != http.StatusOK {
		t.Fatalf("form magic-link status = %d, want %d", formRec.Code, http.StatusOK)
	}
}
