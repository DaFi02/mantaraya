// Package db persists the fetched messages and the classified transactions in
// PostgreSQL. It is the source of truth of a deployment with DATABASE_URL set;
// without it the commands keep using the JSON message store and the
// transactions CSV.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "github.com/lib/pq" // registers the "postgres" driver

	"finance-agent/internal/agent"
	"finance-agent/internal/store"
)

// Open opens a PostgreSQL database and verifies it answers. The caller owns the
// returned handle and closes it.
func Open(databaseURL string) (*sql.DB, error) {
	if strings.TrimSpace(databaseURL) == "" {
		return nil, errors.New("db: database URL is empty")
	}
	sqlDB, err := sql.Open("postgres", databaseURL)
	if err != nil {
		return nil, fmt.Errorf("db: open: %w", err)
	}
	if err := Ping(context.Background(), sqlDB); err != nil {
		sqlDB.Close()
		return nil, err
	}
	return sqlDB, nil
}

// Ping checks that the database answers one round trip.
func Ping(ctx context.Context, sqlDB *sql.DB) error {
	if err := sqlDB.PingContext(ctx); err != nil {
		return fmt.Errorf("db: ping: %w", err)
	}
	return nil
}

// Store maps the rows of the messages and transactions tables onto the
// application types. Every method states its SQL explicitly; there are no JSON
// columns, so a dashboard query can use them directly.
type Store struct {
	db *sql.DB
}

// NewStore wraps an open database handle.
func NewStore(sqlDB *sql.DB) *Store {
	return &Store{db: sqlDB}
}

// Close closes the underlying handle.
func (s *Store) Close() error {
	return s.db.Close()
}

