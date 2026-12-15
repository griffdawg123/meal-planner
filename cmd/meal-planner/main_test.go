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
