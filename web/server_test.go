package web_test

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/griffdawg123/meal-planner/auth"
	mealdb "github.com/griffdawg123/meal-planner/db"
	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/llm"
	"github.com/griffdawg123/meal-planner/recipe"
	"github.com/griffdawg123/meal-planner/web"
	_ "modernc.org/sqlite"
)

type testEnv struct {
	db         *sql.DB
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
		db:         database,
		auth:       auth.NewService(database),
		households: household.NewService(database),
		sentLinks:  make(map[string]string),
	}
	env.server = web.NewServer(web.Config{
		Auth:       env.auth,
		Households: env.households,
		Database:   database,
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
	body := rec.Body.String()
	for _, want := range []string{"signin-form", "chat-form", "chat-feedback", "register-timezone-list"} {
		if !strings.Contains(body, want) {
			t.Errorf("GET / body missing expected element %q", want)
		}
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

func TestRegisterSuccessAndVerify(t *testing.T) {
	env := newTestEnv(t, nil)

	body, _ := json.Marshal(map[string]string{
		"household_name": "The Smiths",
		"member_name":    "Alice",
		"email":          "Alice@Example.com",
		"timezone":       "Australia/Sydney",
	})
	req := httptest.NewRequest(http.MethodPost, "http://example.test/auth/register", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("POST /auth/register status = %d, want %d: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == web.SessionCookieName {
			t.Fatalf("POST /auth/register must not set session cookie, got %+v", c)
		}
	}

	verifyURL, ok := env.sentLinks["alice@example.com"]
	if !ok {
		t.Fatalf("expected magic link for normalized email alice@example.com, got %+v", env.sentLinks)
	}

	verifyReq := httptest.NewRequest(http.MethodGet, verifyURL, nil)
	verifyRec := httptest.NewRecorder()
	env.server.ServeHTTP(verifyRec, verifyReq)
	if verifyRec.Code != http.StatusSeeOther {
		t.Fatalf("GET /auth/verify status = %d, want %d: %s", verifyRec.Code, http.StatusSeeOther, verifyRec.Body.String())
	}

	var sessionCookie *http.Cookie
	for _, c := range verifyRec.Result().Cookies() {
		if c.Name == web.SessionCookieName {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatal("expected session cookie after verifying registration magic link")
	}

	// Verify the user is authenticated into the newly created household.
	membersReq := httptest.NewRequest(http.MethodGet, "/api/members", nil)
	membersReq.AddCookie(sessionCookie)
	membersRec := httptest.NewRecorder()
	env.server.ServeHTTP(membersRec, membersReq)
	if membersRec.Code != http.StatusOK {
		t.Fatalf("GET /api/members status = %d, want %d: %s", membersRec.Code, http.StatusOK, membersRec.Body.String())
	}
	var payload struct {
		Members []struct {
			ID          string `json:"id"`
			HouseholdID string `json:"household_id"`
			Name        string `json:"name"`
		} `json:"members"`
	}
	if err := json.NewDecoder(membersRec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode members: %v", err)
	}
	if len(payload.Members) != 1 || payload.Members[0].Name != "Alice" {
		t.Fatalf("members = %+v, want single member Alice", payload.Members)
	}

	// Form-encoded registration also works.
	form := url.Values{
		"household_name": {"Form House"},
		"member_name":    {"Bob"},
		"email":          {"bob@example.com"},
		"timezone":       {"UTC"},
	}
	formReq := httptest.NewRequest(http.MethodPost, "http://example.test/auth/register", strings.NewReader(form.Encode()))
	formReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	formRec := httptest.NewRecorder()
	env.server.ServeHTTP(formRec, formReq)
	if formRec.Code != http.StatusOK {
		t.Fatalf("form POST /auth/register status = %d, want %d: %s", formRec.Code, http.StatusOK, formRec.Body.String())
	}
	if _, ok := env.sentLinks["bob@example.com"]; !ok {
		t.Fatal("expected magic link for form-registered bob@example.com")
	}
}

func TestRegisterDuplicateEmailAntiEnumeration(t *testing.T) {
	env := newTestEnv(t, nil)

	// Fresh registration.
	freshBody, _ := json.Marshal(map[string]string{
		"household_name": "Original House",
		"member_name":    "Alice",
		"email":          "alice@example.com",
		"timezone":       "UTC",
	})
	freshReq := httptest.NewRequest(http.MethodPost, "http://example.test/auth/register", bytes.NewReader(freshBody))
	freshReq.Header.Set("Content-Type", "application/json")
	freshRec := httptest.NewRecorder()
	env.server.ServeHTTP(freshRec, freshReq)
	if freshRec.Code != http.StatusOK {
		t.Fatalf("fresh register status = %d, want %d", freshRec.Code, http.StatusOK)
	}
	firstLink := env.sentLinks["alice@example.com"]

	// Duplicate registration with same email (different casing) and different household name.
	dupBody, _ := json.Marshal(map[string]string{
		"household_name": "Attacker House",
		"member_name":    "Mallory",
		"email":          "ALICE@example.com",
		"timezone":       "America/New_York",
	})
	dupReq := httptest.NewRequest(http.MethodPost, "http://example.test/auth/register", bytes.NewReader(dupBody))
	dupReq.Header.Set("Content-Type", "application/json")
	dupRec := httptest.NewRecorder()
	env.server.ServeHTTP(dupRec, dupReq)

	if dupRec.Code != http.StatusOK {
		t.Fatalf("duplicate register status = %d, want %d", dupRec.Code, http.StatusOK)
	}
	if dupRec.Body.String() != freshRec.Body.String() {
		t.Fatalf("duplicate response body = %q, want identical %q", dupRec.Body.String(), freshRec.Body.String())
	}
	if env.sentLinks["alice@example.com"] != firstLink {
		t.Fatal("duplicate registration should not send a new magic link")
	}

	// Verify no orphan household or member was left behind and original household is untouched.
	var hhCount, memberCount int
	if err := env.db.QueryRow(`SELECT COUNT(*) FROM household`).Scan(&hhCount); err != nil {
		t.Fatalf("count households: %v", err)
	}
	if err := env.db.QueryRow(`SELECT COUNT(*) FROM member`).Scan(&memberCount); err != nil {
		t.Fatalf("count members: %v", err)
	}
	if hhCount != 1 || memberCount != 1 {
		t.Fatalf("counts after duplicate register: households=%d members=%d, want 1 and 1", hhCount, memberCount)
	}
	var hhName string
	if err := env.db.QueryRow(`SELECT name FROM household`).Scan(&hhName); err != nil {
		t.Fatalf("read household name: %v", err)
	}
	if hhName != "Original House" {
		t.Fatalf("existing household name = %q, want %q", hhName, "Original House")
	}
}

func TestRegisterValidationErrors(t *testing.T) {
	env := newTestEnv(t, nil)

	cases := []struct {
		name string
		body string
	}{
		{
			name: "missing household_name",
			body: `{"household_name":"   ","member_name":"Alice","email":"alice@example.com","timezone":"UTC"}`,
		},
		{
			name: "missing member_name",
			body: `{"household_name":"House","member_name":"","email":"alice@example.com","timezone":"UTC"}`,
		},
		{
			name: "invalid timezone",
			body: `{"household_name":"House","member_name":"Alice","email":"alice@example.com","timezone":"Not/A_Zone"}`,
		},
		{
			name: "missing timezone",
			body: `{"household_name":"House","member_name":"Alice","email":"alice@example.com","timezone":""}`,
		},
		{
			name: "invalid email",
			body: `{"household_name":"House","member_name":"Alice","email":"not-an-email","timezone":"UTC"}`,
		},
		{
			name: "malformed json",
			body: `{bad json`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://example.test/auth/register", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			env.server.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusBadRequest, rec.Body.String())
			}
			var errResp struct {
				Error string `json:"error"`
			}
			if err := json.NewDecoder(rec.Body).Decode(&errResp); err != nil || errResp.Error == "" {
				t.Fatalf("expected JSON error field, got %q", rec.Body.String())
			}
		})
	}
}

func TestMembersEndpointsAuthAndInvite(t *testing.T) {
	env := newTestEnv(t, nil)

	// Unauthenticated GET and POST return 401.
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		req := httptest.NewRequest(method, "/api/members", strings.NewReader(`{"name":"Bob","email":"bob@example.com"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		env.server.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s /api/members status = %d, want %d", method, rec.Code, http.StatusUnauthorized)
		}
	}

	hhID, _ := env.createLinkedMember(t, "Alice's House", "Alice", "alice@example.com")
	aliceCookie := env.signIn(t, "alice@example.com")

	// Invite Bob.
	inviteBody, _ := json.Marshal(map[string]string{
		"name":  "Bob",
		"email": "Bob@Example.com",
	})
	inviteReq := httptest.NewRequest(http.MethodPost, "http://example.test/api/members", bytes.NewReader(inviteBody))
	inviteReq.Header.Set("Content-Type", "application/json")
	inviteReq.AddCookie(aliceCookie)
	inviteRec := httptest.NewRecorder()
	env.server.ServeHTTP(inviteRec, inviteReq)
	if inviteRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/members status = %d, want %d: %s", inviteRec.Code, http.StatusCreated, inviteRec.Body.String())
	}

	var created struct {
		Member struct {
			ID          string `json:"id"`
			HouseholdID string `json:"household_id"`
			Name        string `json:"name"`
		} `json:"member"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(inviteRec.Body).Decode(&created); err != nil {
		t.Fatalf("decode invite response: %v", err)
	}
	if created.Member.ID == "" || created.Member.HouseholdID != hhID || created.Member.Name != "Bob" {
		t.Fatalf("created member = %+v, want Bob in household %s", created.Member, hhID)
	}

	// Bob verifies his magic link and authenticates into the same household.
	bobVerifyURL, ok := env.sentLinks["bob@example.com"]
	if !ok {
		t.Fatal("expected magic link for invited bob@example.com")
	}
	verifyReq := httptest.NewRequest(http.MethodGet, bobVerifyURL, nil)
	verifyRec := httptest.NewRecorder()
	env.server.ServeHTTP(verifyRec, verifyReq)
	if verifyRec.Code != http.StatusSeeOther {
		t.Fatalf("Bob verify status = %d, want %d", verifyRec.Code, http.StatusSeeOther)
	}
	var bobCookie *http.Cookie
	for _, c := range verifyRec.Result().Cookies() {
		if c.Name == web.SessionCookieName {
			bobCookie = c
		}
	}
	if bobCookie == nil {
		t.Fatal("expected session cookie for Bob")
	}

	// Bob lists members and sees both Alice and Bob.
	listReq := httptest.NewRequest(http.MethodGet, "/api/members", nil)
	listReq.AddCookie(bobCookie)
	listRec := httptest.NewRecorder()
	env.server.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("Bob GET /api/members status = %d, want %d", listRec.Code, http.StatusOK)
	}
	var listed struct {
		Members []struct {
			ID          string `json:"id"`
			HouseholdID string `json:"household_id"`
			Name        string `json:"name"`
		} `json:"members"`
	}
	if err := json.NewDecoder(listRec.Body).Decode(&listed); err != nil {
		t.Fatalf("decode members: %v", err)
	}
	if len(listed.Members) != 2 {
		t.Fatalf("expected 2 members, got %+v", listed.Members)
	}
	for _, m := range listed.Members {
		if m.HouseholdID != hhID {
			t.Fatalf("member %+v has household %q, want %q", m, m.HouseholdID, hhID)
		}
	}
}

func TestAddMemberDuplicateEmailNoOrphan(t *testing.T) {
	env := newTestEnv(t, nil)

	hhID, _ := env.createLinkedMember(t, "House A", "Alice", "alice@example.com")
	_, _ = env.createLinkedMember(t, "House B", "Bob", "bob@example.com")
	aliceCookie := env.signIn(t, "alice@example.com")

	// Alice tries to invite bob@example.com (already linked to House B).
	body, _ := json.Marshal(map[string]string{
		"name":  "Bob Clone",
		"email": "bob@example.com",
	})
	req := httptest.NewRequest(http.MethodPost, "http://example.test/api/members", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(aliceCookie)
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)

	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate invite status = %d, want %d: %s", rec.Code, http.StatusConflict, rec.Body.String())
	}

	// Ensure no orphan member was left in House A.
	members, err := env.households.ListMembers(context.Background(), hhID)
	if err != nil {
		t.Fatalf("list members: %v", err)
	}
	if len(members) != 1 || members[0].Name != "Alice" {
		t.Fatalf("House A members = %+v, want only Alice (no orphan)", members)
	}
}

func TestAddMemberValidationErrors(t *testing.T) {
	env := newTestEnv(t, nil)
	_, _ = env.createLinkedMember(t, "House A", "Alice", "alice@example.com")
	cookie := env.signIn(t, "alice@example.com")

	cases := []struct {
		name string
		body string
	}{
		{name: "blank name", body: `{"name":"  ","email":"bob@example.com"}`},
		{name: "invalid email", body: `{"name":"Bob","email":"bad-email"}`},
		{name: "malformed json", body: `{bad`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://example.test/api/members", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(cookie)
			rec := httptest.NewRecorder()
			env.server.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d: %s", rec.Code, http.StatusBadRequest, rec.Body.String())
			}
		})
	}
}

