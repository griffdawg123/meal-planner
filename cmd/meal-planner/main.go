package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/griffdawg123/meal-planner/app"
	"github.com/griffdawg123/meal-planner/auth"
	mealdb "github.com/griffdawg123/meal-planner/db"
	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/llm"
	"github.com/griffdawg123/meal-planner/recipe"
	"github.com/griffdawg123/meal-planner/telegram"
	"github.com/griffdawg123/meal-planner/web"
	_ "modernc.org/sqlite"
)

// pollTimeout is how long each Telegram long poll waits for an update.
const pollTimeout = 50 * time.Second

const webShutdownTimeout = 5 * time.Second

func main() {
	databasePath := flag.String("db", "meal-planner.db", "path to the SQLite database file")
	webAddr := flag.String("web-addr", "", "optional address to serve the web chat UI (e.g. :8080; disabled when empty)")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	database, err := openDatabase(ctx, *databasePath)
	if err != nil {
		log.Fatalf("initialize database: %v", err)
	}
	defer database.Close()
	log.Printf("database ready: %s", *databasePath)

	token, tokenErr := telegram.BotTokenFromEnv()
	if tokenErr != nil && !errors.Is(tokenErr, telegram.ErrBotTokenMissing) {
		log.Fatalf("load telegram bot token: %v", tokenErr)
	}
	if errors.Is(tokenErr, telegram.ErrBotTokenMissing) {
		log.Printf("telegram bot not started: %v", tokenErr)
		if *webAddr == "" {
			return
		}
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	errCh := make(chan error, 2)

	if *webAddr != "" {
		magicLinkSender, err := loadMagicLinkSender()
		if err != nil {
			log.Fatalf("load smtp config: %v", err)
		}
		webServer, err := newWebServer(database, magicLinkSender)
		if err != nil {
			log.Fatalf("initialize web server: %v", err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := runWebServer(runCtx, *webAddr, webServer); err != nil && !errors.Is(err, context.Canceled) {
				errCh <- fmt.Errorf("run web server: %w", err)
				cancel()
			}
		}()
	}

	if tokenErr == nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := runBot(runCtx, token); err != nil && !errors.Is(err, context.Canceled) {
				errCh <- fmt.Errorf("run telegram bot: %w", err)
				cancel()
			}
		}()
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		log.Fatalf("%v", err)
	}
}

func loadMagicLinkSender() (web.MagicLinkSender, error) {
	cfg, err := web.SMTPConfigFromEnv()
	if errors.Is(err, web.ErrSMTPNotConfigured) {
		log.Printf("smtp not configured; magic-link sign-in URLs will be logged to stderr")
		return web.LoggingMagicLinkSender, nil
	}
	if err != nil {
		return nil, err
	}
	sender, err := web.NewSMTPMagicLinkSender(cfg)
	if err != nil {
		return nil, err
	}
	log.Printf("smtp magic-link delivery enabled: host=%s port=%d tls=%s from=%s", cfg.Host, cfg.Port, cfg.TLSMode, cfg.From)
	return sender, nil
}

func newWebServer(database *sql.DB, magicLinkSender web.MagicLinkSender) (*web.Server, error) {
	var deployment *llm.ProviderConfig
	cfg, err := llm.ProviderConfigFromEnv()
	if errors.Is(err, llm.ErrProviderNotConfigured) {
		log.Printf("no deployment LLM provider configured: %v", err)
	} else if err != nil {
		return nil, fmt.Errorf("load model provider config: %w", err)
	} else {
		deployment = &cfg
	}

	authentication := auth.NewService(database)
	households := household.NewService(database)
	recipes := recipe.NewService(database)
	providerConfigs := llm.NewProviderConfigs(database, deployment)
	events := &household.DraftPlanEvents{}
	planner := household.NewPlanner(households, events)

	confirmations := app.NewConfirmationWorkflow(households, recipes, nil).
		WithProviderConfigs(providerConfigs)
	responder := web.NewHouseholdResponder(database, households, planner, recipes).
		WithProviderConfigs(providerConfigs).
		WithPlanConfirmer(web.PlanConfirmerFunc(func(ctx context.Context, householdID, memberID string) (web.ConfirmedPlanResult, error) {
			plan, err := confirmations.Confirm(ctx, householdID, memberID)
			if err != nil {
				return web.ConfirmedPlanResult{}, err
			}
			dinners := make([]web.ConfirmedDinner, len(plan.Dinners))
			for i, d := range plan.Dinners {
				dinners[i] = web.ConfirmedDinner{
					Night:       d.Night,
					DinnerTitle: d.Dinner.Title,
					RecipeTitle: d.Recipe.Title,
					Portions:    d.Recipe.Portions,
					Generated:   d.Resolution == app.RecipeGenerated,
				}
			}
			return web.ConfirmedPlanResult{
				Week:         plan.Week,
				Dinners:      dinners,
				ShoppingList: plan.ShoppingList,
			}, nil
		}))
	server := web.NewServer(web.Config{
		Auth:            authentication,
		Households:      households,
		Recipes:         recipes,
		Database:        database,
		ProviderConfigs: providerConfigs,
		MagicLinkSender: magicLinkSender,
		Responder:       responder,
	})
	events.Subscribe(func(ctx context.Context, event household.DraftPlanCreated) error {
		if web.IsInteractiveChat(ctx) {
			return nil
		}
		return server.PostAssistantMessage(ctx, event.HouseholdID, web.FormatDraftPlan(event.Dinners))
	})
	return server, nil
}

func runWebServer(ctx context.Context, addr string, handler http.Handler) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("web chat UI listening on http://%s", ln.Addr().String())

	serveErr := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
		close(serveErr)
	}()

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), webShutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			return err
		}
		return <-serveErr
	}
}

// runBot connects to Telegram with token and answers health checks until ctx is done.
func runBot(ctx context.Context, token string) error {
	client := telegram.NewClient(telegram.DefaultAPIURL, token, &http.Client{Timeout: pollTimeout + 10*time.Second})
	bot, err := client.GetMe(ctx)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	if err := client.DeleteWebhook(ctx); err != nil {
		return fmt.Errorf("switch to long polling: %w", err)
	}
	log.Printf("telegram bot connected: @%s; send it /ping to check the connection", bot.Username)

	sender := &telegram.RetryingSender{Sender: client, MaxRetries: 3}
	poller := &telegram.Poller{
		Updates: client,
		Handler: telegram.Handlers{
			telegram.NewHealthCheck(sender, bot.Username),
		},
		Timeout:    pollTimeout,
		RetryDelay: 5 * time.Second,
	}
	return poller.Run(ctx)
}

func openDatabase(ctx context.Context, databasePath string) (*sql.DB, error) {
	absolutePath, err := filepath.Abs(databasePath)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}

	// Requests write from several pooled connections at once. The busy timeout makes a writer
	// wait for the lock instead of failing with SQLITE_BUSY, and immediate transactions take the
	// write lock at BEGIN, so a read-then-write transaction cannot deadlock on upgrading its lock.
	dsn := (&url.URL{
		Scheme:   "file",
		Path:     absolutePath,
		RawQuery: "_foreign_keys=on&_busy_timeout=5000&_txlock=immediate",
	}).String()
	database, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}

	if err := mealdb.ApplySchema(ctx, database); err != nil {
		_ = database.Close()
		return nil, fmt.Errorf("apply schema: %w", err)
	}

	return database, nil
}
