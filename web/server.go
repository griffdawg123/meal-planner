// Package web serves the hosted web chat UI and magic-link authentication endpoints.
package web

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/griffdawg123/meal-planner/auth"
	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/llm"
	"github.com/griffdawg123/meal-planner/recipe"
)

// SessionCookieName is the HTTP cookie that carries the authenticated web session token.
const SessionCookieName = "meal_planner_session"

const maxRequestBodyBytes = 64 * 1024

//go:embed static/*
var staticFiles embed.FS

// MagicLinkSender delivers a magic-link sign-in URL to the requesting email address.
type MagicLinkSender interface {
	SendMagicLink(ctx context.Context, email, verifyURL string) error
}

// MagicLinkSenderFunc adapts a function to MagicLinkSender.
type MagicLinkSenderFunc func(ctx context.Context, email, verifyURL string) error

// SendMagicLink calls f.
func (f MagicLinkSenderFunc) SendMagicLink(ctx context.Context, email, verifyURL string) error {
	return f(ctx, email, verifyURL)
}

// LoggingMagicLinkSender logs magic-link sign-in URLs for local and self-hosted UAT when no
// external mailer is configured.
var LoggingMagicLinkSender MagicLinkSender = MagicLinkSenderFunc(func(_ context.Context, email, verifyURL string) error {
	log.Printf("web: magic link for %s: %s", email, verifyURL)
	return nil
})

// ChatResponder produces an assistant reply for an authenticated chat message.
type ChatResponder interface {
	Respond(ctx context.Context, principal auth.Principal, message string) (string, error)
}

// ChatResponderFunc adapts a function to ChatResponder.
type ChatResponderFunc func(ctx context.Context, principal auth.Principal, message string) (string, error)

// Respond calls f.
func (f ChatResponderFunc) Respond(ctx context.Context, principal auth.Principal, message string) (string, error) {
	return f(ctx, principal, message)
}

// Message is a single entry in a household's web chat thread.
type Message struct {
	ID          string    `json:"id"`
	HouseholdID string    `json:"household_id"`
	MemberID    string    `json:"member_id,omitempty"`
	Role        string    `json:"role"`
	Content     string    `json:"content"`
	CreatedAt   time.Time `json:"created_at"`
}

// Config configures a web Server.
type Config struct {
	// Auth provides magic-link and session verification. Required.
	Auth *auth.Service
	// Households provides household registration and member management.
	Households *household.Service
	// Recipes provides household-scoped recipe book CRUD.
	Recipes *recipe.Service
	// RecipeHTTPClient overrides the HTTP client used by POST /api/recipes/import. When nil,
	// recipe.ImportFromURL uses its default bounded client.
	RecipeHTTPClient *http.Client
	// Database stores each household's web chat history. When nil, the chat endpoints return 503.
	Database *sql.DB
	// ProviderConfigs stores per-household model provider settings and the optional deployment default.
	ProviderConfigs *llm.ProviderConfigs
	// ProviderHTTPClient overrides the HTTP client used by POST /api/provider/test. When nil,
	// llm.TestConnection uses its default bounded client.
	ProviderHTTPClient *http.Client
	// MagicLinkSender delivers generated magic-link URLs. When nil, links are logged.
	MagicLinkSender MagicLinkSender
	// Responder generates assistant replies to chat messages. When nil, a default shell responder is used.
	Responder ChatResponder
	// BaseURL is the public origin used to construct magic-link verification URLs (e.g. "https://app.example.com").
	// When empty, it is derived from the incoming request.
	BaseURL string
	// SecureCookies forces the Secure attribute on session cookies even over plain HTTP.
	SecureCookies bool
}

// Server handles HTTP requests for the web chat UI and magic-link authentication.
type Server struct {
	auth               *auth.Service
	households         *household.Service
	recipes            *recipe.Service
	recipeHTTPClient   *http.Client
	database           *sql.DB
	providerConfigs    *llm.ProviderConfigs
	providerHTTPClient *http.Client
	magicLinkSender    MagicLinkSender
	responder          ChatResponder
	baseURL            string
	secureCookies      bool
	mux                *http.ServeMux
}