func TestMembersCrossHouseholdIsolation(t *testing.T) {
	env := newTestEnv(t, nil)

	hhA, _ := env.createLinkedMember(t, "House A", "Alice", "alice@example.com")
	hhB, _ := env.createLinkedMember(t, "House B", "Bob", "bob@example.com")
	aliceCookie := env.signIn(t, "alice@example.com")
	bobCookie := env.signIn(t, "bob@example.com")

	// Alice invites Carol -> Carol must only appear in House A, not House B.
	inviteReq := httptest.NewRequest(http.MethodPost, "http://example.test/api/members", strings.NewReader(`{"name":"Carol","email":"carol@example.com"}`))
	inviteReq.Header.Set("Content-Type", "application/json")
	inviteReq.AddCookie(aliceCookie)
	inviteRec := httptest.NewRecorder()
	env.server.ServeHTTP(inviteRec, inviteReq)
	if inviteRec.Code != http.StatusCreated {
		t.Fatalf("Alice invite Carol status = %d, want %d", inviteRec.Code, http.StatusCreated)
	}

	// Bob lists members -> sees only Bob in House B.
	listBReq := httptest.NewRequest(http.MethodGet, "/api/members", nil)
	listBReq.AddCookie(bobCookie)
	listBRec := httptest.NewRecorder()
	env.server.ServeHTTP(listBRec, listBReq)
	if listBRec.Code != http.StatusOK {
		t.Fatalf("Bob GET /api/members status = %d, want %d", listBRec.Code, http.StatusOK)
	}
	var payload struct {
		Members []struct {
			HouseholdID string `json:"household_id"`
			Name        string `json:"name"`
		} `json:"members"`
	}
	if err := json.NewDecoder(listBRec.Body).Decode(&payload); err != nil {
		t.Fatalf("decode Bob members: %v", err)
	}
	if len(payload.Members) != 1 || payload.Members[0].Name != "Bob" || payload.Members[0].HouseholdID != hhB {
		t.Fatalf("Bob saw unexpected members (hhA=%s, hhB=%s): %+v", hhA, hhB, payload.Members)
	}
}