// UpsertMessage stores msg by its primary key, replacing the stored row when
// the ID already exists, so re-fetching or re-ingesting the same message is
// idempotent.
func (s *Store) UpsertMessage(ctx context.Context, msg store.Message) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO messages (id, thread_id, from_addr, subject, body_text, date)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (id) DO UPDATE SET
	thread_id = EXCLUDED.thread_id,
	from_addr = EXCLUDED.from_addr,
	subject   = EXCLUDED.subject,
	body_text = EXCLUDED.body_text,
	date      = EXCLUDED.date`,
		msg.ID, nullable(msg.ThreadID), msg.From, nullable(msg.Subject), nullable(msg.BodyText), msg.Date)
	if err != nil {
		return fmt.Errorf("db: upsert message %s: %w", msg.ID, err)
	}
	return nil
}

// MessageExists reports whether the messages table has id. A failed lookup
// reports false: the caller then upserts, which is safe because the primary key
// keeps a repeated message from being stored twice.
func (s *Store) MessageExists(ctx context.Context, id string) bool {
	var exists bool
	if err := s.db.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM messages WHERE id = $1)", id).Scan(&exists); err != nil {
		return false
	}
	return exists
}

// ListMessages returns the stored messages dated at or after since, newest
// first. A zero since and a non-positive limit mean no bound.
func (s *Store) ListMessages(ctx context.Context, since time.Time, limit int) ([]store.Message, error) {
	query := "SELECT id, COALESCE(thread_id, ''), from_addr, COALESCE(subject, ''), COALESCE(body_text, ''), date FROM messages"
	var args []any
	if !since.IsZero() {
		args = append(args, since)
		query += fmt.Sprintf(" WHERE date >= $%d", len(args))
	}
	query += " ORDER BY date DESC, id"
	if limit > 0 {
		args = append(args, limit)
		query += fmt.Sprintf(" LIMIT $%d", len(args))
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("db: list messages: %w", err)
	}
	defer rows.Close()

	messages := make([]store.Message, 0)
	for rows.Next() {
		var msg store.Message
		if err := rows.Scan(&msg.ID, &msg.ThreadID, &msg.From, &msg.Subject, &msg.BodyText, &msg.Date); err != nil {
			return nil, fmt.Errorf("db: scan message: %w", err)
		}
		messages = append(messages, msg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("db: list messages: %w", err)
	}
	return messages, nil
}

// UpsertTransactions stores txs by primary key in one transaction, replacing a
// stored row when the ID already exists. Re-running the same analysis batch is
// idempotent.
func (s *Store) UpsertTransactions(ctx context.Context, txs []agent.Transaction) error {
	if len(txs) == 0 {
		return nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("db: begin transactions batch: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			tx.Rollback()
		}
	}()

	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO transactions (id, email_id, direction, amount_cents, currency, counterparty,
	category, source, internal_transfer, duplicate_of, format_id, confidence, email_date)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
ON CONFLICT (id) DO UPDATE SET
	email_id        = EXCLUDED.email_id,
	direction       = EXCLUDED.direction,
	amount_cents    = EXCLUDED.amount_cents,
	currency        = EXCLUDED.currency,
	counterparty    = EXCLUDED.counterparty,
	category        = EXCLUDED.category,
	source          = EXCLUDED.source,
	internal_transfer = EXCLUDED.internal_transfer,
	duplicate_of    = EXCLUDED.duplicate_of,
	format_id       = EXCLUDED.format_id,
	confidence      = EXCLUDED.confidence,
	email_date      = EXCLUDED.email_date`)
	if err != nil {
		return fmt.Errorf("db: prepare transaction upsert: %w", err)
	}
	defer stmt.Close()

	for _, t := range txs {
		currency := t.Currency
		if currency == "" {
			currency = agent.DefaultCurrency
		}
		if _, err := stmt.ExecContext(ctx,
			t.ID, t.EmailID, t.Direction, t.AmountCents, currency, nullable(t.Counterparty),
			nullable(t.Category), nullable(t.Source), t.InternalTransfer, nullable(t.DuplicateOf),
			nullable(t.FormatID), t.Confidence, t.EmailDate); err != nil {
			return fmt.Errorf("db: upsert transaction %s: %w", t.ID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: commit transactions batch: %w", err)
	}
	committed = true
	return nil
}

// Filter narrows ListTransactions.
type Filter struct {
	// ExcludeInternal drops the movements between the user's own accounts.
	ExcludeInternal bool
	// ExcludeDuplicate drops the rows that repeat an earlier movement.
	ExcludeDuplicate bool
	// Limit caps the returned rows; 0 means no limit.
	Limit int
}

// ListTransactions returns the stored transactions, newest email first. The
// email sender and subject are read from the source message through email_id,
// because the transactions table keeps only the movement itself.
func (s *Store) ListTransactions(ctx context.Context, filter Filter) ([]agent.Transaction, error) {
	query := `
SELECT t.id, t.email_id, COALESCE(m.from_addr, ''), COALESCE(m.subject, ''),
	t.email_date, t.direction, t.amount_cents, t.currency,
	COALESCE(t.counterparty, ''), COALESCE(t.category, ''), COALESCE(t.source, ''),
	t.confidence, t.internal_transfer, COALESCE(t.duplicate_of, ''), COALESCE(t.format_id, '')
FROM transactions t
LEFT JOIN messages m ON m.id = t.email_id`
	var conditions []string
	var args []any
	if filter.ExcludeInternal {
		conditions = append(conditions, "t.internal_transfer = false")
	}
	if filter.ExcludeDuplicate {
		conditions = append(conditions, "t.duplicate_of IS NULL")
	}
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += " ORDER BY t.email_date DESC, t.id"
	if filter.Limit > 0 {
		args = append(args, filter.Limit)
		query += fmt.Sprintf(" LIMIT $%d", len(args))
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("db: list transactions: %w", err)
	}
	defer rows.Close()

	txs := make([]agent.Transaction, 0)
	for rows.Next() {
		var t agent.Transaction
		if err := rows.Scan(&t.ID, &t.EmailID, &t.EmailFrom, &t.EmailSubject,
			&t.EmailDate, &t.Direction, &t.AmountCents, &t.Currency,
			&t.Counterparty, &t.Category, &t.Source,
			&t.Confidence, &t.InternalTransfer, &t.DuplicateOf, &t.FormatID); err != nil {
			return nil, fmt.Errorf("db: scan transaction: %w", err)
		}
		txs = append(txs, t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("db: list transactions: %w", err)
	}
	return txs, nil
}

// HasAnyTransaction reports whether the transactions table has at least one
// row. The boot import uses it to run only on the first database start.
func (s *Store) HasAnyTransaction(ctx context.Context) bool {
	var exists bool
	if err := s.db.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM transactions)").Scan(&exists); err != nil {
		return false
	}
	return exists
}

// nullable maps an empty string to SQL NULL, so the optional columns stay
// absent instead of becoming empty text.
func nullable(value string) any {
	if value == "" {
		return nil
	}
	return value
}
