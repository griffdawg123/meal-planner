package household

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// SaveDraftDinners stores dinners as the household's draft dinner for their nights, replacing any
// dinner already stored for the same night. Either every dinner is stored or none is.
func (s *Service) SaveDraftDinners(ctx context.Context, householdID string, dinners ...DraftDinner) error {
	return s.saveDraftDinners(ctx, householdID, false, dinners)
}

// ReplaceDraftDinners makes dinners the household's entire draft: every draft dinner already stored
// for the household is removed, including those for nights not in dinners, and dinners are stored in
// their place. Either the whole replacement happens or nothing changes.
func (s *Service) ReplaceDraftDinners(ctx context.Context, householdID string, dinners ...DraftDinner) error {
	return s.saveDraftDinners(ctx, householdID, true, dinners)
}

func (s *Service) saveDraftDinners(ctx context.Context, householdID string, replace bool, dinners []DraftDinner) error {
	for _, dinner := range dinners {
		if err := validateNight(dinner.Night); err != nil {
			return err
		}
		if strings.TrimSpace(dinner.Title) == "" {
			return fmt.Errorf("%w: dinner on %s has no title", ErrInvalidInput, dinner.Night)
		}
	}

	tx, err := s.database.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w: begin save draft dinners: %v", ErrInternal, err)
	}
	defer tx.Rollback()

	if err := requireHousehold(ctx, tx, householdID); err != nil {
		return err
	}
	if replace {
		if _, err := tx.ExecContext(ctx, `DELETE FROM draft_dinner WHERE household_id = ?`, householdID); err != nil {
			return fmt.Errorf("%w: clear draft dinners: %v", ErrInternal, err)
		}
	}
	for _, dinner := range dinners {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO draft_dinner (household_id, night, title, description)
			VALUES (?, ?, ?, ?)
			ON CONFLICT (household_id, night) DO UPDATE SET
				title = excluded.title,
				description = excluded.description,
				updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		`, householdID, dinner.Night, dinner.Title, dinner.Description); err != nil {
			return fmt.Errorf("%w: save draft dinner: %v", ErrInternal, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%w: commit save draft dinners: %v", ErrInternal, err)
	}
	return nil
}

// reviseDraftDinner replaces the stored dinner for dinner's night, which must already be in the
// household's draft. The existence check is the UPDATE's own WHERE clause inside the transaction, so
// it cannot be invalidated between the check and the write by a concurrent ReplaceDraftDinners; if no
// row matches, nothing is written and ErrNightNotDrafted is returned.
func (s *Service) reviseDraftDinner(ctx context.Context, householdID string, dinner DraftDinner) error {
	if err := validateNight(dinner.Night); err != nil {
		return err
	}
	if strings.TrimSpace(dinner.Title) == "" {
		return fmt.Errorf("%w: dinner on %s has no title", ErrInvalidInput, dinner.Night)
	}

	tx, err := s.database.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%w: begin revise draft dinner: %v", ErrInternal, err)
	}
	defer tx.Rollback()

	if err := requireHousehold(ctx, tx, householdID); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `
		UPDATE draft_dinner
		SET title = ?, description = ?, updated_at = strftime('%Y-%m-%dT%H:%M:%fZ', 'now')
		WHERE household_id = ? AND night = ?
	`, dinner.Title, dinner.Description, householdID, dinner.Night)
	if err != nil {
		return fmt.Errorf("%w: revise draft dinner: %v", ErrInternal, err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("%w: revise draft dinner: %v", ErrInternal, err)
	}
	if changed == 0 {
		return fmt.Errorf("%w: %s", ErrNightNotDrafted, dinner.Night)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%w: commit revise draft dinner: %v", ErrInternal, err)
	}
	return nil
}

// DraftDinners returns the household's stored draft dinners, earliest night first.
func (s *Service) DraftDinners(ctx context.Context, householdID string) ([]DraftDinner, error) {
	tx, err := s.database.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("%w: begin list draft dinners: %v", ErrInternal, err)
	}
	defer tx.Rollback()

	if err := requireHousehold(ctx, tx, householdID); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT night, title, description FROM draft_dinner WHERE household_id = ? ORDER BY night
	`, householdID)
	if err != nil {
		return nil, fmt.Errorf("%w: list draft dinners: %v", ErrInternal, err)
	}
	defer rows.Close()

	dinners := []DraftDinner{}
	for rows.Next() {
		var dinner DraftDinner
		if err := rows.Scan(&dinner.Night, &dinner.Title, &dinner.Description); err != nil {
			return nil, fmt.Errorf("%w: read draft dinner: %v", ErrInternal, err)
		}
		dinners = append(dinners, dinner)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w: list draft dinners: %v", ErrInternal, err)
	}
	return dinners, nil
}