func TestNilHouseholdsServiceFailsCleanly(t *testing.T) {
	env := newTestEnv(t, nil)
	_, _ = env.createLinkedMember(t, "House A", "Alice", "alice@example.com")
	cookie := env.signIn(t, "alice@example.com")

	srv := web.NewServer(web.Config{
		Auth: env.auth,
	})

	regReq := httptest.NewRequest(http.MethodPost, "/auth/register", strings.NewReader(`{"household_name":"H","member_name":"M","email":"m@example.com","timezone":"UTC"}`))
	regReq.Header.Set("Content-Type", "application/json")
	regRec := httptest.NewRecorder()
	srv.ServeHTTP(regRec, regReq)
	if regRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST /auth/register with nil Households status = %d, want %d", regRec.Code, http.StatusServiceUnavailable)
	}

	listReq := httptest.NewRequest(http.MethodGet, "/api/members", nil)
	listReq.AddCookie(cookie)
	listRec := httptest.NewRecorder()
	srv.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/members with nil Households status = %d, want %d", listRec.Code, http.StatusServiceUnavailable)
	}

	addReq := httptest.NewRequest(http.MethodPost, "/api/members", strings.NewReader(`{"name":"Bob","email":"bob@example.com"}`))
	addReq.Header.Set("Content-Type", "application/json")
	addReq.AddCookie(cookie)
	addRec := httptest.NewRecorder()
	srv.ServeHTTP(addRec, addReq)
	if addRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST /api/members with nil Households status = %d, want %d", addRec.Code, http.StatusServiceUnavailable)
	}
}

func TestProviderEndpointsRequireAuth(t *testing.T) {
	env := newTestEnv(t, nil)
	srv := web.NewServer(web.Config{
		Auth:            env.auth,
		Households:      env.households,
		ProviderConfigs: llm.NewProviderConfigs(env.db, nil),
	})

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/provider", ""},
		{http.MethodPut, "/api/provider", `{"provider":"openai","model":"gpt-4o-mini","api_key_ref":"env:OPENAI_API_KEY"}`},
		{http.MethodDelete, "/api/provider", ""},
		{http.MethodPost, "/api/provider/test", `{}`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s unauthenticated status = %d, want %d", tc.method, tc.path, rec.Code, http.StatusUnauthorized)
		}
	}
}

func TestNilProviderConfigsReturns503(t *testing.T) {
	env := newTestEnv(t, nil)
	_, _ = env.createLinkedMember(t, "House A", "Alice", "alice@example.com")
	cookie := env.signIn(t, "alice@example.com")

	srv := web.NewServer(web.Config{
		Auth: env.auth,
	})

	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/provider", ""},
		{http.MethodPut, "/api/provider", `{"provider":"openai","model":"gpt-4o-mini","api_key_ref":"env:OPENAI_API_KEY"}`},
		{http.MethodDelete, "/api/provider", ""},
		{http.MethodPost, "/api/provider/test", `{}`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s with nil ProviderConfigs status = %d, want %d", tc.method, tc.path, rec.Code, http.StatusServiceUnavailable)
		}
	}
}

