package household

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ExportFormatVersion identifies the schema version of a household data export.
const ExportFormatVersion = 1

// Export is a structured, portable snapshot of a household's data.
//
// It intentionally excludes credentials, secret references (such as model provider API key
// references), and authentication records (web/Telegram identities, sessions, magic links,
// link codes, and link attempts).
type Export struct {
	Version      int                   `json:"version"`
	ExportedAt   string                `json:"exported_at"`
	Household    ExportedHousehold     `json:"household"`
	Members      []ExportedMember      `json:"members"`
	Preferences  []ExportedPreference  `json:"preferences"`
	Staples      []ExportedStaple      `json:"staples"`
	AwayNights   []ExportedAwayNight   `json:"away_nights"`
	DraftDinners []ExportedDraftDinner `json:"draft_dinners"`
}

// ExportedHousehold is the household metadata included in an Export.
type ExportedHousehold struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	Timezone          string `json:"timezone"`
	CreatedByMemberID string `json:"created_by_member_id"`
	CreatedAt         string `json:"created_at"`
}

// ExportedMember is a household member included in an Export.
type ExportedMember struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CreatedAt string `json:"created_at"`
}

// ExportedPreference is a household-wide or member-specific preference included in an Export.
type ExportedPreference struct {
	ID        string             `json:"id"`
	MemberID  string             `json:"member_id,omitempty"`
	Kind      PreferenceKind     `json:"kind"`
	Category  PreferenceCategory `json:"category"`
	Value     string             `json:"value"`
	Strength  *int16             `json:"strength,omitempty"`
	CreatedAt string             `json:"created_at"`
}

// ExportedStaple is a household staple ingredient included in an Export.
type ExportedStaple struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CreatedAt string `json:"created_at"`
}

// ExportedAwayNight is a member's recorded away night included in an Export.
type ExportedAwayNight struct {
	MemberID  string `json:"member_id"`
	Night     string `json:"night"`
	CreatedAt string `json:"created_at"`
}

// ExportedDraftDinner is a planned draft dinner included in an Export.
type ExportedDraftDinner struct {
	Night       string `json:"night"`
	Title       string `json:"title"`
	Description string `json:"description"`
	UpdatedAt   string `json:"updated_at"`
}

// ExportHousehold returns a consistent point-in-time snapshot of all exportable data belonging to
// householdID. It returns ErrHouseholdNotFound if householdID does not exist.
func (s *Service) ExportHousehold(ctx context.Context, householdID string) (Export, error) {
	tx, err := s.database.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Export{}, fmt.Errorf("%w: begin household export: %v", ErrInternal, err)
	}
	defer tx.Rollback()

	var hh ExportedHousehold
	err = tx.QueryRowContext(ctx, `
		SELECT id, name, timezone, created_by_member_id, created_at
		FROM household
		WHERE id = ?
	`, householdID).Scan(&hh.ID, &hh.Name, &hh.Timezone, &hh.CreatedByMemberID, &hh.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Export{}, fmt.Errorf("%w: %q", ErrHouseholdNotFound, householdID)
	}
	if err != nil {
		return Export{}, fmt.Errorf("%w: read household for export: %v", ErrInternal, err)
	}

	members, err := queryExportedMembers(ctx, tx, householdID)
	if err != nil {
		return Export{}, err
	}
	preferences, err := queryExportedPreferences(ctx, tx, householdID)
	if err != nil {
		return Export{}, err
	}
	staples, err := queryExportedStaples(ctx, tx, householdID)
	if err != nil {
		return Export{}, err
	}
	awayNights, err := queryExportedAwayNights(ctx, tx, householdID)
	if err != nil {
		return Export{}, err
	}
	draftDinners, err := queryExportedDraftDinners(ctx, tx, householdID)
	if err != nil {
		return Export{}, err
	}

	return Export{
		Version:      ExportFormatVersion,
		ExportedAt:   time.Now().UTC().Format(time.RFC3339Nano),
		Household:    hh,
		Members:      members,
		Preferences:  preferences,
		Staples:      staples,
		AwayNights:   awayNights,
		DraftDinners: draftDinners,
	}, nil
}

// ExportHouseholdJSON generates a formatted JSON document containing the household's exported data.
func (s *Service) ExportHouseholdJSON(ctx context.Context, householdID string) ([]byte, error) {
	export, err := s.ExportHousehold(ctx, householdID)
	if err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(export, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("%w: marshal household export: %v", ErrInternal, err)
	}
	return data, nil
}

