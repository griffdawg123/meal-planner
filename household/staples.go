package household

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// Staple is a household-configured ingredient, such as oil or salt, that is excluded from its
// generated shopping lists.
type Staple struct {
	ID          string
	HouseholdID string
	Name        string
}

// AddStaple adds a staple ingredient to a household's exclusion list. Adding a name the household
// already has is a no-op that returns the existing staple, so callers can resend a household's
// staples without first checking what is stored.
func (s *Service) AddStaple(ctx context.Context, householdID, name string) (Staple, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Staple{}, fmt.Errorf("%w: name is required", ErrInvalidInput)
	}

	tx, err := s.database.BeginTx(ctx, nil)
	if err != nil {
		return Staple{}, fmt.Errorf("%w: begin staple creation: %v", ErrInternal, err)
	}
	defer tx.Rollback()

	if err := requireHousehold(ctx, tx, householdID); err != nil {
		return Staple{}, err
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO staple (id, household_id, name) VALUES (?, ?, ?)
		ON CONFLICT (household_id, name) DO NOTHING
	`, uuid.NewString(), householdID, name); err != nil {
		return Staple{}, fmt.Errorf("%w: insert staple: %v", ErrInternal, err)
	}

	staple := Staple{HouseholdID: householdID, Name: name}
	if err := tx.QueryRowContext(ctx,
		`SELECT id FROM staple WHERE household_id = ? AND name = ?`, householdID, name,
	).Scan(&staple.ID); err != nil {
		return Staple{}, fmt.Errorf("%w: read staple after insert: %v", ErrInternal, err)
	}

	if err := tx.Commit(); err != nil {
		return Staple{}, fmt.Errorf("%w: commit staple creation: %v", ErrInternal, err)
	}

	return staple, nil
}

// ListStaples returns a household's staple ingredients. An unknown household is not an error: it
// naturally has no rows, so callers can treat unknown and known-empty households identically (the
// same convention ListMembers uses).
func (s *Service) ListStaples(ctx context.Context, householdID string) ([]Staple, error) {
	staples := []Staple{}
	rows, err := s.database.QueryContext(ctx, `
		SELECT id, household_id, name
		FROM staple
		WHERE household_id = ?
		ORDER BY created_at, id
	`, householdID)
	if err != nil {
		return nil, fmt.Errorf("%w: list staples: %v", ErrInternal, err)
	}
	defer rows.Close()

	for rows.Next() {
		var staple Staple
		if err := rows.Scan(&staple.ID, &staple.HouseholdID, &staple.Name); err != nil {
			return nil, fmt.Errorf("%w: read staple: %v", ErrInternal, err)
		}
		staples = append(staples, staple)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w: list staples: %v", ErrInternal, err)
	}

	return staples, nil
}

// RemoveStaple deletes one staple ingredient from a household's exclusion list.
func (s *Service) RemoveStaple(ctx context.Context, householdID, stapleID string) error {
	tx, err := s.database.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w: begin staple removal: %v", ErrInternal, err)
	}
	defer tx.Rollback()

	if err := requireHousehold(ctx, tx, householdID); err != nil {
		return err
	}

	result, err := tx.ExecContext(ctx,
		`DELETE FROM staple WHERE household_id = ? AND id = ?`, householdID, stapleID,
	)
	if err != nil {
		return fmt.Errorf("%w: delete staple: %v", ErrInternal, err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("%w: inspect staple removal: %v", ErrInternal, err)
	}
	// Removing an absent staple is an error so callers can distinguish a successful removal from a
	// stale or incorrect staple ID; this also makes repeated removal attempts observable.
	if rowsAffected == 0 {
		return fmt.Errorf("%w: %q", ErrStapleNotFound, stapleID)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%w: commit staple removal: %v", ErrInternal, err)
	}
	return nil
}