func TestProviderEndpointsLifecycleAndSecurity(t *testing.T) {
	env := newTestEnv(t, nil)
	_, _ = env.createLinkedMember(t, "House A", "Alice", "alice@example.com")
	_, _ = env.createLinkedMember(t, "House B", "Bob", "bob@example.com")
	aliceCookie := env.signIn(t, "alice@example.com")
	bobCookie := env.signIn(t, "bob@example.com")

	type providerPayload struct {
		Configured bool   `json:"configured"`
		Source     string `json:"source"`
		Provider   string `json:"provider"`
		BaseURL    string `json:"base_url"`
		Model      string `json:"model"`
		APIKeyRef  string `json:"api_key_ref"`
		Timeout    int    `json:"timeout_seconds"`
		Presets    []struct {
			Name    string `json:"name"`
			Label   string `json:"label"`
			BaseURL string `json:"base_url"`
		} `json:"presets"`
	}

	// 1. Unconfigured (source: "none").
	srvNoDefault := web.NewServer(web.Config{
		Auth:            env.auth,
		Households:      env.households,
		ProviderConfigs: llm.NewProviderConfigs(env.db, nil),
	})
	getReq := httptest.NewRequest(http.MethodGet, "/api/provider", nil)
	getReq.AddCookie(aliceCookie)
	getRec := httptest.NewRecorder()
	srvNoDefault.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/provider (none) status = %d, want %d", getRec.Code, http.StatusOK)
	}
	var got providerPayload
	if err := json.NewDecoder(getRec.Body).Decode(&got); err != nil {
		t.Fatalf("decode none payload: %v", err)
	}
	if got.Configured || got.Source != "none" || got.APIKeyRef != "" {
		t.Fatalf("none payload = %+v, want configured=false source=none", got)
	}
	if len(got.Presets) != 4 {
		t.Fatalf("presets count = %d, want 4", len(got.Presets))
	}

	// 2. Deployment default (source: "deployment", api_key_ref omitted).
	deployment := llm.ProviderConfig{
		Provider: "openai",
		BaseURL:  "https://api.openai.com/v1",
		Model:    "gpt-4o-mini",
		APIKey:   "env:SECRET_OPERATOR_KEY",
	}
	srv := web.NewServer(web.Config{
		Auth:            env.auth,
		Households:      env.households,
		ProviderConfigs: llm.NewProviderConfigs(env.db, &deployment),
	})

	getDepReq := httptest.NewRequest(http.MethodGet, "/api/provider", nil)
	getDepReq.AddCookie(aliceCookie)
	getDepRec := httptest.NewRecorder()
	srv.ServeHTTP(getDepRec, getDepReq)
	if getDepRec.Code != http.StatusOK {
		t.Fatalf("GET /api/provider (deployment) status = %d, want %d", getDepRec.Code, http.StatusOK)
	}
	if strings.Contains(getDepRec.Body.String(), "SECRET_OPERATOR_KEY") || strings.Contains(getDepRec.Body.String(), "api_key_ref") {
		t.Fatalf("deployment response leaked api_key_ref: %s", getDepRec.Body.String())
	}
	got = providerPayload{}
	if err := json.NewDecoder(getDepRec.Body).Decode(&got); err != nil {
		t.Fatalf("decode deployment payload: %v", err)
	}
	if !got.Configured || got.Source != "deployment" || got.Provider != "openai" || got.Model != "gpt-4o-mini" {
		t.Fatalf("deployment payload = %+v", got)
	}

	// 3. PUT presets (openai, openrouter, anthropic) with blank base_url auto-fill, plus custom.
	for _, tc := range []struct {
		name        string
		body        string
		wantProv    string
		wantBaseURL string
		wantModel   string
		wantKeyRef  string
		wantTimeout int
	}{
		{
			name:        "openai preset auto-fills base_url",
			body:        `{"provider":"openai","model":"gpt-4o","api_key_ref":"env:HOUSE_OPENAI_KEY"}`,
			wantProv:    "openai",
			wantBaseURL: "https://api.openai.com/v1",
			wantModel:   "gpt-4o",
			wantKeyRef:  "env:HOUSE_OPENAI_KEY",
		},
		{
			name:        "openrouter preset auto-fills base_url",
			body:        `{"provider":"openrouter","model":"openai/gpt-4o-mini","api_key_ref":"env:HOUSE_OR_KEY"}`,
			wantProv:    "openrouter",
			wantBaseURL: "https://openrouter.ai/api/v1",
			wantModel:   "openai/gpt-4o-mini",
			wantKeyRef:  "env:HOUSE_OR_KEY",
		},
		{
			name:        "anthropic preset auto-fills base_url",
			body:        `{"provider":"anthropic","model":"claude-sonnet-4-20250514","api_key_ref":"file:/run/secrets/anthropic"}`,
			wantProv:    "anthropic",
			wantBaseURL: "https://api.anthropic.com/v1",
			wantModel:   "claude-sonnet-4-20250514",
			wantKeyRef:  "file:/run/secrets/anthropic",
		},
		{
			name:        "custom provider with explicit base_url",
			body:        `{"provider":"custom","base_url":"http://localhost:11434/v1","model":"llama3.2","api_key_ref":"env:LOCAL_LLM_KEY"}`,
			wantProv:    "custom",
			wantBaseURL: "http://localhost:11434/v1",
			wantModel:   "llama3.2",
			wantKeyRef:  "env:LOCAL_LLM_KEY",
		},
		{
			name:        "custom local provider with a longer timeout",
			body:        `{"provider":"custom","base_url":"http://localhost:8080/v1","model":"chat","timeout_seconds":180}`,
			wantProv:    "custom",
			wantBaseURL: "http://localhost:8080/v1",
			wantModel:   "chat",
			wantTimeout: 180,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			putReq := httptest.NewRequest(http.MethodPut, "/api/provider", strings.NewReader(tc.body))
			putReq.Header.Set("Content-Type", "application/json")
			putReq.AddCookie(aliceCookie)
			putRec := httptest.NewRecorder()
			srv.ServeHTTP(putRec, putReq)
			if putRec.Code != http.StatusOK {
				t.Fatalf("PUT /api/provider status = %d, want %d; body = %s", putRec.Code, http.StatusOK, putRec.Body.String())
			}
			var resp providerPayload
			if err := json.NewDecoder(putRec.Body).Decode(&resp); err != nil {
				t.Fatalf("decode PUT payload: %v", err)
			}
			if !resp.Configured || resp.Source != "household" || resp.Provider != tc.wantProv || resp.BaseURL != tc.wantBaseURL || resp.Model != tc.wantModel || resp.APIKeyRef != tc.wantKeyRef || resp.Timeout != tc.wantTimeout {
				t.Fatalf("PUT response = %+v, want provider=%q base_url=%q model=%q api_key_ref=%q timeout_seconds=%d", resp, tc.wantProv, tc.wantBaseURL, tc.wantModel, tc.wantKeyRef, tc.wantTimeout)
			}
			getReq := httptest.NewRequest(http.MethodGet, "/api/provider", nil)
			getReq.AddCookie(aliceCookie)
			getRec := httptest.NewRecorder()
			srv.ServeHTTP(getRec, getReq)
			var stored providerPayload
			if err := json.NewDecoder(getRec.Body).Decode(&stored); err != nil {
				t.Fatalf("decode GET payload: %v", err)
			}
			if stored.Timeout != tc.wantTimeout {
				t.Fatalf("GET timeout_seconds = %d, want %d", stored.Timeout, tc.wantTimeout)
			}
		})
	}

	// 4. Cross-household isolation: Bob still sees deployment default, not Alice's household config.
	bobReq := httptest.NewRequest(http.MethodGet, "/api/provider", nil)
	bobReq.AddCookie(bobCookie)
	bobRec := httptest.NewRecorder()
	srv.ServeHTTP(bobRec, bobReq)
	if bobRec.Code != http.StatusOK {
		t.Fatalf("Bob GET /api/provider status = %d, want %d", bobRec.Code, http.StatusOK)
	}
	got = providerPayload{}
	if err := json.NewDecoder(bobRec.Body).Decode(&got); err != nil {
		t.Fatalf("decode Bob payload: %v", err)
	}
	if got.Source != "deployment" || got.Model != "gpt-4o-mini" {
		t.Fatalf("Bob saw unexpected provider config: %+v", got)
	}

	// 5. Invalid PUT inputs return 400 and never echo raw keys or URL credentials.
	for _, tc := range []struct {
		name      string
		body      string
		forbidStr string
	}{
		{
			name:      "raw API key rejected without echoing",
			body:      `{"provider":"openai","model":"gpt-4o-mini","api_key_ref":"sk-secret-12345"}`,
			forbidStr: "sk-secret-12345",
		},
		{
			name:      "relative file path rejected without echoing",
			body:      `{"provider":"openai","model":"gpt-4o-mini","api_key_ref":"file:relative/secret.txt"}`,
			forbidStr: "relative/secret.txt",
		},
		{
			name:      "URL credentials rejected without echoing",
			body:      `{"provider":"custom","base_url":"https://user:supersecret@example.com/v1","model":"gpt-4o-mini","api_key_ref":"env:OPENAI_API_KEY"}`,
			forbidStr: "supersecret",
		},
		{
			name:      "URL query rejected",
			body:      `{"provider":"custom","base_url":"https://example.com/v1?api_key=leakme","model":"gpt-4o-mini","api_key_ref":"env:OPENAI_API_KEY"}`,
			forbidStr: "leakme",
		},
		{
			name: "blank model rejected",
			body: `{"provider":"openai","model":"   ","api_key_ref":"env:OPENAI_API_KEY"}`,
		},
		{
			name: "custom without base_url rejected",
			body: `{"provider":"custom","model":"llama3.2","api_key_ref":"env:LOCAL_LLM_KEY"}`,
		},
		{
			name: "negative timeout rejected",
			body: `{"provider":"custom","base_url":"http://localhost:8080/v1","model":"chat","timeout_seconds":-5}`,
		},
		{
			name: "malformed JSON rejected",
			body: `{"provider":"openai"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPut, "/api/provider", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.AddCookie(aliceCookie)
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("PUT /api/provider status = %d, want %d; body = %s", rec.Code, http.StatusBadRequest, rec.Body.String())
			}
			if tc.forbidStr != "" && strings.Contains(rec.Body.String(), tc.forbidStr) {
				t.Fatalf("400 response leaked sensitive input %q: %s", tc.forbidStr, rec.Body.String())
			}
		})
	}

	// 6. DELETE /api/provider reverts Alice to deployment default.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/provider", nil)
	delReq.AddCookie(aliceCookie)
	delRec := httptest.NewRecorder()
	srv.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/provider status = %d, want %d", delRec.Code, http.StatusOK)
	}
	if strings.Contains(delRec.Body.String(), "SECRET_OPERATOR_KEY") {
		t.Fatalf("DELETE fallback response leaked deployment api_key_ref: %s", delRec.Body.String())
	}
	got = providerPayload{}
	if err := json.NewDecoder(delRec.Body).Decode(&got); err != nil {
		t.Fatalf("decode DELETE payload: %v", err)
	}
	if !got.Configured || got.Source != "deployment" {
		t.Fatalf("DELETE fallback payload = %+v, want configured=true source=deployment", got)
	}

	// 7. DELETE /api/provider without deployment default falls back to none.
	delNoneReq := httptest.NewRequest(http.MethodDelete, "/api/provider", nil)
	delNoneReq.AddCookie(aliceCookie)
	delNoneRec := httptest.NewRecorder()
	srvNoDefault.ServeHTTP(delNoneRec, delNoneReq)
	if delNoneRec.Code != http.StatusOK {
		t.Fatalf("DELETE /api/provider (no default) status = %d, want %d", delNoneRec.Code, http.StatusOK)
	}
	got = providerPayload{}
	if err := json.NewDecoder(delNoneRec.Body).Decode(&got); err != nil {
		t.Fatalf("decode DELETE none payload: %v", err)
	}
	if got.Configured || got.Source != "none" {
		t.Fatalf("DELETE none payload = %+v, want configured=false source=none", got)
	}
}

func TestIndexIncludesProviderPanel(t *testing.T) {
	env := newTestEnv(t, nil)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`id="provider-btn"`,
		`id="provider-panel"`,
		`id="provider-form"`,
		`id="provider-select"`,
		`id="provider-base-url"`,
		`id="provider-model"`,
		`id="provider-api-key-ref"`,
		`id="provider-timeout"`,
		`id="provider-test"`,
		`id="provider-reset"`,
		`id="provider-feedback"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET / HTML missing %s", want)
		}
	}
}

