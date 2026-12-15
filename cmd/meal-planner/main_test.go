package main

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	mealdb "github.com/griffdawg123/meal-planner/db"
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