// NewServer creates a Server configured with cfg.
func NewServer(cfg Config) *Server {
	responder := cfg.Responder
	if responder == nil {
		responder = ChatResponderFunc(func(_ context.Context, _ auth.Principal, message string) (string, error) {
			return "Received: " + message, nil
		})
	}

	s := &Server{
		auth:               cfg.Auth,
		households:         cfg.Households,
		recipes:            cfg.Recipes,
		recipeHTTPClient:   cfg.RecipeHTTPClient,
		database:           cfg.Database,
		providerConfigs:    cfg.ProviderConfigs,
		providerHTTPClient: cfg.ProviderHTTPClient,
		magicLinkSender:    cfg.MagicLinkSender,
		responder:          responder,
		baseURL:            strings.TrimRight(cfg.BaseURL, "/"),
		secureCookies:      cfg.SecureCookies,
		mux:                http.NewServeMux(),
	}
	s.routes()
	return s
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

// errNoChatStore is returned when the Server has no Database to store chat history in.
var errNoChatStore = errors.New("web: chat history storage is not configured")

type interactiveChatKey struct{}

// IsInteractiveChat reports whether ctx belongs to an interactive POST /api/chat request, so
// out-of-band DraftPlanCreated subscribers can avoid duplicating the assistant reply that
// handleChat already stores.
func IsInteractiveChat(ctx context.Context) bool {
	v, _ := ctx.Value(interactiveChatKey{}).(bool)
	return v
}

func withInteractiveChat(ctx context.Context) context.Context {
	return context.WithValue(ctx, interactiveChatKey{}, true)
}

// PostAssistantMessage appends an assistant message to householdID's web chat thread, such as a
// newly generated weekly draft plan.
func (s *Server) PostAssistantMessage(ctx context.Context, householdID, content string) error {
	return s.storeMessages(ctx, Message{
		ID:          uuid.NewString(),
		HouseholdID: householdID,
		Role:        "assistant",
		Content:     content,
		CreatedAt:   time.Now().UTC(),
	})
}

// storeMessages appends msgs to their households' chat threads in one transaction, so a user
// message is never stored without its reply.
func (s *Server) storeMessages(ctx context.Context, msgs ...Message) error {
	if s.database == nil {
		return errNoChatStore
	}
	tx, err := s.database.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, m := range msgs {
		var memberID any
		if m.MemberID != "" {
			memberID = m.MemberID
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO web_chat_message (id, household_id, member_id, role, content, created_at)
			VALUES (?, ?, ?, ?, ?, ?)
		`, m.ID, m.HouseholdID, memberID, m.Role, m.Content, m.CreatedAt.UTC().Format(time.RFC3339Nano)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// listMessages returns householdID's chat thread in the order it was written.
func (s *Server) listMessages(ctx context.Context, householdID string) ([]Message, error) {
	rows, err := s.database.QueryContext(ctx, `
		SELECT id, household_id, coalesce(member_id, ''), role, content, created_at
		FROM web_chat_message WHERE household_id = ? ORDER BY rowid
	`, householdID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []Message{}
	for rows.Next() {
		var (
			m         Message
			createdAt string
		)
		if err := rows.Scan(&m.ID, &m.HouseholdID, &m.MemberID, &m.Role, &m.Content, &createdAt); err != nil {
			return nil, err
		}
		if m.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
			return nil, fmt.Errorf("parse message %s created_at: %w", m.ID, err)
		}
		result = append(result, m)
	}
	return result, rows.Err()
}

func (s *Server) routes() {
	staticFS, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err)
	}

	s.mux.HandleFunc("GET /{$}", s.handleIndex)
	s.mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(staticFS)))

	s.mux.HandleFunc("POST /auth/register", s.handleRegister)
	s.mux.HandleFunc("POST /auth/magic-link", s.handleMagicLinkRequest)
	s.mux.HandleFunc("GET /auth/verify", s.handleMagicLinkVerify)
	s.mux.HandleFunc("POST /auth/logout", s.handleLogout)

	s.mux.HandleFunc("GET /api/messages", s.handleListMessages)
	s.mux.HandleFunc("POST /api/chat", s.handleChat)
	s.mux.HandleFunc("GET /api/members", s.handleListMembers)
	s.mux.HandleFunc("POST /api/members", s.handleAddMember)
	s.mux.HandleFunc("GET /api/preferences", s.handleListPreferences)
	s.mux.HandleFunc("POST /api/preferences", s.handleAddPreference)
	s.mux.HandleFunc("DELETE /api/preferences/{id}", s.handleDeletePreference)
	s.mux.HandleFunc("GET /api/staples", s.handleListStaples)
	s.mux.HandleFunc("POST /api/staples", s.handleAddStaple)
	s.mux.HandleFunc("DELETE /api/staples/{id}", s.handleDeleteStaple)
	s.mux.HandleFunc("GET /api/recipes", s.handleListRecipes)
	s.mux.HandleFunc("POST /api/recipes", s.handleCreateRecipe)
	s.mux.HandleFunc("POST /api/recipes/import", s.handleImportRecipe)
	s.mux.HandleFunc("DELETE /api/recipes/{id}", s.handleDeleteRecipe)
	s.mux.HandleFunc("GET /api/provider", s.handleGetProvider)
	s.mux.HandleFunc("PUT /api/provider", s.handlePutProvider)
	s.mux.HandleFunc("DELETE /api/provider", s.handleDeleteProvider)
	s.mux.HandleFunc("POST /api/provider/test", s.handleTestProvider)
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	data, err := staticFiles.ReadFile("static/index.html")
	if err != nil {
		http.Error(w, "failed to load page", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

const registerGenericMessage = "If your details are valid, a sign-in link has been sent."

type registerRequest struct {
	HouseholdName string `json:"household_name"`
	MemberName    string `json:"member_name"`
	Email         string `json:"email"`
	Timezone      string `json:"timezone"`
}

type memberResponse struct {
	ID          string `json:"id"`
	HouseholdID string `json:"household_id"`
	Name        string `json:"name"`
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if s.households == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "household registration is unavailable")
		return
	}

	req, err := readRegisterRequest(w, r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	householdName := strings.TrimSpace(req.HouseholdName)
	if householdName == "" {
		writeJSONError(w, http.StatusBadRequest, "household name is required")
		return
	}
	memberName := strings.TrimSpace(req.MemberName)
	if memberName == "" {
		writeJSONError(w, http.StatusBadRequest, "member name is required")
		return
	}
	timezone := strings.TrimSpace(req.Timezone)
	if timezone == "" {
		writeJSONError(w, http.StatusBadRequest, "timezone is required")
		return
	}
	if _, err := time.LoadLocation(timezone); err != nil {
		writeJSONError(w, http.StatusBadRequest, "valid IANA timezone is required")
		return
	}
	email, err := auth.NormalizeEmail(req.Email)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "valid email is required")
		return
	}

	hh, err := s.households.CreateHousehold(r.Context(), householdName, timezone, memberName)
	if err != nil {
		if errors.Is(err, household.ErrInvalidInput) {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "could not create household")
		return
	}

	if err := s.auth.LinkEmail(r.Context(), hh.ID, hh.CreatorID, email); err != nil {
		if delErr := s.households.DeleteHousehold(r.Context(), hh.ID); delErr != nil {
			log.Printf("web: cleanup household %s after link failure: %v", hh.ID, delErr)
		}
		switch {
		case errors.Is(err, auth.ErrEmailAlreadyLinked):
			// Do not reveal whether an email address is already linked.
			writeJSON(w, http.StatusOK, map[string]string{
				"status":  "ok",
				"message": registerGenericMessage,
			})
		case errors.Is(err, auth.ErrInvalidInput):
			writeJSONError(w, http.StatusBadRequest, "valid email is required")
		default:
			writeJSONError(w, http.StatusInternalServerError, "could not link email")
		}
		return
	}

	token, err := s.auth.RequestMagicLink(r.Context(), email)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not create magic link")
		return
	}

	if err := s.deliverMagicLink(r, email, token); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not deliver magic link")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"message": registerGenericMessage,
	})
}

func (s *Server) handleMagicLinkRequest(w http.ResponseWriter, r *http.Request) {
	email, err := readEmailField(w, r)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	token, err := s.auth.RequestMagicLink(r.Context(), email)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrInvalidInput):
			writeJSONError(w, http.StatusBadRequest, "valid email is required")
		case errors.Is(err, auth.ErrIdentityNotFound):
			// Do not reveal whether an email address is linked to a household.
			writeJSON(w, http.StatusOK, map[string]string{
				"status":  "ok",
				"message": "If that email is linked to a household, a sign-in link has been sent.",
			})
		default:
			writeJSONError(w, http.StatusInternalServerError, "could not create magic link")
		}
		return
	}

	if err := s.deliverMagicLink(r, email, token); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not deliver magic link")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"message": "If that email is linked to a household, a sign-in link has been sent.",
	})
}

func (s *Server) deliverMagicLink(r *http.Request, email, token string) error {
	verifyURL := s.buildVerifyURL(r, token)
	if s.magicLinkSender != nil {
		return s.magicLinkSender.SendMagicLink(r.Context(), email, verifyURL)
	}
	log.Printf("web: magic link for %s: %s", email, verifyURL)
	return nil
}

func (s *Server) handleMagicLinkVerify(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	session, err := s.auth.VerifyMagicLink(r.Context(), token)
	if err != nil {
		if errors.Is(err, auth.ErrInvalidMagicLink) {
			writeJSONError(w, http.StatusUnauthorized, "invalid or expired magic link")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "could not verify magic link")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    session.Token,
		Path:     "/",
		Expires:  session.ExpiresAt,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isSecureRequest(r),
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(SessionCookieName); err == nil && cookie.Value != "" {
		if err := s.auth.RevokeSession(r.Context(), cookie.Value); err != nil {
			log.Printf("web: revoke session: %v", err)
		}
	}

	http.SetCookie(w, &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.isSecureRequest(r),
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleListMessages(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}

	if s.database == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat history is unavailable")
		return
	}
	result, err := s.listMessages(r.Context(), principal.HouseholdID)
	if err != nil {
		log.Printf("web: list messages: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "could not load chat history")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"messages": result,
	})
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}

	if s.database == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "chat is unavailable")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	content := strings.TrimSpace(req.Message)
	if content == "" {
		writeJSONError(w, http.StatusBadRequest, "message is required")
		return
	}

	chatCtx := withInteractiveChat(r.Context())
	if stream, ok := newChatEventStream(w, r); ok {
		ctx := llm.WithProgress(chatCtx, stream.progress)
		replyText, err := s.responder.Respond(ctx, principal, content)
		if err != nil {
			stream.send("error", map[string]string{"error": "could not generate reply"})
			return
		}
		body, err := s.storeExchange(r.Context(), principal, content, replyText)
		if err != nil {
			log.Printf("web: store chat messages: %v", err)
			stream.send("error", map[string]string{"error": "could not save chat message"})
			return
		}
		stream.send("reply", body)
		return
	}

	replyText, err := s.responder.Respond(chatCtx, principal, content)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not generate reply")
		return
	}
	body, err := s.storeExchange(r.Context(), principal, content, replyText)
	if err != nil {
		log.Printf("web: store chat messages: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "could not save chat message")
		return
	}
	writeJSON(w, http.StatusOK, body)
}

// storeExchange saves a user message and its assistant reply to the principal's household thread
// and returns the /api/chat response body for them.
func (s *Server) storeExchange(ctx context.Context, principal auth.Principal, content, replyText string) (map[string]any, error) {
	now := time.Now().UTC()
	userMsg := Message{
		ID:          uuid.NewString(),
		HouseholdID: principal.HouseholdID,
		MemberID:    principal.MemberID,
		Role:        "user",
		Content:     content,
		CreatedAt:   now,
	}
	assistantMsg := Message{
		ID:          uuid.NewString(),
		HouseholdID: principal.HouseholdID,
		Role:        "assistant",
		Content:     replyText,
		CreatedAt:   time.Now().UTC(),
	}

	if err := s.storeMessages(ctx, userMsg, assistantMsg); err != nil {
		return nil, err
	}
	return map[string]any{
		"message": userMsg,
		"reply":   assistantMsg,
	}, nil
}

// chatEventStream sends a POST /api/chat reply as Server-Sent Events to a client that asked for
// text/event-stream: "progress" events with {"tokens": n} while the model streams its reply, then
// one "reply" event with the same body a JSON client gets, or one "error" event.
type chatEventStream struct {
	mu      sync.Mutex
	w       http.ResponseWriter
	flusher http.Flusher
}

// newChatEventStream starts an event stream on w when r accepts text/event-stream and w can
// flush. Otherwise it reports false and the caller answers with JSON.
func newChatEventStream(w http.ResponseWriter, r *http.Request) (*chatEventStream, bool) {
	if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		return nil, false
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, false
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	return &chatEventStream{w: w, flusher: flusher}, true
}

func (e *chatEventStream) progress(tokens int) {
	e.send("progress", map[string]int{"tokens": tokens})
}

func (e *chatEventStream) send(event string, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	_, _ = fmt.Fprintf(e.w, "event: %s\ndata: %s\n\n", event, data)
	e.flusher.Flush()
}

func (s *Server) handleListMembers(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if s.households == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "member management is unavailable")
		return
	}

	members, err := s.households.ListMembers(r.Context(), principal.HouseholdID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not list members")
		return
	}

	result := make([]memberResponse, 0, len(members))
	for _, m := range members {
		result = append(result, memberResponse{
			ID:          m.ID,
			HouseholdID: m.HouseholdID,
			Name:        m.Name,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"members": result,
	})
}

func (s *Server) handleAddMember(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if s.households == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "member management is unavailable")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeJSONError(w, http.StatusBadRequest, "member name is required")
		return
	}
	email, err := auth.NormalizeEmail(req.Email)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "valid email is required")
		return
	}

	member, err := s.households.AddMember(r.Context(), principal.HouseholdID, name)
	if err != nil {
		if errors.Is(err, household.ErrInvalidInput) {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "could not add member")
		return
	}

	if err := s.auth.LinkEmail(r.Context(), principal.HouseholdID, member.ID, email); err != nil {
		if rmErr := s.households.RemoveMember(r.Context(), principal.HouseholdID, member.ID); rmErr != nil {
			log.Printf("web: cleanup member %s after link failure: %v", member.ID, rmErr)
		}
		switch {
		case errors.Is(err, auth.ErrEmailAlreadyLinked):
			writeJSONError(w, http.StatusConflict, "email is already linked to a member")
		case errors.Is(err, auth.ErrInvalidInput):
			writeJSONError(w, http.StatusBadRequest, "valid email is required")
		default:
			writeJSONError(w, http.StatusInternalServerError, "could not link email")
		}
		return
	}

	token, err := s.auth.RequestMagicLink(r.Context(), email)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not create magic link")
		return
	}

	if err := s.deliverMagicLink(r, email, token); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not deliver magic link")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"member": memberResponse{
			ID:          member.ID,
			HouseholdID: member.HouseholdID,
			Name:        member.Name,
		},
		"message": "Member invited and sign-in link sent.",
	})
}

type providerPresetResponse struct {
	Name    string `json:"name"`
	Label   string `json:"label"`
	BaseURL string `json:"base_url"`
}

type providerResponse struct {
	Configured bool   `json:"configured"`
	Source     string `json:"source"`
	Provider   string `json:"provider,omitempty"`
	BaseURL    string `json:"base_url,omitempty"`
	Model      string `json:"model,omitempty"`
	APIKeyRef  string `json:"api_key_ref,omitempty"`
	// TimeoutSeconds is the per-call timeout; 0 means the default.
	TimeoutSeconds int                      `json:"timeout_seconds,omitempty"`
	Presets        []providerPresetResponse `json:"presets"`
}

var builtInProviderPresets = []providerPresetResponse{
	{Name: llm.OpenAIPreset.Name, Label: "OpenAI", BaseURL: llm.OpenAIPreset.BaseURL},
	{Name: llm.OpenRouterPreset.Name, Label: "OpenRouter", BaseURL: llm.OpenRouterPreset.BaseURL},
	{Name: llm.AnthropicPreset.Name, Label: "Anthropic", BaseURL: llm.AnthropicPreset.BaseURL},
	{Name: "custom", Label: "Custom (OpenAI-compatible)", BaseURL: ""},
}

func effectiveProviderName(cfg llm.ProviderConfig) string {
	if cfg.Provider != "" {
		return cfg.Provider
	}
	switch cfg.BaseURL {
	case llm.OpenAIPreset.BaseURL:
		return llm.OpenAIPreset.Name
	case llm.OpenRouterPreset.BaseURL:
		return llm.OpenRouterPreset.Name
	case llm.AnthropicPreset.BaseURL:
		return llm.AnthropicPreset.Name
	default:
		return "custom"
	}
}

func providerStatusResponse(cfg llm.ProviderConfig, source llm.ProviderSource) providerResponse {
	resp := providerResponse{
		Source:  string(source),
		Presets: builtInProviderPresets,
	}
	switch source {
	case llm.ProviderSourceHousehold:
		resp.Configured = true
		resp.Provider = effectiveProviderName(cfg)
		resp.BaseURL = cfg.BaseURL
		resp.Model = cfg.Model
		resp.APIKeyRef = string(cfg.APIKey)
		resp.TimeoutSeconds = cfg.TimeoutSeconds
	case llm.ProviderSourceDeployment:
		resp.Configured = true
		resp.Provider = effectiveProviderName(cfg)
		resp.BaseURL = cfg.BaseURL
		resp.Model = cfg.Model
		resp.TimeoutSeconds = cfg.TimeoutSeconds
		// Never expose deployment api_key_ref (operator env var name or file path) to household members.
	}
	return resp
}

func (s *Server) handleGetProvider(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if s.providerConfigs == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "model provider configuration is unavailable")
		return
	}

	cfg, source, err := s.providerConfigs.LookupForHousehold(r.Context(), principal.HouseholdID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not load model provider")
		return
	}

	writeJSON(w, http.StatusOK, providerStatusResponse(cfg, source))
}

type providerConfigRequest struct {
	Provider  string `json:"provider"`
	BaseURL   string `json:"base_url"`
	Model     string `json:"model"`
	APIKeyRef string `json:"api_key_ref"`
	// TimeoutSeconds is the per-call timeout; 0 or omitted means the default.
	TimeoutSeconds int `json:"timeout_seconds"`
}

func normalizeProviderInput(req providerConfigRequest) llm.ProviderConfig {
	provider := strings.ToLower(strings.TrimSpace(req.Provider))
	baseURL := strings.TrimSpace(req.BaseURL)
	model := strings.TrimSpace(req.Model)
	apiKeyRef := strings.TrimSpace(req.APIKeyRef)

	if preset, ok := llm.Preset(provider); ok {
		provider = preset.Name
		if baseURL == "" {
			baseURL = preset.BaseURL
		}
	} else if provider == "" {
		provider = "custom"
	}

	return llm.ProviderConfig{
		Provider:       provider,
		BaseURL:        baseURL,
		Model:          model,
		APIKey:         llm.SecretRef(apiKeyRef),
		TimeoutSeconds: req.TimeoutSeconds,
	}
}

func (s *Server) handlePutProvider(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if s.providerConfigs == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "model provider configuration is unavailable")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req providerConfigRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	cfg := normalizeProviderInput(req)
	if err := cfg.Validate(); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := s.providerConfigs.Save(r.Context(), principal.HouseholdID, cfg); err != nil {
		if errors.Is(err, llm.ErrInvalidProviderConfig) {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "could not save model provider")
		return
	}

	writeJSON(w, http.StatusOK, providerStatusResponse(cfg, llm.ProviderSourceHousehold))
}

type providerTestResponse struct {
	OK        bool   `json:"ok"`
	Provider  string `json:"provider,omitempty"`
	Model     string `json:"model,omitempty"`
	LatencyMS int64  `json:"latency_ms"`
	Category  string `json:"category,omitempty"`
	Error     string `json:"error,omitempty"`
}

func (s *Server) handleTestProvider(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if s.providerConfigs == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "model provider configuration is unavailable")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req providerConfigRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	hasFormValues := strings.TrimSpace(req.Provider) != "" ||
		strings.TrimSpace(req.BaseURL) != "" ||
		strings.TrimSpace(req.Model) != "" ||
		strings.TrimSpace(req.APIKeyRef) != ""

	var cfg llm.ProviderConfig
	var source llm.ProviderSource
	if hasFormValues {
		cfg = normalizeProviderInput(req)
	} else {
		var err error
		cfg, source, err = s.providerConfigs.LookupForHousehold(r.Context(), principal.HouseholdID)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "could not load model provider")
			return
		}
		if source == llm.ProviderSourceNone {
			writeJSON(w, http.StatusOK, providerTestResponse{
				OK:       false,
				Category: "not_configured",
				Error:    "No model provider is configured.",
			})
			return
		}
	}

	result, err := llm.TestConnection(r.Context(), cfg, s.providerHTTPClient)
	if err != nil {
		category := string(llm.ConnectionErrProviderError)
		message := err.Error()
		var connErr *llm.ConnectionError
		if errors.As(err, &connErr) {
			category = string(connErr.Category)
			message = connErr.Error()
			// Never expose the operator's deployment api_key_ref (env var name or file path)
			// when secret resolution fails for a deployment-default provider.
			if source == llm.ProviderSourceDeployment && connErr.Category == llm.ConnectionErrSecretUnavailable {
				message = "The deployment's API key secret is unavailable."
			}
		}
		writeJSON(w, http.StatusOK, providerTestResponse{
			OK:        false,
			Category:  category,
			Error:     message,
			LatencyMS: result.Latency.Milliseconds(),
		})
		return
	}

	model := result.Model
	if model == "" {
		model = cfg.Model
	}
	writeJSON(w, http.StatusOK, providerTestResponse{
		OK:        true,
		Provider:  effectiveProviderName(cfg),
		Model:     model,
		LatencyMS: result.Latency.Milliseconds(),
	})
}

func (s *Server) handleDeleteProvider(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if s.providerConfigs == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "model provider configuration is unavailable")
		return
	}

	if err := s.providerConfigs.Delete(r.Context(), principal.HouseholdID); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not delete model provider")
		return
	}

	cfg, source, err := s.providerConfigs.LookupForHousehold(r.Context(), principal.HouseholdID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not load model provider")
		return
	}

	writeJSON(w, http.StatusOK, providerStatusResponse(cfg, source))
}

type preferenceResponse struct {
	ID          string `json:"id"`
	HouseholdID string `json:"household_id"`
	MemberID    string `json:"member_id,omitempty"`
	MemberName  string `json:"member_name,omitempty"`
	Kind        string `json:"kind"`
	Category    string `json:"category"`
	Value       string `json:"value"`
	Strength    *int   `json:"strength,omitempty"`
}

type stapleResponse struct {
	ID          string `json:"id"`
	HouseholdID string `json:"household_id"`
	Name        string `json:"name"`
}

func toPreferenceResponse(p household.Preference, memberNames map[string]string) preferenceResponse {
	resp := preferenceResponse{
		ID:          p.ID,
		HouseholdID: p.HouseholdID,
		MemberID:    p.MemberID,
		Kind:        string(p.Kind),
		Category:    string(p.Category),
		Value:       p.Value,
	}
	if p.MemberID != "" {
		resp.MemberName = memberNames[p.MemberID]
	}
	if p.Strength.Valid {
		v := int(p.Strength.Int16)
		resp.Strength = &v
	}
	return resp
}

func (s *Server) handleListPreferences(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if s.households == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "preferences are unavailable")
		return
	}

	prefs, err := s.households.ListAllPreferences(r.Context(), principal.HouseholdID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not list preferences")
		return
	}
	members, err := s.households.ListMembers(r.Context(), principal.HouseholdID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not list household members")
		return
	}
	memberNames := make(map[string]string, len(members))
	for _, m := range members {
		memberNames[m.ID] = m.Name
	}

	result := make([]preferenceResponse, 0, len(prefs))
	for _, p := range prefs {
		result = append(result, toPreferenceResponse(p, memberNames))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"preferences": result,
	})
}

func (s *Server) handleAddPreference(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if s.households == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "preferences are unavailable")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req struct {
		MemberID string `json:"member_id"`
		Kind     string `json:"kind"`
		Category string `json:"category"`
		Value    string `json:"value"`
		Strength *int   `json:"strength"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	kind := household.PreferenceKind(strings.ToLower(strings.TrimSpace(req.Kind)))
	category := household.PreferenceCategory(strings.ToLower(strings.TrimSpace(req.Category)))
	value := strings.TrimSpace(req.Value)
	memberID := strings.TrimSpace(req.MemberID)

	var strength sql.NullInt16
	if kind == household.Soft {
		if req.Strength == nil {
			writeJSONError(w, http.StatusBadRequest, "soft preferences require a strength between 1 and 5")
			return
		}
		if *req.Strength < 1 || *req.Strength > 5 {
			writeJSONError(w, http.StatusBadRequest, "strength must be between 1 and 5")
			return
		}
		strength = sql.NullInt16{Int16: int16(*req.Strength), Valid: true}
	} else if req.Strength != nil {
		writeJSONError(w, http.StatusBadRequest, "hard constraints cannot have a strength")
		return
	}

	pref, err := s.households.AddPreference(r.Context(), principal.HouseholdID, memberID, strength, value, category, kind)
	if err != nil {
		switch {
		case errors.Is(err, household.ErrInvalidInput):
			writeJSONError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, household.ErrMemberNotFound):
			writeJSONError(w, http.StatusBadRequest, "member does not belong to this household")
		default:
			writeJSONError(w, http.StatusInternalServerError, "could not save preference")
		}
		return
	}

	memberNames := map[string]string{}
	if pref.MemberID != "" {
		if members, err := s.households.ListMembers(r.Context(), principal.HouseholdID); err == nil {
			for _, m := range members {
				memberNames[m.ID] = m.Name
			}
		}
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"preference": toPreferenceResponse(pref, memberNames),
	})
}

func (s *Server) handleDeletePreference(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if s.households == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "preferences are unavailable")
		return
	}

	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "preference ID is required")
		return
	}
	if err := s.households.RemoveHouseholdPreference(r.Context(), principal.HouseholdID, id); err != nil {
		if errors.Is(err, household.ErrPreferenceNotFound) {
			writeJSONError(w, http.StatusNotFound, "preference not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "could not remove preference")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleListStaples(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if s.households == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "staples are unavailable")
		return
	}

	staples, err := s.households.ListStaples(r.Context(), principal.HouseholdID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not list staples")
		return
	}
	result := make([]stapleResponse, 0, len(staples))
	for _, st := range staples {
		result = append(result, stapleResponse{
			ID:          st.ID,
			HouseholdID: st.HouseholdID,
			Name:        st.Name,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"staples": result,
	})
}

func (s *Server) handleAddStaple(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if s.households == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "staples are unavailable")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	staple, err := s.households.AddStaple(r.Context(), principal.HouseholdID, req.Name)
	if err != nil {
		if errors.Is(err, household.ErrInvalidInput) {
			writeJSONError(w, http.StatusBadRequest, "staple name is required")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "could not save staple")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"staple": stapleResponse{
			ID:          staple.ID,
			HouseholdID: staple.HouseholdID,
			Name:        staple.Name,
		},
	})
}

