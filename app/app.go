// Package app composes the meal planner's services into one application.
package app

import (
	"database/sql"

	"github.com/griffdawg123/meal-planner/auth"
	"github.com/griffdawg123/meal-planner/household"
	"github.com/griffdawg123/meal-planner/llm"
	"github.com/griffdawg123/meal-planner/recipe"
	"github.com/griffdawg123/meal-planner/telegram"
)

// App is the composed application. Every draft Planner creates is delivered to the household's
// linked members through the Telegram sender.
type App struct {
	Households      *household.Service
	Auth            *auth.Service
	Recipes         *recipe.Service
	DraftPlanEvents *household.DraftPlanEvents
	Planner         *household.Planner
	// Commands applies changes Telegram users ask for, after permission and constraint checks.
	Commands      *telegram.Commands
	Confirmations *ConfirmationWorkflow
}

// New composes the application's services over database, sending Telegram messages through sender.
func New(database *sql.DB, sender telegram.Sender) *App {
	return NewWithLLM(database, sender, nil)
}

// NewWithLLM composes the application's services over database with an optional LLM provider for
// generating recipes when no suitable stored recipe matches a confirmed dinner.
func NewWithLLM(database *sql.DB, sender telegram.Sender, provider llm.Provider) *App {
	households := household.NewService(database)
	authentication := auth.NewService(database)
	recipes := recipe.NewService(database)
	events := &household.DraftPlanEvents{}
	notifier := telegram.NewDraftPlanNotifier(authentication, sender)
	notifier.Subscribe(events)
	planner := household.NewPlanner(households, events)
	notifier.SubscribeRevisions(planner.DraftDinnerRevisedEvents())
	planner.ValidateRevisionsWith(telegram.ValidateDinnerRevision)
	confirmations := NewConfirmationWorkflow(households, recipes, provider)
	planner.PlanConfirmedEvents().Subscribe(confirmations.HandlePlanConfirmed)
	return &App{
		Households:      households,
		Auth:            authentication,
		Recipes:         recipes,
		DraftPlanEvents: events,
		Planner:         planner,
		Commands:        telegram.NewCommands(authentication, households, planner, planner, sender),
		Confirmations:   confirmations,
	}
}