func TestProviderTestEndpoint(t *testing.T) {
	const deploySecret = "sk-deploy-secret-xyz789"
	const householdSecret = "sk-household-secret-abc123"
	const unsavedSecret = "sk-unsaved-secret-def456"
	t.Setenv("TEST_DEPLOY_LLM_KEY", deploySecret)
	t.Setenv("TEST_HOUSEHOLD_LLM_KEY", householdSecret)
	t.Setenv("TEST_UNSAVED_LLM_KEY", unsavedSecret)

	type testResp struct {
		OK        bool   `json:"ok"`
		Provider  string `json:"provider"`
		Model     string `json:"model"`
		LatencyMS int64  `json:"latency_ms"`
		Category  string `json:"category"`
		Error     string `json:"error"`
	}

	postTest := func(t *testing.T, srv *web.Server, cookie *http.Cookie, body string) (*httptest.ResponseRecorder, testResp) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/provider/test", strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		var out testResp
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatalf("decode /api/provider/test response %q: %v", rec.Body.String(), err)
			}
		}
		return rec, out
	}

	t.Run("unconfigured household returns not_configured", func(t *testing.T) {
		env := newTestEnv(t, nil)
		_, _ = env.createLinkedMember(t, "House A", "Alice", "alice@example.com")
		cookie := env.signIn(t, "alice@example.com")

		srv := web.NewServer(web.Config{
			Auth:            env.auth,
			Households:      env.households,
			ProviderConfigs: llm.NewProviderConfigs(env.db, nil),
		})

		rec, got := postTest(t, srv, cookie, `{}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if got.OK || got.Category != "not_configured" {
			t.Fatalf("got = %+v, want ok=false category=not_configured", got)
		}
	})

	t.Run("malformed JSON returns 400", func(t *testing.T) {
		env := newTestEnv(t, nil)
		_, _ = env.createLinkedMember(t, "House A", "Alice", "alice@example.com")
		cookie := env.signIn(t, "alice@example.com")

		srv := web.NewServer(web.Config{
			Auth:            env.auth,
			Households:      env.households,
			ProviderConfigs: llm.NewProviderConfigs(env.db, nil),
		})

		rec, _ := postTest(t, srv, cookie, `{not json`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
	})

	t.Run("deployment default and saved household and unsaved form values without persisting", func(t *testing.T) {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/chat/completions":
				authHeader := r.Header.Get("Authorization")
				if authHeader == "Bearer "+deploySecret {
					_, _ = w.Write([]byte(`{"model":"gpt-4o-mini","choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
					return
				}
				if authHeader == "Bearer "+householdSecret {
					_, _ = w.Write([]byte(`{"model":"gpt-4o","choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"bad key: ` + strings.TrimPrefix(authHeader, "Bearer ") + `"}}`))
			case "/v1/messages":
				if r.Header.Get("x-api-key") == unsavedSecret {
					_, _ = w.Write([]byte(`{"model":"claude-3-5-haiku-latest","content":[{"type":"text","text":"ok"}]}`))
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"unauthorized"}}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer upstream.Close()

		env := newTestEnv(t, nil)
		hh, _ := env.createLinkedMember(t, "House A", "Alice", "alice@example.com")
		cookie := env.signIn(t, "alice@example.com")

		deployment := llm.ProviderConfig{
			Provider: "openai",
			BaseURL:  upstream.URL + "/v1",
			Model:    "gpt-4o-mini",
			APIKey:   "env:TEST_DEPLOY_LLM_KEY",
		}
		providerConfigs := llm.NewProviderConfigs(env.db, &deployment)
		srv := web.NewServer(web.Config{
			Auth:               env.auth,
			Households:         env.households,
			ProviderConfigs:    providerConfigs,
			ProviderHTTPClient: upstream.Client(),
		})

		// 1. Test deployment default with empty body: passes and never leaks ref or secret.
		rec, got := postTest(t, srv, cookie, "")
		if rec.Code != http.StatusOK || !got.OK || got.Provider != "openai" || got.Model != "gpt-4o-mini" {
			t.Fatalf("deployment test got status=%d body=%s", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "TEST_DEPLOY_LLM_KEY") || strings.Contains(rec.Body.String(), deploySecret) {
			t.Fatalf("deployment test leaked secret or ref: %s", rec.Body.String())
		}

		// 2. Test unsaved form values (Anthropic): passes and does NOT persist to DB.
		unsavedBody := `{"provider":"anthropic","base_url":"` + upstream.URL + `/v1","model":"claude-3-5-haiku-latest","api_key_ref":"env:TEST_UNSAVED_LLM_KEY"}`
		rec, got = postTest(t, srv, cookie, unsavedBody)
		if rec.Code != http.StatusOK || !got.OK || got.Provider != "anthropic" || got.Model != "claude-3-5-haiku-latest" {
			t.Fatalf("unsaved test got status=%d body=%s", rec.Code, rec.Body.String())
		}
		_, source, err := providerConfigs.LookupForHousehold(t.Context(), hh)
		if err != nil {
			t.Fatalf("LookupForHousehold: %v", err)
		}
		if source != llm.ProviderSourceDeployment {
			t.Fatalf("source after unsaved test = %q, want %q (must not persist)", source, llm.ProviderSourceDeployment)
		}

		// 3. Save household override and test saved household config with {}.
		if err := providerConfigs.Save(t.Context(), hh, llm.ProviderConfig{
			Provider: "openai",
			BaseURL:  upstream.URL + "/v1",
			Model:    "gpt-4o",
			APIKey:   "env:TEST_HOUSEHOLD_LLM_KEY",
		}); err != nil {
			t.Fatalf("Save: %v", err)
		}
		rec, got = postTest(t, srv, cookie, `{}`)
		if rec.Code != http.StatusOK || !got.OK || got.Model != "gpt-4o" {
			t.Fatalf("saved household test got status=%d body=%s", rec.Code, rec.Body.String())
		}

		// 4. Failure categories propagate cleanly and redact secrets.
		badAuthBody := `{"provider":"openai","base_url":"` + upstream.URL + `/v1","model":"gpt-4o-mini","api_key_ref":"env:TEST_UNSAVED_LLM_KEY"}`
		rec, got = postTest(t, srv, cookie, badAuthBody)
		if rec.Code != http.StatusOK || got.OK || got.Category != string(llm.ConnectionErrAuthFailed) {
			t.Fatalf("auth failure got status=%d parsed=%+v", rec.Code, got)
		}
		if strings.Contains(rec.Body.String(), unsavedSecret) {
			t.Fatalf("auth failure leaked secret: %s", rec.Body.String())
		}

		missingSecretBody := `{"provider":"openai","base_url":"` + upstream.URL + `/v1","model":"gpt-4o-mini","api_key_ref":"env:UNSET_WEB_TEST_KEY"}`
		rec, got = postTest(t, srv, cookie, missingSecretBody)
		if rec.Code != http.StatusOK || got.OK || got.Category != string(llm.ConnectionErrSecretUnavailable) {
			t.Fatalf("missing secret got status=%d parsed=%+v", rec.Code, got)
		}
	})

	t.Run("deployment secret_unavailable does not leak api_key_ref", func(t *testing.T) {
		env := newTestEnv(t, nil)
		_, _ = env.createLinkedMember(t, "House A", "Alice", "alice@example.com")
		cookie := env.signIn(t, "alice@example.com")

		const secretRef = "file:/etc/secrets/operator-only-llm-key"
		deployment := llm.ProviderConfig{
			Provider: "openai",
			BaseURL:  "https://api.openai.com/v1",
			Model:    "gpt-4o-mini",
			APIKey:   llm.SecretRef(secretRef),
		}
		srv := web.NewServer(web.Config{
			Auth:            env.auth,
			Households:      env.households,
			ProviderConfigs: llm.NewProviderConfigs(env.db, &deployment),
		})

		rec, got := postTest(t, srv, cookie, `{}`)
		if rec.Code != http.StatusOK || got.OK || got.Category != string(llm.ConnectionErrSecretUnavailable) {
			t.Fatalf("deployment secret_unavailable got status=%d parsed=%+v", rec.Code, got)
		}
		if strings.Contains(rec.Body.String(), secretRef) || strings.Contains(rec.Body.String(), "operator-only-llm-key") {
			t.Fatalf("deployment secret_unavailable leaked api_key_ref: %s", rec.Body.String())
		}
	})
}

type sseEvent struct {
	name string
	data string
}

// readSSEEvent reads one Server-Sent Event, skipping comment lines.
func readSSEEvent(t *testing.T, r *bufio.Reader) sseEvent {
	t.Helper()
	var ev sseEvent
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("read event stream: %v (partial event %+v)", err, ev)
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "":
			if ev.name != "" || ev.data != "" {
				return ev
			}
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event: "):
			ev.name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			ev.data += strings.TrimPrefix(line, "data: ")
		}
	}
}

