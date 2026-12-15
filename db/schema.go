// Package db owns the database schema and schema installation.
package db

import (
	"context"
	"database/sql"
	_ "embed"
)

//go:embed schema.sql
var schema string

// ApplySchema installs the embedded schema in database and applies idempotent column upgrades
// for existing databases created by earlier versions of the schema.
func ApplySchema(ctx context.Context, database *sql.DB) error {
	if _, err := database.ExecContext(ctx, schema); err != nil {
		return err
	}
	return ensureModelProviderColumn(ctx, database)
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
