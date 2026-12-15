package recipe

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

var (
	// ErrHouseholdNotFound is returned when an operation targets a household that does not exist.
	ErrHouseholdNotFound = errors.New("household not found")
	// ErrNotFound is returned when a recipe does not exist in the specified household.
	ErrNotFound = errors.New("recipe not found")
	// ErrInternal wraps unexpected database errors.
	ErrInternal = errors.New("internal recipe error")
)

// Service stores and retrieves household-scoped recipes in SQLite.
type Service struct {
	database *sql.DB
}

// NewService returns a recipe service backed by database, which must have the schema from
// db/schema.sql applied with foreign keys enabled.
func NewService(database *sql.DB) *Service {
	return &Service{database: database}
}

// Create validates and stores a new recipe in the given household, returning the stored recipe
// with its generated ID, HouseholdID, and timestamps.
func (s *Service) Create(ctx context.Context, householdID string, input Recipe) (Recipe, error) {
	if err := input.Validate(); err != nil {
		return Recipe{}, err
	}
	normalized := normalize(input)

	tx, err := s.database.BeginTx(ctx, nil)
	if err != nil {
		return Recipe{}, fmt.Errorf("%w: begin create recipe: %v", ErrInternal, err)
	}
	defer tx.Rollback()

	if err := requireHousehold(ctx, tx, householdID); err != nil {
		return Recipe{}, err
	}

	id := uuid.NewString()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO recipe (
			id, household_id, title, description, portions,
			source_type, source_url, source_author, source_model, source_generated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		id, householdID, normalized.Title, normalized.Description, normalized.Portions,
		string(normalized.Source.Type), normalized.Source.SourceURL, normalized.Source.Author,
		normalized.Source.Model, normalized.Source.GeneratedAt,
	); err != nil {
		return Recipe{}, fmt.Errorf("%w: insert recipe: %v", ErrInternal, err)
	}

	if err := insertChildren(ctx, tx, id, normalized); err != nil {
		return Recipe{}, err
	}

	stored, err := loadRecipe(ctx, tx, householdID, id)
	if err != nil {
		return Recipe{}, err
	}

	if err := tx.Commit(); err != nil {
		return Recipe{}, fmt.Errorf("%w: commit create recipe: %v", ErrInternal, err)
	}
	return stored, nil
}

// Get returns the recipe with recipeID in householdID, or ErrNotFound if no such recipe exists
// in that household.
func (s *Service) Get(ctx context.Context, householdID, recipeID string) (Recipe, error) {
	tx, err := s.database.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Recipe{}, fmt.Errorf("%w: begin get recipe: %v", ErrInternal, err)
	}
	defer tx.Rollback()

	return loadRecipe(ctx, tx, householdID, recipeID)
}