func TestChatStreamsProgressToEventStreamClients(t *testing.T) {
	release := make(chan struct{})
	env := newTestEnv(t, web.ChatResponderFunc(func(ctx context.Context, _ auth.Principal, msg string) (string, error) {
		llm.ReportProgress(ctx, 1)
		llm.ReportProgress(ctx, 2)
		select {
		case <-release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		if msg == "fail" {
			return "", errors.New("model provider is down")
		}
		return "Reply: " + msg, nil
	}))
	hhID, memberID := env.createLinkedMember(t, "Household A", "Alice", "alice@example.com")
	cookie := env.signIn(t, "alice@example.com")
	ts := httptest.NewServer(env.server)
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	post := func(t *testing.T, message, accept string) *http.Response {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"message": message})
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, ts.URL+"/api/chat", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if accept != "" {
			req.Header.Set("Accept", accept)
		}
		req.AddCookie(cookie)
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("POST /api/chat: %v", err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}

	t.Run("progress arrives before the reply", func(t *testing.T) {
		resp := post(t, "Plan tacos", "text/event-stream")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
			t.Fatalf("Content-Type = %q, want text/event-stream", ct)
		}
		r := bufio.NewReader(resp.Body)
		// The responder is still blocked here, so these events prove the server flushes as it goes.
		for _, want := range []string{`{"tokens":1}`, `{"tokens":2}`} {
			if ev := readSSEEvent(t, r); ev.name != "progress" || ev.data != want {
				t.Fatalf("event = %+v, want progress %s", ev, want)
			}
		}
		close(release)

		ev := readSSEEvent(t, r)
		if ev.name != "reply" {
			t.Fatalf("event = %+v, want reply", ev)
		}
		var got struct {
			Message web.Message `json:"message"`
			Reply   web.Message `json:"reply"`
		}
		if err := json.Unmarshal([]byte(ev.data), &got); err != nil {
			t.Fatalf("decode reply event: %v", err)
		}
		if got.Message.Role != "user" || got.Message.Content != "Plan tacos" || got.Message.MemberID != memberID || got.Message.HouseholdID != hhID {
			t.Errorf("message = %+v", got.Message)
		}
		if got.Reply.Role != "assistant" || got.Reply.Content != "Reply: Plan tacos" {
			t.Errorf("reply = %+v", got.Reply)
		}
	})

	t.Run("a failed reply ends with an error event and stores nothing", func(t *testing.T) {
		r := bufio.NewReader(post(t, "fail", "text/event-stream").Body)
		readSSEEvent(t, r)
		readSSEEvent(t, r)
		if ev := readSSEEvent(t, r); ev.name != "error" || ev.data != `{"error":"could not generate reply"}` {
			t.Fatalf("event = %+v, want error could not generate reply", ev)
		}
	})

	t.Run("JSON clients still get one JSON response", func(t *testing.T) {
		resp := post(t, "Plan soup", "")
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Fatalf("Content-Type = %q, want application/json", ct)
		}
		var got struct {
			Reply web.Message `json:"reply"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
			t.Fatalf("decode JSON reply: %v", err)
		}
		if got.Reply.Content != "Reply: Plan soup" {
			t.Errorf("reply = %+v, want Reply: Plan soup", got.Reply)
		}
	})

	t.Run("validation errors stay plain JSON", func(t *testing.T) {
		resp := post(t, "   ", "text/event-stream")
		if resp.StatusCode != http.StatusBadRequest || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
			t.Fatalf("status = %d, Content-Type = %q; want 400 JSON", resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	})

	listReq := httptest.NewRequest(http.MethodGet, "/api/messages", nil)
	listReq.AddCookie(cookie)
	listRec := httptest.NewRecorder()
	env.server.ServeHTTP(listRec, listReq)
	var list struct {
		Messages []web.Message `json:"messages"`
	}
	if err := json.NewDecoder(listRec.Body).Decode(&list); err != nil {
		t.Fatalf("decode messages: %v", err)
	}
	// Two successful exchanges, streamed and JSON; the failed one stores nothing.
	if len(list.Messages) != 4 {
		t.Fatalf("stored %d messages, want 4: %+v", len(list.Messages), list.Messages)
	}
}

func TestPreferencesAndStaplesAPI(t *testing.T) {
	env := newTestEnv(t, nil)
	_, aliceID := env.createLinkedMember(t, "House A", "Alice", "alice@example.com")
	_, bobID := env.createLinkedMember(t, "House B", "Bob", "bob@example.com")
	aliceCookie := env.signIn(t, "alice@example.com")
	bobCookie := env.signIn(t, "bob@example.com")

	// Unauthenticated requests are rejected.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/preferences"},
		{http.MethodPost, "/api/preferences"},
		{http.MethodDelete, "/api/preferences/any"},
		{http.MethodGet, "/api/staples"},
		{http.MethodPost, "/api/staples"},
		{http.MethodDelete, "/api/staples/any"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		env.server.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without session: status = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}

	// Add a household-wide hard allergy.
	addPrefReq := httptest.NewRequest(http.MethodPost, "/api/preferences", strings.NewReader(`{
		"kind": "hard",
		"category": "allergy",
		"value": "peanuts"
	}`))
	addPrefReq.Header.Set("Content-Type", "application/json")
	addPrefReq.AddCookie(aliceCookie)
	addPrefRec := httptest.NewRecorder()
	env.server.ServeHTTP(addPrefRec, addPrefReq)
	if addPrefRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/preferences (hard): status = %d, body = %s", addPrefRec.Code, addPrefRec.Body.String())
	}
	var createdHard struct {
		Preference struct {
			ID       string `json:"id"`
			MemberID string `json:"member_id"`
			Kind     string `json:"kind"`
			Category string `json:"category"`
			Value    string `json:"value"`
			Strength *int   `json:"strength"`
		} `json:"preference"`
	}
	if err := json.NewDecoder(addPrefRec.Body).Decode(&createdHard); err != nil {
		t.Fatalf("decode hard preference: %v", err)
	}
	if createdHard.Preference.ID == "" || createdHard.Preference.MemberID != "" || createdHard.Preference.Value != "peanuts" || createdHard.Preference.Strength != nil {
		t.Fatalf("unexpected hard preference: %+v", createdHard.Preference)
	}

	// Add an individual soft preference for Alice.
	addSoftReq := httptest.NewRequest(http.MethodPost, "/api/preferences", strings.NewReader(`{
		"member_id": "`+aliceID+`",
		"kind": "soft",
		"category": "cuisine",
		"value": "Italian",
		"strength": 4
	}`))
	addSoftReq.Header.Set("Content-Type", "application/json")
	addSoftReq.AddCookie(aliceCookie)
	addSoftRec := httptest.NewRecorder()
	env.server.ServeHTTP(addSoftRec, addSoftReq)
	if addSoftRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/preferences (soft): status = %d, body = %s", addSoftRec.Code, addSoftRec.Body.String())
	}
	var createdSoft struct {
		Preference struct {
			ID         string `json:"id"`
			MemberID   string `json:"member_id"`
			MemberName string `json:"member_name"`
			Strength   *int   `json:"strength"`
		} `json:"preference"`
	}
	if err := json.NewDecoder(addSoftRec.Body).Decode(&createdSoft); err != nil {
		t.Fatalf("decode soft preference: %v", err)
	}
	if createdSoft.Preference.MemberName != "Alice" || createdSoft.Preference.Strength == nil || *createdSoft.Preference.Strength != 4 {
		t.Fatalf("unexpected soft preference: %+v", createdSoft.Preference)
	}

	// Invalid preference payloads return 400.
	for _, body := range []string{
		`{"kind":"soft","category":"cuisine","value":"Thai"}`,
		`{"kind":"hard","category":"allergy","value":"dairy","strength":3}`,
		`{"kind":"hard","category":"bogus","value":"dairy"}`,
		`{"member_id":"` + bobID + `","kind":"hard","category":"allergy","value":"shellfish"}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/preferences", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(aliceCookie)
		rec := httptest.NewRecorder()
		env.server.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST /api/preferences %s: status = %d, want 400", body, rec.Code)
		}
	}

	// Cross-household isolation: Bob sees no preferences and cannot delete Alice's.
	bobListReq := httptest.NewRequest(http.MethodGet, "/api/preferences", nil)
	bobListReq.AddCookie(bobCookie)
	bobListRec := httptest.NewRecorder()
	env.server.ServeHTTP(bobListRec, bobListReq)
	if bobListRec.Code != http.StatusOK || !strings.Contains(bobListRec.Body.String(), `"preferences":[]`) {
		t.Fatalf("Bob GET /api/preferences = %d %s, want empty list", bobListRec.Code, bobListRec.Body.String())
	}

	bobDelReq := httptest.NewRequest(http.MethodDelete, "/api/preferences/"+createdHard.Preference.ID, nil)
	bobDelReq.AddCookie(bobCookie)
	bobDelRec := httptest.NewRecorder()
	env.server.ServeHTTP(bobDelRec, bobDelReq)
	if bobDelRec.Code != http.StatusNotFound {
		t.Fatalf("Bob DELETE Alice's preference: status = %d, want 404", bobDelRec.Code)
	}

	// Alice lists both preferences, then deletes one.
	aliceListReq := httptest.NewRequest(http.MethodGet, "/api/preferences", nil)
	aliceListReq.AddCookie(aliceCookie)
	aliceListRec := httptest.NewRecorder()
	env.server.ServeHTTP(aliceListRec, aliceListReq)
	if aliceListRec.Code != http.StatusOK || !strings.Contains(aliceListRec.Body.String(), `"peanuts"`) || !strings.Contains(aliceListRec.Body.String(), `"Italian"`) {
		t.Fatalf("Alice GET /api/preferences = %d %s", aliceListRec.Code, aliceListRec.Body.String())
	}

	aliceDelReq := httptest.NewRequest(http.MethodDelete, "/api/preferences/"+createdHard.Preference.ID, nil)
	aliceDelReq.AddCookie(aliceCookie)
	aliceDelRec := httptest.NewRecorder()
	env.server.ServeHTTP(aliceDelRec, aliceDelReq)
	if aliceDelRec.Code != http.StatusOK {
		t.Fatalf("Alice DELETE preference: status = %d, body = %s", aliceDelRec.Code, aliceDelRec.Body.String())
	}

	// Staples CRUD and isolation.
	addStapleReq := httptest.NewRequest(http.MethodPost, "/api/staples", strings.NewReader(`{"name":"olive oil"}`))
	addStapleReq.Header.Set("Content-Type", "application/json")
	addStapleReq.AddCookie(aliceCookie)
	addStapleRec := httptest.NewRecorder()
	env.server.ServeHTTP(addStapleRec, addStapleReq)
	if addStapleRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/staples: status = %d, body = %s", addStapleRec.Code, addStapleRec.Body.String())
	}
	var createdStaple struct {
		Staple struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"staple"`
	}
	if err := json.NewDecoder(addStapleRec.Body).Decode(&createdStaple); err != nil {
		t.Fatalf("decode staple: %v", err)
	}
	if createdStaple.Staple.ID == "" || createdStaple.Staple.Name != "olive oil" {
		t.Fatalf("unexpected staple: %+v", createdStaple.Staple)
	}

	// Blank staple rejected.
	blankStapleReq := httptest.NewRequest(http.MethodPost, "/api/staples", strings.NewReader(`{"name":"   "}`))
	blankStapleReq.Header.Set("Content-Type", "application/json")
	blankStapleReq.AddCookie(aliceCookie)
	blankStapleRec := httptest.NewRecorder()
	env.server.ServeHTTP(blankStapleRec, blankStapleReq)
	if blankStapleRec.Code != http.StatusBadRequest {
		t.Errorf("POST /api/staples blank: status = %d, want 400", blankStapleRec.Code)
	}

	// Bob cannot delete Alice's staple.
	bobDelStapleReq := httptest.NewRequest(http.MethodDelete, "/api/staples/"+createdStaple.Staple.ID, nil)
	bobDelStapleReq.AddCookie(bobCookie)
	bobDelStapleRec := httptest.NewRecorder()
	env.server.ServeHTTP(bobDelStapleRec, bobDelStapleReq)
	if bobDelStapleRec.Code != http.StatusNotFound {
		t.Fatalf("Bob DELETE Alice's staple: status = %d, want 404", bobDelStapleRec.Code)
	}

	// Alice lists and deletes her staple.
	aliceStaplesReq := httptest.NewRequest(http.MethodGet, "/api/staples", nil)
	aliceStaplesReq.AddCookie(aliceCookie)
	aliceStaplesRec := httptest.NewRecorder()
	env.server.ServeHTTP(aliceStaplesRec, aliceStaplesReq)
	if aliceStaplesRec.Code != http.StatusOK || !strings.Contains(aliceStaplesRec.Body.String(), `"olive oil"`) {
		t.Fatalf("Alice GET /api/staples = %d %s", aliceStaplesRec.Code, aliceStaplesRec.Body.String())
	}

	aliceDelStapleReq := httptest.NewRequest(http.MethodDelete, "/api/staples/"+createdStaple.Staple.ID, nil)
	aliceDelStapleReq.AddCookie(aliceCookie)
	aliceDelStapleRec := httptest.NewRecorder()
	env.server.ServeHTTP(aliceDelStapleRec, aliceDelStapleReq)
	if aliceDelStapleRec.Code != http.StatusOK {
		t.Fatalf("Alice DELETE staple: status = %d, body = %s", aliceDelStapleRec.Code, aliceDelStapleRec.Body.String())
	}
}

func TestRecipesAPIAndURLImport(t *testing.T) {
	const recipePageHTML = `<!doctype html>
<html><head><script type="application/ld+json">{
  "@context": "https://schema.org",
  "@type": "Recipe",
  "name": "Lentil Soup",
  "description": "Cozy red lentil soup.",
  "author": {"@type": "Person", "name": "Chef Sam"},
  "recipeYield": "4 servings",
  "recipeCuisine": "Mediterranean",
  "recipeIngredient": ["200 g red lentils", "1 onion", "2 tbsp olive oil"],
  "recipeInstructions": ["Saute onion in olive oil.", "Simmer lentils for 25 minutes."]
}</script></head><body></body></html>`

	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/lentil-soup":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(recipePageHTML))
		case "/plain":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><body>Just a blog post.</body></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer site.Close()

	env := newTestEnv(t, nil)
	recipes := recipe.NewService(env.db)
	env.server = web.NewServer(web.Config{
		Auth:             env.auth,
		Households:       env.households,
		Recipes:          recipes,
		RecipeHTTPClient: site.Client(),
		Database:         env.db,
		MagicLinkSender: web.MagicLinkSenderFunc(func(_ context.Context, email, verifyURL string) error {
			env.sentLinks[email] = verifyURL
			return nil
		}),
	})

	_, _ = env.createLinkedMember(t, "House A", "Alice", "alice@example.com")
	_, _ = env.createLinkedMember(t, "House B", "Bob", "bob@example.com")
	aliceCookie := env.signIn(t, "alice@example.com")
	bobCookie := env.signIn(t, "bob@example.com")

	// Unauthenticated requests are rejected.
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/recipes"},
		{http.MethodPost, "/api/recipes"},
		{http.MethodPost, "/api/recipes/import"},
		{http.MethodDelete, "/api/recipes/any"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		env.server.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without session: status = %d, want 401", tc.method, tc.path, rec.Code)
		}
	}

	// Manual creation using free-text lines.
	createReq := httptest.NewRequest(http.MethodPost, "/api/recipes", strings.NewReader(`{
		"title": "Family Pasta",
		"description": "Quick tomato pasta",
		"portions": 3,
		"ingredients_text": "300 g spaghetti\n2 cans crushed tomatoes\n1 tbsp olive oil",
		"instructions_text": "Boil spaghetti.\nSimmer sauce and combine.",
		"satisfies": ["italian", "vegetarian"],
		"conflicts": ["gluten"]
	}`))
	createReq.Header.Set("Content-Type", "application/json")
	createReq.AddCookie(aliceCookie)
	createRec := httptest.NewRecorder()
	env.server.ServeHTTP(createRec, createReq)
	if createRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/recipes: status = %d, body = %s", createRec.Code, createRec.Body.String())
	}
	var created struct {
		Recipe struct {
			ID          string `json:"id"`
			Title       string `json:"title"`
			Portions    int    `json:"portions"`
			Ingredients []struct {
				Name     string  `json:"name"`
				Quantity float64 `json:"quantity"`
				Unit     string  `json:"unit"`
			} `json:"ingredients"`
			Source struct {
				Type string `json:"type"`
			} `json:"source"`
		} `json:"recipe"`
	}
	if err := json.NewDecoder(createRec.Body).Decode(&created); err != nil {
		t.Fatalf("decode created recipe: %v", err)
	}
	if created.Recipe.ID == "" || created.Recipe.Title != "Family Pasta" || created.Recipe.Portions != 3 ||
		len(created.Recipe.Ingredients) != 3 || created.Recipe.Source.Type != "manual" {
		t.Fatalf("unexpected created recipe: %+v", created.Recipe)
	}

	// URL import succeeds with Schema.org Recipe metadata.
	importReq := httptest.NewRequest(http.MethodPost, "/api/recipes/import", strings.NewReader(`{"url":"`+site.URL+`/lentil-soup"}`))
	importReq.Header.Set("Content-Type", "application/json")
	importReq.AddCookie(aliceCookie)
	importRec := httptest.NewRecorder()
	env.server.ServeHTTP(importRec, importReq)
	if importRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/recipes/import: status = %d, body = %s", importRec.Code, importRec.Body.String())
	}
	if !strings.Contains(importRec.Body.String(), `"Lentil Soup"`) || !strings.Contains(importRec.Body.String(), `"Chef Sam"`) {
		t.Fatalf("import response missing title/author: %s", importRec.Body.String())
	}

	// Page without Schema.org Recipe returns 422 cleanly.
	noMetaReq := httptest.NewRequest(http.MethodPost, "/api/recipes/import", strings.NewReader(`{"url":"`+site.URL+`/plain"}`))
	noMetaReq.Header.Set("Content-Type", "application/json")
	noMetaReq.AddCookie(aliceCookie)
	noMetaRec := httptest.NewRecorder()
	env.server.ServeHTTP(noMetaRec, noMetaReq)
	if noMetaRec.Code != http.StatusUnprocessableEntity {
		t.Errorf("POST /api/recipes/import (no metadata): status = %d, want 422", noMetaRec.Code)
	}

	// Upstream HTTP 404 returns 502 with only the status code (no internal dial details).
	notFoundReq := httptest.NewRequest(http.MethodPost, "/api/recipes/import", strings.NewReader(`{"url":"`+site.URL+`/missing"}`))
	notFoundReq.Header.Set("Content-Type", "application/json")
	notFoundReq.AddCookie(aliceCookie)
	notFoundRec := httptest.NewRecorder()
	env.server.ServeHTTP(notFoundRec, notFoundReq)
	if notFoundRec.Code != http.StatusBadGateway || !strings.Contains(notFoundRec.Body.String(), "HTTP 404") {
		t.Errorf("POST /api/recipes/import (404): status = %d body = %s", notFoundRec.Code, notFoundRec.Body.String())
	}

	// Default (nil) RecipeHTTPClient blocks loopback SSRF and does not leak dial/socket errors.
	defaultServer := web.NewServer(web.Config{
		Auth:       env.auth,
		Households: env.households,
		Recipes:    recipes,
		Database:   env.db,
	})
	ssrfReq := httptest.NewRequest(http.MethodPost, "/api/recipes/import", strings.NewReader(`{"url":"`+site.URL+`/lentil-soup"}`))
	ssrfReq.Header.Set("Content-Type", "application/json")
	ssrfReq.AddCookie(aliceCookie)
	ssrfRec := httptest.NewRecorder()
	defaultServer.ServeHTTP(ssrfRec, ssrfReq)
	if ssrfRec.Code != http.StatusBadRequest {
		t.Errorf("POST /api/recipes/import (SSRF loopback): status = %d body = %s, want 400", ssrfRec.Code, ssrfRec.Body.String())
	}
	if strings.Contains(ssrfRec.Body.String(), "127.0.0.1") || strings.Contains(ssrfRec.Body.String(), "dial tcp") {
		t.Errorf("SSRF error leaked internal details: %s", ssrfRec.Body.String())
	}

	// Household isolation: Bob sees no recipes and cannot delete Alice's.
	bobListReq := httptest.NewRequest(http.MethodGet, "/api/recipes", nil)
	bobListReq.AddCookie(bobCookie)
	bobListRec := httptest.NewRecorder()
	env.server.ServeHTTP(bobListRec, bobListReq)
	if bobListRec.Code != http.StatusOK || !strings.Contains(bobListRec.Body.String(), `"recipes":[]`) {
		t.Fatalf("Bob GET /api/recipes = %d %s, want empty list", bobListRec.Code, bobListRec.Body.String())
	}

	bobDelReq := httptest.NewRequest(http.MethodDelete, "/api/recipes/"+created.Recipe.ID, nil)
	bobDelReq.AddCookie(bobCookie)
	bobDelRec := httptest.NewRecorder()
	env.server.ServeHTTP(bobDelRec, bobDelReq)
	if bobDelRec.Code != http.StatusNotFound {
		t.Fatalf("Bob DELETE Alice's recipe: status = %d, want 404", bobDelRec.Code)
	}

	// Alice lists both recipes and deletes the manual one.
	aliceListReq := httptest.NewRequest(http.MethodGet, "/api/recipes", nil)
	aliceListReq.AddCookie(aliceCookie)
	aliceListRec := httptest.NewRecorder()
	env.server.ServeHTTP(aliceListRec, aliceListReq)
	if aliceListRec.Code != http.StatusOK ||
		!strings.Contains(aliceListRec.Body.String(), `"Family Pasta"`) ||
		!strings.Contains(aliceListRec.Body.String(), `"Lentil Soup"`) {
		t.Fatalf("Alice GET /api/recipes = %d %s", aliceListRec.Code, aliceListRec.Body.String())
	}

	aliceDelReq := httptest.NewRequest(http.MethodDelete, "/api/recipes/"+created.Recipe.ID, nil)
	aliceDelReq.AddCookie(aliceCookie)
	aliceDelRec := httptest.NewRecorder()
	env.server.ServeHTTP(aliceDelRec, aliceDelReq)
	if aliceDelRec.Code != http.StatusOK {
		t.Fatalf("Alice DELETE recipe: status = %d, body = %s", aliceDelRec.Code, aliceDelRec.Body.String())
	}
}