func (s *Server) handleDeleteStaple(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if s.households == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "staples are unavailable")
		return
	}

	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "staple ID is required")
		return
	}
	if err := s.households.RemoveStaple(r.Context(), principal.HouseholdID, id); err != nil {
		if errors.Is(err, household.ErrStapleNotFound) {
			writeJSONError(w, http.StatusNotFound, "staple not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "could not remove staple")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type recipeIngredientPayload struct {
	Name     string  `json:"name"`
	Quantity float64 `json:"quantity"`
	Unit     string  `json:"unit,omitempty"`
}

type recipeSourceResponse struct {
	Type        string `json:"type"`
	SourceURL   string `json:"source_url,omitempty"`
	Author      string `json:"author,omitempty"`
	Model       string `json:"model,omitempty"`
	GeneratedAt string `json:"generated_at,omitempty"`
}

type recipeResponse struct {
	ID           string                    `json:"id"`
	HouseholdID  string                    `json:"household_id"`
	Title        string                    `json:"title"`
	Description  string                    `json:"description,omitempty"`
	Portions     int                       `json:"portions"`
	Ingredients  []recipeIngredientPayload `json:"ingredients"`
	Instructions []string                  `json:"instructions"`
	Satisfies    []string                  `json:"satisfies,omitempty"`
	Conflicts    []string                  `json:"conflicts,omitempty"`
	Source       recipeSourceResponse      `json:"source"`
}

func toRecipeResponse(r recipe.Recipe) recipeResponse {
	ingredients := make([]recipeIngredientPayload, len(r.Ingredients))
	for i, ing := range r.Ingredients {
		ingredients[i] = recipeIngredientPayload{
			Name:     ing.Name,
			Quantity: ing.Quantity,
			Unit:     ing.Unit,
		}
	}
	return recipeResponse{
		ID:           r.ID,
		HouseholdID:  r.HouseholdID,
		Title:        r.Title,
		Description:  r.Description,
		Portions:     r.Portions,
		Ingredients:  ingredients,
		Instructions: r.Instructions,
		Satisfies:    r.Satisfies,
		Conflicts:    r.Conflicts,
		Source: recipeSourceResponse{
			Type:        string(r.Source.Type),
			SourceURL:   r.Source.SourceURL,
			Author:      r.Source.Author,
			Model:       r.Source.Model,
			GeneratedAt: r.Source.GeneratedAt,
		},
	}
}

func (s *Server) handleListRecipes(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if s.recipes == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "recipe book is unavailable")
		return
	}

	stored, err := s.recipes.List(r.Context(), principal.HouseholdID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "could not list recipes")
		return
	}
	result := make([]recipeResponse, 0, len(stored))
	for _, rec := range stored {
		result = append(result, toRecipeResponse(rec))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"recipes": result,
	})
}