// List returns all recipes belonging to householdID, ordered by creation time and ID.
func (s *Service) List(ctx context.Context, householdID string) ([]Recipe, error) {
	tx, err := s.database.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("%w: begin list recipes: %v", ErrInternal, err)
	}
	defer tx.Rollback()

	if err := requireHousehold(ctx, tx, householdID); err != nil {
		return nil, err
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT
			id, household_id, title, description, portions,
			source_type, source_url, source_author, source_model, source_generated_at,
			created_at, updated_at
		FROM recipe
		WHERE household_id = ?
		ORDER BY created_at, id
	`, householdID)
	if err != nil {
		return nil, fmt.Errorf("%w: list recipes: %v", ErrInternal, err)
	}

	recipes := []Recipe{}
	for rows.Next() {
		r, err := scanRecipeRow(rows)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("%w: read recipe: %v", ErrInternal, err)
		}
		recipes = append(recipes, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("%w: list recipes: %v", ErrInternal, err)
	}
	rows.Close()

	for i := range recipes {
		if err := loadChildren(ctx, tx, &recipes[i]); err != nil {
			return nil, err
		}
	}
	return recipes, nil
}

// Update validates and replaces the stored fields of recipeID in householdID, returning the
// updated recipe or ErrNotFound if no such recipe exists in that household.
func (s *Service) Update(ctx context.Context, householdID, recipeID string, input Recipe) (Recipe, error) {
	if err := input.Validate(); err != nil {
		return Recipe{}, err
	}
	normalized := normalize(input)

	tx, err := s.database.BeginTx(ctx, nil)
	if err != nil {
		return Recipe{}, fmt.Errorf("%w: begin update recipe: %v", ErrInternal, err)
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx, `
		UPDATE recipe
		SET
			title = ?,
			description = ?,
			portions = ?,
			source_type = ?,
			source_url = ?,
			source_author = ?,
			source_model = ?,
			source_generated_at = ?,
			updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		WHERE household_id = ? AND id = ?
	`,
		normalized.Title, normalized.Description, normalized.Portions,
		string(normalized.Source.Type), normalized.Source.SourceURL, normalized.Source.Author,
		normalized.Source.Model, normalized.Source.GeneratedAt,
		householdID, recipeID,
	)
	if err != nil {
		return Recipe{}, fmt.Errorf("%w: update recipe: %v", ErrInternal, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return Recipe{}, fmt.Errorf("%w: update recipe rows affected: %v", ErrInternal, err)
	}
	if changed == 0 {
		return Recipe{}, fmt.Errorf("%w: %s", ErrNotFound, recipeID)
	}

	if err := deleteChildren(ctx, tx, recipeID); err != nil {
		return Recipe{}, err
	}
	if err := insertChildren(ctx, tx, recipeID, normalized); err != nil {
		return Recipe{}, err
	}

	stored, err := loadRecipe(ctx, tx, householdID, recipeID)
	if err != nil {
		return Recipe{}, err
	}

	if err := tx.Commit(); err != nil {
		return Recipe{}, fmt.Errorf("%w: commit update recipe: %v", ErrInternal, err)
	}
	return stored, nil
}

// Delete removes recipeID from householdID, returning ErrNotFound if no such recipe exists in
// that household.
func (s *Service) Delete(ctx context.Context, householdID, recipeID string) error {
	result, err := s.database.ExecContext(ctx, `
		DELETE FROM recipe WHERE household_id = ? AND id = ?
	`, householdID, recipeID)
	if err != nil {
		return fmt.Errorf("%w: delete recipe: %v", ErrInternal, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("%w: delete recipe rows affected: %v", ErrInternal, err)
	}
	if changed == 0 {
		return fmt.Errorf("%w: %s", ErrNotFound, recipeID)
	}
	return nil
}

func requireHousehold(ctx context.Context, tx *sql.Tx, householdID string) error {
	var exists int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM household WHERE id = ?`, householdID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: %s", ErrHouseholdNotFound, householdID)
	}
	if err != nil {
		return fmt.Errorf("%w: check household: %v", ErrInternal, err)
	}
	return nil
}

func normalize(r Recipe) Recipe {
	out := Recipe{
		Title:        strings.TrimSpace(r.Title),
		Description:  strings.TrimSpace(r.Description),
		Portions:     r.Portions,
		Ingredients:  make([]Ingredient, len(r.Ingredients)),
		Instructions: make([]string, len(r.Instructions)),
		Satisfies:    dedupeTrimmed(r.Satisfies),
		Conflicts:    dedupeTrimmed(r.Conflicts),
		Source: Source{
			Type:        r.Source.Type,
			SourceURL:   strings.TrimSpace(r.Source.SourceURL),
			Author:      strings.TrimSpace(r.Source.Author),
			Model:       strings.TrimSpace(r.Source.Model),
			GeneratedAt: strings.TrimSpace(r.Source.GeneratedAt),
		},
	}
	for i, ing := range r.Ingredients {
		out.Ingredients[i] = Ingredient{
			Name:     strings.TrimSpace(ing.Name),
			Quantity: ing.Quantity,
			Unit:     strings.TrimSpace(ing.Unit),
		}
	}
	for i, step := range r.Instructions {
		out.Instructions[i] = strings.TrimSpace(step)
	}
	return out
}

func dedupeTrimmed(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		trimmed := strings.TrimSpace(v)
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func insertChildren(ctx context.Context, tx *sql.Tx, recipeID string, r Recipe) error {
	for i, ing := range r.Ingredients {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO recipe_ingredient (recipe_id, position, name, quantity, unit)
			VALUES (?, ?, ?, ?, ?)
		`, recipeID, i, ing.Name, ing.Quantity, ing.Unit); err != nil {
			return fmt.Errorf("%w: insert recipe ingredient: %v", ErrInternal, err)
		}
	}
	for i, step := range r.Instructions {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO recipe_instruction (recipe_id, position, step)
			VALUES (?, ?, ?)
		`, recipeID, i, step); err != nil {
			return fmt.Errorf("%w: insert recipe instruction: %v", ErrInternal, err)
		}
	}
	for _, tag := range r.Satisfies {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO recipe_tag (recipe_id, kind, value)
			VALUES (?, 'satisfies', ?)
		`, recipeID, tag); err != nil {
			return fmt.Errorf("%w: insert satisfies tag: %v", ErrInternal, err)
		}
	}
	for _, tag := range r.Conflicts {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO recipe_tag (recipe_id, kind, value)
			VALUES (?, 'conflicts', ?)
		`, recipeID, tag); err != nil {
			return fmt.Errorf("%w: insert conflicts tag: %v", ErrInternal, err)
		}
	}
	return nil
}

