// Package db persists the fetched messages and the classified transactions in
// PostgreSQL or SQLite. It is the source of truth of a deployment with
// DATABASE_URL or FINANCE_AGENT_DB_PATH set; without either the commands keep
// using the JSON message store and the transactions CSV.
//
// One Store serves both engines. The statements are written with ? placeholders
// and translated for PostgreSQL, the schema lives in per-dialect migration
// lists, and the date and boolean columns are converted at the edges:
// PostgreSQL keeps timestamptz and boolean, SQLite stores integer unix seconds
// and 0/1.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	_ "github.com/lib/pq"  // registers the "postgres" driver
	_ "modernc.org/sqlite" // registers the pure-Go "sqlite" driver

	"finance-agent/internal/agent"
	"finance-agent/internal/store"
)

// Dialect names the storage engines the package talks to.
const (
	// DialectPostgres is PostgreSQL, the DATABASE_URL mode.
	DialectPostgres = "pg"
	// DialectSQLite is the SQLite file of the FINANCE_AGENT_DB_PATH mode.
	DialectSQLite = "sqlite"
)

// drivers maps a dialect onto the database/sql driver that serves it.
var drivers = map[string]string{
	DialectPostgres: "postgres",
	DialectSQLite:   "sqlite",
}

// Open opens the database of dialect at target and verifies it answers: target
// is a PostgreSQL DSN, or the SQLite file path (or DSN) of the volume. The
// caller owns the returned handle and closes it.
func Open(target string, dialect string) (*sql.DB, error) {
	if strings.TrimSpace(target) == "" {
		return nil, errors.New("db: the database target is empty")
	}
	driver, ok := drivers[dialect]
	if !ok {
		return nil, fmt.Errorf("db: unknown dialect %q", dialect)
	}
	sqlDB, err := sql.Open(driver, target)
	if err != nil {
		return nil, fmt.Errorf("db: open: %w", err)
	}
	if dialect == DialectSQLite {
		// SQLite takes one writer at a time. A single pooled connection makes a
		// webhook write wait for a running scheduler upsert instead of failing
		// with a lock error, and this agent is a single low-traffic process.
		sqlDB.SetMaxOpenConns(1)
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
	db      *sql.DB
	dialect string
}

// NewStore wraps an open database handle. The dialect must be the one the handle
// was opened with: it selects the placeholder style and the conversion of the
// date and boolean columns.
func NewStore(sqlDB *sql.DB, dialect string) *Store {
	return &Store{db: sqlDB, dialect: dialect}
}

// Close closes the underlying handle.
func (s *Store) Close() error {
	return s.db.Close()
}

// bind returns query with the placeholders of the store's dialect. Every
// statement of this package is written with ?, which SQLite and the literal
// reads keep; PostgreSQL wants $1..$n in argument order. The SQL of this
// package carries no ? inside a literal, so one pass is enough.
func (s *Store) bind(query string) string {
	return bindQuery(s.dialect, query)
}

// bindQuery returns query in the placeholder style of dialect.
func bindQuery(dialect, query string) string {
	if dialect != DialectPostgres {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 8)
	n := 0
	for i := 0; i < len(query); i++ {
		if query[i] != '?' {
			b.WriteByte(query[i])
			continue
		}
		n++
		b.WriteByte('$')
		b.WriteString(strconv.Itoa(n))
	}
	return b.String()
}

// timeArg converts a timestamp for the store: PostgreSQL keeps its timestamptz,
// SQLite keeps the whole unix seconds of its INTEGER date columns, which are
// second-precision email dates.
func (s *Store) timeArg(t time.Time) any {
	if s.dialect == DialectSQLite {
		return t.Unix()
	}
	return t
}

// boolArg converts a flag for the store: PostgreSQL takes its native boolean,
// SQLite the 0/1 of its INTEGER columns.
func (s *Store) boolArg(v bool) any {
	if s.dialect != DialectSQLite {
		return v
	}
	if v {
		return int64(1)
	}
	return int64(0)
}

// scanTime reads a date column of either schema: PostgreSQL returns a
// timestamptz as time.Time, SQLite the integer unix seconds it stores. Both map
// onto the same instant.
type scanTime struct {
	dst *time.Time
}

// Scan stores the column value at the address the store passed to Scan.
func (t scanTime) Scan(src any) error {
	switch value := src.(type) {
	case time.Time:
		*t.dst = value
	case int64:
		*t.dst = time.Unix(value, 0).UTC()
	default:
		return fmt.Errorf("db: cannot read a date column of type %T", src)
	}
	return nil
}

// scanBool reads a flag column of either schema: PostgreSQL returns a boolean,
// SQLite the 0/1 integer of its column.
type scanBool struct {
	dst *bool
}

// Scan stores the column value at the address the store passed to Scan.
func (b scanBool) Scan(src any) error {
	switch value := src.(type) {
	case bool:
		*b.dst = value
	case int64:
		if value != 0 && value != 1 {
			return fmt.Errorf("db: cannot read the boolean value %d, want 0 or 1", value)
		}
		*b.dst = value == 1
	default:
		return fmt.Errorf("db: cannot read a boolean column of type %T", src)
	}
	return nil
}

// UpsertMessage stores msg by its primary key, replacing the stored row when
// the ID already exists, so re-fetching or re-ingesting the same message is
// idempotent.
func (s *Store) UpsertMessage(ctx context.Context, msg store.Message) error {
	_, err := s.db.ExecContext(ctx, s.bind(`
INSERT INTO messages (id, thread_id, from_addr, subject, body_text, date)
VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (id) DO UPDATE SET
	thread_id = EXCLUDED.thread_id,
	from_addr = EXCLUDED.from_addr,
	subject   = EXCLUDED.subject,
	body_text = EXCLUDED.body_text,
	date      = EXCLUDED.date`),
		msg.ID, nullable(msg.ThreadID), msg.From, nullable(msg.Subject), nullable(msg.BodyText),
		s.timeArg(msg.Date))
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
		s.bind("SELECT EXISTS (SELECT 1 FROM messages WHERE id = ?)"), id).Scan(scanBool{dst: &exists}); err != nil {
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
		args = append(args, s.timeArg(since))
		query += " WHERE date >= ?"
	}
	query += " ORDER BY date DESC, id"
	if limit > 0 {
		args = append(args, limit)
		query += " LIMIT ?"
	}

	rows, err := s.db.QueryContext(ctx, s.bind(query), args...)
	if err != nil {
		return nil, fmt.Errorf("db: list messages: %w", err)
	}
	defer rows.Close()

	messages := make([]store.Message, 0)
	for rows.Next() {
		var msg store.Message
		if err := rows.Scan(&msg.ID, &msg.ThreadID, &msg.From, &msg.Subject, &msg.BodyText,
			scanTime{dst: &msg.Date}); err != nil {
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

	stmt, err := tx.PrepareContext(ctx, s.bind(`
INSERT INTO transactions (id, email_id, direction, amount_cents, currency, counterparty,
	category, source, internal_transfer, duplicate_of, format_id, confidence, email_date)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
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
	email_date      = EXCLUDED.email_date`))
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
			nullable(t.Category), nullable(t.Source), s.boolArg(t.InternalTransfer), nullable(t.DuplicateOf),
			nullable(t.FormatID), t.Confidence, s.timeArg(t.EmailDate)); err != nil {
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
		conditions = append(conditions, "t.internal_transfer = ?")
		args = append(args, s.boolArg(false))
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
		query += " LIMIT ?"
	}

	rows, err := s.db.QueryContext(ctx, s.bind(query), args...)
	if err != nil {
		return nil, fmt.Errorf("db: list transactions: %w", err)
	}
	defer rows.Close()

	txs := make([]agent.Transaction, 0)
	for rows.Next() {
		var t agent.Transaction
		if err := rows.Scan(&t.ID, &t.EmailID, &t.EmailFrom, &t.EmailSubject,
			scanTime{dst: &t.EmailDate}, &t.Direction, &t.AmountCents, &t.Currency,
			&t.Counterparty, &t.Category, &t.Source,
			&t.Confidence, scanBool{dst: &t.InternalTransfer}, &t.DuplicateOf, &t.FormatID); err != nil {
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
		"SELECT EXISTS (SELECT 1 FROM transactions)").Scan(scanBool{dst: &exists}); err != nil {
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