func queryExportedMembers(ctx context.Context, tx *sql.Tx, householdID string) ([]ExportedMember, error) {
	members := []ExportedMember{}
	rows, err := tx.QueryContext(ctx, `
		SELECT id, name, created_at
		FROM member
		WHERE household_id = ?
		ORDER BY created_at, id
	`, householdID)
	if err != nil {
		return nil, fmt.Errorf("%w: list members for export: %v", ErrInternal, err)
	}
	defer rows.Close()

	for rows.Next() {
		var m ExportedMember
		if err := rows.Scan(&m.ID, &m.Name, &m.CreatedAt); err != nil {
			return nil, fmt.Errorf("%w: scan member for export: %v", ErrInternal, err)
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w: iterate members for export: %v", ErrInternal, err)
	}
	return members, nil
}

func queryExportedPreferences(ctx context.Context, tx *sql.Tx, householdID string) ([]ExportedPreference, error) {
	preferences := []ExportedPreference{}
	rows, err := tx.QueryContext(ctx, `
		SELECT id, member_id, kind, category, value, strength, created_at
		FROM preference
		WHERE household_id = ?
		ORDER BY created_at, id
	`, householdID)
	if err != nil {
		return nil, fmt.Errorf("%w: list preferences for export: %v", ErrInternal, err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			p        ExportedPreference
			memberID sql.NullString
			strength sql.NullInt16
		)
		if err := rows.Scan(&p.ID, &memberID, &p.Kind, &p.Category, &p.Value, &strength, &p.CreatedAt); err != nil {
			return nil, fmt.Errorf("%w: scan preference for export: %v", ErrInternal, err)
		}
		if memberID.Valid {
			p.MemberID = memberID.String
		}
		if strength.Valid {
			v := strength.Int16
			p.Strength = &v
		}
		preferences = append(preferences, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w: iterate preferences for export: %v", ErrInternal, err)
	}
	return preferences, nil
}

func queryExportedStaples(ctx context.Context, tx *sql.Tx, householdID string) ([]ExportedStaple, error) {
	staples := []ExportedStaple{}
	rows, err := tx.QueryContext(ctx, `
		SELECT id, name, created_at
		FROM staple
		WHERE household_id = ?
		ORDER BY created_at, id
	`, householdID)
	if err != nil {
		return nil, fmt.Errorf("%w: list staples for export: %v", ErrInternal, err)
	}
	defer rows.Close()

	for rows.Next() {
		var st ExportedStaple
		if err := rows.Scan(&st.ID, &st.Name, &st.CreatedAt); err != nil {
			return nil, fmt.Errorf("%w: scan staple for export: %v", ErrInternal, err)
		}
		staples = append(staples, st)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w: iterate staples for export: %v", ErrInternal, err)
	}
	return staples, nil
}

func queryExportedAwayNights(ctx context.Context, tx *sql.Tx, householdID string) ([]ExportedAwayNight, error) {
	awayNights := []ExportedAwayNight{}
	rows, err := tx.QueryContext(ctx, `
		SELECT member_id, night, created_at
		FROM away_night
		WHERE household_id = ?
		ORDER BY night, member_id
	`, householdID)
	if err != nil {
		return nil, fmt.Errorf("%w: list away nights for export: %v", ErrInternal, err)
	}
	defer rows.Close()

	for rows.Next() {
		var an ExportedAwayNight
		if err := rows.Scan(&an.MemberID, &an.Night, &an.CreatedAt); err != nil {
			return nil, fmt.Errorf("%w: scan away night for export: %v", ErrInternal, err)
		}
		awayNights = append(awayNights, an)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w: iterate away nights for export: %v", ErrInternal, err)
	}
	return awayNights, nil
}

func queryExportedDraftDinners(ctx context.Context, tx *sql.Tx, householdID string) ([]ExportedDraftDinner, error) {
	dinners := []ExportedDraftDinner{}
	rows, err := tx.QueryContext(ctx, `
		SELECT night, title, description, updated_at
		FROM draft_dinner
		WHERE household_id = ?
		ORDER BY night
	`, householdID)
	if err != nil {
		return nil, fmt.Errorf("%w: list draft dinners for export: %v", ErrInternal, err)
	}
	defer rows.Close()

	for rows.Next() {
		var d ExportedDraftDinner
		if err := rows.Scan(&d.Night, &d.Title, &d.Description, &d.UpdatedAt); err != nil {
			return nil, fmt.Errorf("%w: scan draft dinner for export: %v", ErrInternal, err)
		}
		dinners = append(dinners, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w: iterate draft dinners for export: %v", ErrInternal, err)
	}
	return dinners, nil
}