func deleteChildren(ctx context.Context, tx *sql.Tx, recipeID string) error {
	for _, query := range []string{
		`DELETE FROM recipe_ingredient WHERE recipe_id = ?`,
		`DELETE FROM recipe_instruction WHERE recipe_id = ?`,
		`DELETE FROM recipe_tag WHERE recipe_id = ?`,
	} {
		if _, err := tx.ExecContext(ctx, query, recipeID); err != nil {
			return fmt.Errorf("%w: clear recipe children: %v", ErrInternal, err)
		}
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanRecipeRow(s rowScanner) (Recipe, error) {
	var r Recipe
	var sourceType string
	if err := s.Scan(
		&r.ID, &r.HouseholdID, &r.Title, &r.Description, &r.Portions,
		&sourceType, &r.Source.SourceURL, &r.Source.Author,
		&r.Source.Model, &r.Source.GeneratedAt,
		&r.CreatedAt, &r.UpdatedAt,
	); err != nil {
		return Recipe{}, err
	}
	r.Source.Type = SourceType(sourceType)
	return r, nil
}

func loadRecipe(ctx context.Context, tx *sql.Tx, householdID, recipeID string) (Recipe, error) {
	row := tx.QueryRowContext(ctx, `
		SELECT
			id, household_id, title, description, portions,
			source_type, source_url, source_author, source_model, source_generated_at,
			created_at, updated_at
		FROM recipe
		WHERE household_id = ? AND id = ?
	`, householdID, recipeID)
	r, err := scanRecipeRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Recipe{}, fmt.Errorf("%w: %s", ErrNotFound, recipeID)
	}
	if err != nil {
		return Recipe{}, fmt.Errorf("%w: get recipe: %v", ErrInternal, err)
	}
	if err := loadChildren(ctx, tx, &r); err != nil {
		return Recipe{}, err
	}
	return r, nil
}

func loadChildren(ctx context.Context, tx *sql.Tx, r *Recipe) error {
	ingRows, err := tx.QueryContext(ctx, `
		SELECT name, quantity, unit
		FROM recipe_ingredient
		WHERE recipe_id = ?
		ORDER BY position
	`, r.ID)
	if err != nil {
		return fmt.Errorf("%w: load recipe ingredients: %v", ErrInternal, err)
	}
	defer ingRows.Close()
	for ingRows.Next() {
		var ing Ingredient
		if err := ingRows.Scan(&ing.Name, &ing.Quantity, &ing.Unit); err != nil {
			return fmt.Errorf("%w: read recipe ingredient: %v", ErrInternal, err)
		}
		r.Ingredients = append(r.Ingredients, ing)
	}
	if err := ingRows.Err(); err != nil {
		return fmt.Errorf("%w: load recipe ingredients: %v", ErrInternal, err)
	}

	stepRows, err := tx.QueryContext(ctx, `
		SELECT step
		FROM recipe_instruction
		WHERE recipe_id = ?
		ORDER BY position
	`, r.ID)
	if err != nil {
		return fmt.Errorf("%w: load recipe instructions: %v", ErrInternal, err)
	}
	defer stepRows.Close()
	for stepRows.Next() {
		var step string
		if err := stepRows.Scan(&step); err != nil {
			return fmt.Errorf("%w: read recipe instruction: %v", ErrInternal, err)
		}
		r.Instructions = append(r.Instructions, step)
	}
	if err := stepRows.Err(); err != nil {
		return fmt.Errorf("%w: load recipe instructions: %v", ErrInternal, err)
	}

	tagRows, err := tx.QueryContext(ctx, `
		SELECT kind, value
		FROM recipe_tag
		WHERE recipe_id = ?
		ORDER BY kind, value
	`, r.ID)
	if err != nil {
		return fmt.Errorf("%w: load recipe tags: %v", ErrInternal, err)
	}
	defer tagRows.Close()
	for tagRows.Next() {
		var kind, value string
		if err := tagRows.Scan(&kind, &value); err != nil {
			return fmt.Errorf("%w: read recipe tag: %v", ErrInternal, err)
		}
		switch kind {
		case "satisfies":
			r.Satisfies = append(r.Satisfies, value)
		case "conflicts":
			r.Conflicts = append(r.Conflicts, value)
		}
	}
	if err := tagRows.Err(); err != nil {
		return fmt.Errorf("%w: load recipe tags: %v", ErrInternal, err)
	}

	return nil
}
