package db

import (
	"context"
	"database/sql"
	"fmt"
)

// migration is one versioned schema change of the database. The version is
// recorded in schema_migrations once its statements commit, so a restart only
// applies the versions the database does not have yet.
type migration struct {
	version    int
	statements string
}

// postgresMigrations are the schema of the PostgreSQL mode, applied in version
// order. Every entry is embedded here, so a deployed binary always carries the
// schema it expects and needs no external SQL files.
var postgresMigrations = []migration{
	{
		version: 1,
		statements: `
CREATE TABLE IF NOT EXISTS messages (
	id         text PRIMARY KEY,
	thread_id  text,
	from_addr  text NOT NULL,
	subject    text,
	body_text  text,
	date       timestamptz NOT NULL,
	created_at timestamptz DEFAULT now()
);

CREATE TABLE IF NOT EXISTS transactions (
	id                text PRIMARY KEY,
	email_id          text NOT NULL,
	direction         text NOT NULL CHECK (direction IN ('income', 'expense', 'unknown', 'none')),
	amount_cents      bigint NOT NULL DEFAULT 0,
	currency          text NOT NULL DEFAULT 'PEN',
	counterparty      text,
	category          text,
	source            text,
	internal_transfer boolean NOT NULL DEFAULT false,
	duplicate_of      text,
	format_id         text,
	confidence        real NOT NULL DEFAULT 0,
	email_date        timestamptz NOT NULL,
	created_at        timestamptz DEFAULT now()
);

CREATE INDEX IF NOT EXISTS transactions_email_date_idx ON transactions (email_date DESC);
CREATE INDEX IF NOT EXISTS transactions_counterparty_idx ON transactions (counterparty);
CREATE INDEX IF NOT EXISTS transactions_amount_cents_idx ON transactions (amount_cents);
`,
	},
}

// sqliteMigrations are the same schema for the SQLite mode: whole-number
// counters stay INTEGER (the engine stores 64 bits), the dates become integer
// unix seconds and the flags 0/1, both converted by the Store. The direction
// check constraint stays out because the extraction already maps it and SQLite
// would only add a schema difference to maintain.
var sqliteMigrations = []migration{
	{
		version: 1,
		statements: `
CREATE TABLE IF NOT EXISTS messages (
	id         TEXT PRIMARY KEY,
	thread_id  TEXT,
	from_addr  TEXT NOT NULL,
	subject    TEXT,
	body_text  TEXT,
	date       INTEGER NOT NULL,
	created_at INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE IF NOT EXISTS transactions (
	id                TEXT PRIMARY KEY,
	email_id          TEXT NOT NULL,
	direction         TEXT NOT NULL,
	amount_cents      INTEGER NOT NULL DEFAULT 0,
	currency          TEXT NOT NULL DEFAULT 'PEN',
	counterparty      TEXT,
	category          TEXT,
	source            TEXT,
	internal_transfer INTEGER NOT NULL DEFAULT 0,
	duplicate_of      TEXT,
	format_id         TEXT,
	confidence        REAL NOT NULL DEFAULT 0,
	email_date        INTEGER NOT NULL,
	created_at        INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE INDEX IF NOT EXISTS transactions_email_date_idx ON transactions (email_date DESC);
CREATE INDEX IF NOT EXISTS transactions_counterparty_idx ON transactions (counterparty);
CREATE INDEX IF NOT EXISTS transactions_amount_cents_idx ON transactions (amount_cents);
`,
	},
}

// schemaMigrationsTables create the version table of each dialect. It has the
// same shape in both: the version and when it was applied.
var schemaMigrationsTables = map[string]string{
	DialectPostgres: `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version    integer PRIMARY KEY,
	applied_at timestamptz NOT NULL DEFAULT now()
)`,
	DialectSQLite: `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version    INTEGER PRIMARY KEY,
	applied_at INTEGER NOT NULL DEFAULT (unixepoch())
)`,
}

// migrationsFor returns the schema of dialect in version order.
func migrationsFor(dialect string) ([]migration, error) {
	switch dialect {
	case DialectPostgres:
		return postgresMigrations, nil
	case DialectSQLite:
		return sqliteMigrations, nil
	}
	return nil, fmt.Errorf("db: unknown dialect %q", dialect)
}

// Migrate applies the embedded migrations of dialect that the database does not
// have yet, in version order, each inside its own transaction. It is idempotent:
// a second run applies nothing.
func Migrate(ctx context.Context, db *sql.DB, dialect string) error {
	migrations, err := migrationsFor(dialect)
	if err != nil {
		return err
	}
	createTable, ok := schemaMigrationsTables[dialect]
	if !ok {
		return fmt.Errorf("db: unknown dialect %q", dialect)
	}
	if _, err := db.ExecContext(ctx, createTable); err != nil {
		return fmt.Errorf("db: create schema_migrations: %w", err)
	}

	applied := make(map[int]bool, len(migrations))
	rows, err := db.QueryContext(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return fmt.Errorf("db: read the applied migrations: %w", err)
	}
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			rows.Close()
			return fmt.Errorf("db: scan an applied migration: %w", err)
		}
		applied[version] = true
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("db: read the applied migrations: %w", err)
	}
	rows.Close()

	record := bindQuery(dialect, "INSERT INTO schema_migrations (version) VALUES (?)")
	for _, migration := range migrations {
		if applied[migration.version] {
			continue
		}
		if err := applyMigration(ctx, db, migration, record); err != nil {
			return err
		}
	}
	return nil
}

// applyMigration runs one migration and records its version in the same
// transaction, so a failed migration leaves neither the schema nor the version
// table half-updated.
func applyMigration(ctx context.Context, db *sql.DB, migration migration, record string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: begin migration %d: %w", migration.version, err)
	}
	committed := false
	defer func() {
		if !committed {
			tx.Rollback()
		}
	}()

	if _, err := tx.ExecContext(ctx, migration.statements); err != nil {
		return fmt.Errorf("db: apply migration %d: %w", migration.version, err)
	}
	if _, err := tx.ExecContext(ctx, record, migration.version); err != nil {
		return fmt.Errorf("db: record migration %d: %w", migration.version, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: commit migration %d: %w", migration.version, err)
	}
	committed = true
	return nil
}
