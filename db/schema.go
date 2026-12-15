// Package db owns the database schema and schema installation.
package db

import (
	"context"
	"database/sql"
	_ "embed"
	"strings"
)

//go:embed schema.sql
var schema string

// ApplySchema installs the embedded schema in database and applies idempotent upgrades
// for existing databases created by earlier versions of the schema.
func ApplySchema(ctx context.Context, database *sql.DB) error {
	if _, err := database.ExecContext(ctx, schema); err != nil {
		return err
	}
	if err := ensureModelProviderColumn(ctx, database); err != nil {
		return err
	}
	if err := ensureModelProviderOptionalAPIKeyRef(ctx, database); err != nil {
		return err
	}
	// Runs after the table rebuild above, which predates this column and does not copy it.
	return ensureModelProviderTimeoutSeconds(ctx, database)
}

func ensureModelProviderTimeoutSeconds(ctx context.Context, database *sql.DB) error {
	var count int
	if err := database.QueryRowContext(ctx, `
		SELECT count(*) FROM pragma_table_info('model_provider') WHERE name = 'timeout_seconds'
	`).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	_, err := database.ExecContext(ctx, `
		ALTER TABLE model_provider
		ADD COLUMN timeout_seconds INTEGER NOT NULL DEFAULT 0
		CHECK (timeout_seconds >= 0)
	`)
	return err
}

func ensureModelProviderColumn(ctx context.Context, database *sql.DB) error {
	rows, err := database.QueryContext(ctx, `PRAGMA table_info(model_provider)`)
	if err != nil {
		return err
	}
	hasProvider := false
	for rows.Next() {
		var (
			cid        int
			name       string
			colType    string
			notNull    int
			defaultVal sql.NullString
			pk         int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &defaultVal, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		if name == "provider" {
			hasProvider = true
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if hasProvider {
		return nil
	}
	_, err = database.ExecContext(ctx, `
		ALTER TABLE model_provider
		ADD COLUMN provider TEXT NOT NULL DEFAULT ''
		CHECK (provider IN ('', 'openai', 'openrouter', 'anthropic', 'custom'))
	`)
	return err
}

func ensureModelProviderOptionalAPIKeyRef(ctx context.Context, database *sql.DB) error {
	var tableSQL string
	err := database.QueryRowContext(ctx, `
		SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'model_provider'
	`).Scan(&tableSQL)
	if err != nil {
		return err
	}
	if strings.Contains(tableSQL, "provider = 'custom' AND api_key_ref = ''") {
		return nil
	}

	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE model_provider_new (
			household_id TEXT NOT NULL PRIMARY KEY
			                  CHECK (household_id <> ''),
			provider     TEXT NOT NULL
			                  DEFAULT ''
			                  CHECK (provider IN ('', 'openai', 'openrouter', 'anthropic', 'custom')),
			base_url     TEXT NOT NULL
			                  CHECK (base_url = trim(base_url) AND base_url <> ''),
			model        TEXT NOT NULL
			                  CHECK (model = trim(model) AND model <> ''),
			api_key_ref  TEXT NOT NULL
			                  DEFAULT '',
			updated_at   TEXT NOT NULL
			                  DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),

			CHECK (
				api_key_ref GLOB 'env:?*'
				OR api_key_ref GLOB 'file:/?*'
				OR (provider = 'custom' AND api_key_ref = '')
			),

			FOREIGN KEY (household_id)
				REFERENCES household (id)
				ON DELETE CASCADE
		) WITHOUT ROWID;

		INSERT INTO model_provider_new (household_id, provider, base_url, model, api_key_ref, updated_at)
		SELECT household_id, provider, base_url, model, api_key_ref, updated_at
		FROM model_provider;

		DROP TABLE model_provider;
		ALTER TABLE model_provider_new RENAME TO model_provider;
	`); err != nil {
		return err
	}

	return tx.Commit()
}