func (s *Server) handleCreateRecipe(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if s.recipes == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "recipe book is unavailable")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req struct {
		Title            string                    `json:"title"`
		Description      string                    `json:"description"`
		Portions         int                       `json:"portions"`
		Ingredients      []recipeIngredientPayload `json:"ingredients"`
		IngredientsText  string                    `json:"ingredients_text"`
		Instructions     []string                  `json:"instructions"`
		InstructionsText string                    `json:"instructions_text"`
		Satisfies        []string                  `json:"satisfies"`
		Conflicts        []string                  `json:"conflicts"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	ingredients := make([]recipe.Ingredient, 0, len(req.Ingredients))
	for _, ing := range req.Ingredients {
		ingredients = append(ingredients, recipe.Ingredient{
			Name:     ing.Name,
			Quantity: ing.Quantity,
			Unit:     ing.Unit,
		})
	}
	if len(ingredients) == 0 && strings.TrimSpace(req.IngredientsText) != "" {
		for _, line := range strings.Split(req.IngredientsText, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			ingredients = append(ingredients, recipe.ParseIngredientLine(trimmed))
		}
	}

	instructions := req.Instructions
	if len(instructions) == 0 && strings.TrimSpace(req.InstructionsText) != "" {
		for _, line := range strings.Split(req.InstructionsText, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			instructions = append(instructions, trimmed)
		}
	}

	portions := req.Portions
	if portions == 0 {
		portions = 2
	}

	stored, err := s.recipes.Create(r.Context(), principal.HouseholdID, recipe.Recipe{
		Title:        req.Title,
		Description:  req.Description,
		Portions:     portions,
		Ingredients:  ingredients,
		Instructions: instructions,
		Satisfies:    filterNonEmptyStrings(req.Satisfies),
		Conflicts:    filterNonEmptyStrings(req.Conflicts),
		Source:       recipe.Source{Type: recipe.Manual},
	})
	if err != nil {
		if errors.Is(err, recipe.ErrInvalidInput) {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "could not save recipe")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"recipe": toRecipeResponse(stored),
	})
}

func (s *Server) handleImportRecipe(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if s.recipes == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "recipe book is unavailable")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req struct {
		URL string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	imported, err := recipe.ImportFromURL(r.Context(), req.URL, s.recipeHTTPClient)
	if err != nil {
		var statusErr *recipe.ImportStatusError
		switch {
		case errors.Is(err, recipe.ErrInvalidInput):
			writeJSONError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, recipe.ErrImportBlocked):
			log.Printf("web: blocked recipe import for %q: %v", req.URL, err)
			writeJSONError(w, http.StatusBadRequest, "that URL cannot be imported")
		case errors.Is(err, recipe.ErrNoRecipeMetadata):
			writeJSONError(w, http.StatusUnprocessableEntity, "no Schema.org Recipe metadata was found on that page; you can add it manually instead")
		case errors.As(err, &statusErr):
			log.Printf("web: recipe import upstream status for %q: %v", req.URL, err)
			writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("could not import recipe: site returned HTTP %d", statusErr.StatusCode))
		case errors.Is(err, recipe.ErrImportFailed):
			log.Printf("web: recipe import failed for %q: %v", req.URL, err)
			writeJSONError(w, http.StatusBadGateway, "could not fetch recipe from that URL")
		default:
			log.Printf("web: recipe import unexpected error for %q: %v", req.URL, err)
			writeJSONError(w, http.StatusInternalServerError, "could not import recipe")
		}
		return
	}

	stored, err := s.recipes.Create(r.Context(), principal.HouseholdID, imported)
	if err != nil {
		if errors.Is(err, recipe.ErrInvalidInput) {
			writeJSONError(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "could not save imported recipe")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"recipe": toRecipeResponse(stored),
	})
}

func (s *Server) handleDeleteRecipe(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	if s.recipes == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "recipe book is unavailable")
		return
	}

	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSONError(w, http.StatusBadRequest, "recipe ID is required")
		return
	}
	if err := s.recipes.Delete(r.Context(), principal.HouseholdID, id); err != nil {
		if errors.Is(err, recipe.ErrNotFound) {
			writeJSONError(w, http.StatusNotFound, "recipe not found")
			return
		}
		writeJSONError(w, http.StatusInternalServerError, "could not delete recipe")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func filterNonEmptyStrings(values []string) []string {
	var out []string
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	cookie, err := r.Cookie(SessionCookieName)
	if err != nil || cookie.Value == "" {
		writeJSONError(w, http.StatusUnauthorized, "authentication required")
		return auth.Principal{}, false
	}

	principal, err := s.auth.ResolveSession(r.Context(), cookie.Value)
	if err != nil {
		if errors.Is(err, auth.ErrInvalidSession) {
			writeJSONError(w, http.StatusUnauthorized, "invalid or expired session")
			return auth.Principal{}, false
		}
		writeJSONError(w, http.StatusInternalServerError, "could not resolve session")
		return auth.Principal{}, false
	}

	return principal, true
}

func (s *Server) buildVerifyURL(r *http.Request, token string) string {
	base := s.baseURL
	if base == "" {
		scheme := "http"
		if s.isSecureRequest(r) {
			scheme = "https"
		}
		base = scheme + "://" + r.Host
	}
	return base + "/auth/verify?token=" + url.QueryEscape(token)
}

func (s *Server) isSecureRequest(r *http.Request) bool {
	if s.secureCookies || r.TLS != nil {
		return true
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func readRegisterRequest(w http.ResponseWriter, r *http.Request) (registerRequest, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
		if err := r.ParseForm(); err != nil {
			return registerRequest{}, err
		}
		return registerRequest{
			HouseholdName: r.FormValue("household_name"),
			MemberName:    r.FormValue("member_name"),
			Email:         r.FormValue("email"),
			Timezone:      r.FormValue("timezone"),
		}, nil
	}
	var payload registerRequest
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		return registerRequest{}, err
	}
	return payload, nil
}

func readEmailField(w http.ResponseWriter, r *http.Request) (string, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	ct := r.Header.Get("Content-Type")
	if strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
		if err := r.ParseForm(); err != nil {
			return "", err
		}
		return r.FormValue("email"), nil
	}
	var payload struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		return "", err
	}
	return payload.Email, nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
