package db_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"finance-agent/internal/agent"
	"finance-agent/internal/db"
	"finance-agent/internal/store"
)

// openSQLiteStore opens and migrates a SQLite database at path and returns its
// store. The tests call it twice on the same path where they need a reopen,
// which is what a redeploy of the single file does.
func openSQLiteStore(t *testing.T, path string) (*db.Store, *sql.DB) {
	t.Helper()

	sqlDB, err := db.Open(path, db.DialectSQLite)
	if err != nil {
		t.Fatalf("db.Open(%s, sqlite) error = %v", path, err)
	}
	t.Cleanup(func() { sqlDB.Close() })

	if err := db.Migrate(context.Background(), sqlDB, db.DialectSQLite); err != nil {
		t.Fatalf("db.Migrate(sqlite) error = %v", err)
	}
	return db.NewStore(sqlDB, db.DialectSQLite), sqlDB
}

// sqlitePath is a fresh SQLite file inside the test's temporary directory.
func sqlitePath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "mantaraya.db")
}

// TestSQLiteMigrateIsIdempotent covers the SQLite schema: a repeated run
// applies nothing, schema_migrations stays at version 1, and the columns carry
// the SQLite types the store converts to (unix seconds for the dates, 0/1 for
// the flags).
func TestSQLiteMigrateIsIdempotent(t *testing.T) {
	_, sqlDB := openSQLiteStore(t, sqlitePath(t))
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		if err := db.Migrate(ctx, sqlDB, db.DialectSQLite); err != nil {
			t.Fatalf("db.Migrate() rerun %d error = %v, want nil", i+2, err)
		}
	}

	var count, minVersion, maxVersion int
	if err := sqlDB.QueryRowContext(ctx,
		"SELECT count(*), min(version), max(version) FROM schema_migrations").
		Scan(&count, &minVersion, &maxVersion); err != nil {
		t.Fatalf("read schema_migrations: %v", err)
	}
	if count != 1 || minVersion != 1 || maxVersion != 1 {
		t.Fatalf("schema_migrations = (count %d, min %d, max %d), want exactly version 1",
			count, minVersion, maxVersion)
	}

	for table, columns := range map[string]map[string]string{
		"messages": {
			"id": "TEXT", "thread_id": "TEXT", "from_addr": "TEXT", "subject": "TEXT",
			"body_text": "TEXT", "date": "INTEGER", "created_at": "INTEGER",
		},
		"transactions": {
			"id": "TEXT", "email_id": "TEXT", "direction": "TEXT", "amount_cents": "INTEGER",
			"currency": "TEXT", "counterparty": "TEXT", "category": "TEXT", "source": "TEXT",
			"internal_transfer": "INTEGER", "duplicate_of": "TEXT", "format_id": "TEXT",
			"confidence": "REAL", "email_date": "INTEGER", "created_at": "INTEGER",
		},
		"schema_migrations": {"version": "INTEGER", "applied_at": "INTEGER"},
	} {
		found := declaredTypes(t, sqlDB, table)
		for column, want := range columns {
			if got, ok := found[column]; !ok {
				t.Fatalf("column %s.%s is missing after migration (have %v)", table, column, found)
			} else if got != want {
				t.Fatalf("column %s.%s type = %q, want %q", table, column, got, want)
			}
		}
	}
}

// declaredTypes reads the declared type of every column of table through
// pragma_table_info, which is how SQLite reports its own schema.
func declaredTypes(t *testing.T, sqlDB *sql.DB, table string) map[string]string {
	t.Helper()

	rows, err := sqlDB.Query("SELECT name, type FROM pragma_table_info('" + table + "')")
	if err != nil {
		t.Fatalf("read the columns of %s: %v", table, err)
	}
	defer rows.Close()

	found := map[string]string{}
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			t.Fatalf("scan a column of %s: %v", table, err)
		}
		found[name] = typ
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the columns of %s: %v", table, err)
	}
	return found
}

// TestSQLiteMessageRoundtripAndDedup covers the message half of the SQLite
// store: an upsert by ID replaces the row, the dates round-trip as unix seconds
// in the original time zone, the windows and the limit keep their order, and
// MessageExists answers the cross-restart dedup after reopening the file.
func TestSQLiteMessageRoundtripAndDedup(t *testing.T) {
	path := sqlitePath(t)
	st, sqlDB := openSQLiteStore(t, path)
	ctx := context.Background()

	// The subscription date is not UTC: the stored unix seconds must keep the
	// same instant, not the same wall clock.
	lima := time.FixedZone("PET", -5*60*60)
	m1 := store.Message{
		ID:       "m1",
		ThreadID: "t1",
		From:     "Yape <notificaciones@yape.pe>",
		Subject:  "Pago Yape",
		Date:     time.Date(2026, 12, 2, 10, 0, 0, 0, lima),
		BodyText: "Yapeaste S/ 120.00 a Maria Torres",
	}
	m2 := store.Message{
		ID:      "m2",
		From:    "newsletter@example.test",
		Subject: "Weekly digest",
		Date:    time.Date(2026, 12, 5, 8, 30, 0, 0, lima),
	}
	for _, msg := range []store.Message{m1, m2} {
		if err := st.UpsertMessage(ctx, msg); err != nil {
			t.Fatalf("UpsertMessage(%s) error = %v", msg.ID, err)
		}
	}

	m1.Subject = "Pago Yape corregido"
	if err := st.UpsertMessage(ctx, m1); err != nil {
		t.Fatalf("second UpsertMessage(m1) error = %v", err)
	}

	messages, err := st.ListMessages(ctx, time.Time{}, 0)
	if err != nil {
		t.Fatalf("ListMessages() error = %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("ListMessages() returned %d messages, want 2: %#v", len(messages), messages)
	}
	if messages[0].ID != "m2" || messages[1].ID != "m1" {
		t.Fatalf("ListMessages() order = [%s %s], want [m2 m1] (newest first)",
			messages[0].ID, messages[1].ID)
	}
	if messages[1].Subject != "Pago Yape corregido" || messages[1].ThreadID != "t1" ||
		messages[1].BodyText != m1.BodyText {
		t.Fatalf("m1 = %#v, want the upserted subject and the thread and body roundtrip", messages[1])
	}
	if !messages[1].Date.Equal(m1.Date) {
		t.Fatalf("m1 date = %v, want the same instant as %v", messages[1].Date, m1.Date)
	}
	if !messages[0].Date.Equal(m2.Date) {
		t.Fatalf("m2 date = %v, want the same instant as %v", messages[0].Date, m2.Date)
	}

	// The date column itself is integer unix seconds, not text and not a
	// fractional value: the mapping decides the format.
	var stored int64
	if err := sqlDB.QueryRowContext(ctx, "SELECT date FROM messages WHERE id = 'm1'").Scan(&stored); err != nil {
		t.Fatalf("read the raw date column: %v", err)
	}
	if want := m1.Date.Unix(); stored != want {
		t.Fatalf("stored date = %d, want the unix seconds %d", stored, want)
	}

	if !st.MessageExists(ctx, "m1") {
		t.Fatal("MessageExists(m1) = false, want true")
	}
	if st.MessageExists(ctx, "missing") {
		t.Fatal("MessageExists(missing) = true, want false")
	}

	since, err := st.ListMessages(ctx, time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC), 0)
	if err != nil {
		t.Fatalf("ListMessages(since) error = %v", err)
	}
	if len(since) != 1 || since[0].ID != "m2" {
		t.Fatalf("ListMessages(since 2026-12-04) = %#v, want only m2", since)
	}

	limited, err := st.ListMessages(ctx, time.Time{}, 1)
	if err != nil {
		t.Fatalf("ListMessages(limit) error = %v", err)
	}
	if len(limited) != 1 || limited[0].ID != "m2" {
		t.Fatalf("ListMessages(limit 1) = %#v, want only the newest m2", limited)
	}

	// Reopening the same file is a redeploy: the rows and their instants must
	// still be there.
	sqlDB.Close()
	reopened, _ := openSQLiteStore(t, path)
	again, err := reopened.ListMessages(ctx, time.Time{}, 0)
	if err != nil {
		t.Fatalf("ListMessages() after reopening the file error = %v", err)
	}
	if len(again) != 2 || again[1].ID != "m1" || !again[1].Date.Equal(m1.Date) {
		t.Fatalf("messages after reopening the file = %#v, want the same two rows", again)
	}
}

// TestSQLiteTransactionRoundtripAndFilters covers the transaction half of the
// SQLite store: the batch is idempotent, the email date keeps its instant, the
// email columns come from the joined message, the boolean round-trips as 0/1
// and the filters and the limit behave like the PostgreSQL ones.
func TestSQLiteTransactionRoundtripAndFilters(t *testing.T) {
	st, sqlDB := openSQLiteStore(t, sqlitePath(t))
	ctx := context.Background()

	if st.HasAnyTransaction(ctx) {
		t.Fatal("HasAnyTransaction() = true on an empty table, want false")
	}

	lima := time.FixedZone("PET", -5*60*60)
	if err := st.UpsertMessage(ctx, store.Message{
		ID:      "m-food",
		From:    "notificaciones@yape.pe",
		Subject: "Yapeaste S/ 120.00 a Maria Torres",
		Date:    time.Date(2026, 12, 10, 10, 0, 0, 0, lima),
	}); err != nil {
		t.Fatalf("UpsertMessage() error = %v", err)
	}

	txs := []agent.Transaction{
		{
			ID:           "tx-food",
			EmailID:      "m-food",
			EmailFrom:    "ignored-by-the-read",
			EmailSubject: "ignored-by-the-read",
			EmailDate:    time.Date(2026, 12, 10, 10, 0, 0, 0, lima),
			Direction:    agent.DirectionExpense,
			AmountCents:  12000,
			Currency:     "PEN",
			Counterparty: "Maria Torres",
			Category:     "food",
			Source:       "yape",
			Confidence:   0.98,
			FormatID:     "yape-yapeaste",
		},
		{
			ID:          "tx-salary",
			EmailID:     "m-salary",
			EmailDate:   time.Date(2026, 12, 12, 8, 0, 0, 0, lima),
			Direction:   agent.DirectionIncome,
			AmountCents: 150000,
			Currency:    "PEN",
			Category:    "salary",
			Source:      "bank",
			Confidence:  0.95,
		},
		{
			ID:               "tx-internal",
			EmailID:          "m-internal",
			EmailDate:        time.Date(2026, 12, 11, 9, 0, 0, 0, lima),
			Direction:        agent.DirectionExpense,
			AmountCents:      9000,
			Currency:         "PEN",
			Counterparty:     "Diego Andia",
			Category:         "transfer",
			Source:           "yape",
			Confidence:       0.98,
			InternalTransfer: true,
		},
		{
			ID:           "tx-duplicate",
			EmailID:      "m-duplicate",
			EmailDate:    time.Date(2026, 12, 9, 9, 0, 0, 0, lima),
			Direction:    agent.DirectionExpense,
			AmountCents:  2000,
			Currency:     "PEN",
			Counterparty: "Juan Perez",
			Category:     "other",
			Source:       "yape",
			Confidence:   0.9,
			DuplicateOf:  "tx-food",
		},
	}

	for run := 0; run < 2; run++ {
		if err := st.UpsertTransactions(ctx, txs); err != nil {
			t.Fatalf("UpsertTransactions() run %d error = %v", run+1, err)
		}
	}
	if !st.HasAnyTransaction(ctx) {
		t.Fatal("HasAnyTransaction() = false after the upserts, want true")
	}

	all, err := st.ListTransactions(ctx, db.Filter{})
	if err != nil {
		t.Fatalf("ListTransactions() error = %v", err)
	}
	if len(all) != 4 {
		t.Fatalf("ListTransactions() returned %d rows after two identical runs, want 4: %#v", len(all), all)
	}
	wantOrder := []string{"tx-salary", "tx-internal", "tx-food", "tx-duplicate"}
	if got := idsOf(all); fmt.Sprint(got) != fmt.Sprint(wantOrder) {
		t.Fatalf("ListTransactions() order = %v, want %v", got, wantOrder)
	}

	food := all[2]
	if food.EmailFrom != "notificaciones@yape.pe" || food.EmailSubject != "Yapeaste S/ 120.00 a Maria Torres" {
		t.Fatalf("tx-food email columns = (%q, %q), want the joined message values",
			food.EmailFrom, food.EmailSubject)
	}
	if food.AmountCents != 12000 || food.Currency != "PEN" || food.Counterparty != "Maria Torres" ||
		food.Category != "food" || food.Source != "yape" || food.FormatID != "yape-yapeaste" ||
		food.Direction != agent.DirectionExpense {
		t.Fatalf("tx-food roundtrip = %#v, want every stored column", food)
	}
	if !food.EmailDate.Equal(txs[0].EmailDate) {
		t.Fatalf("tx-food email_date = %v, want the same instant as %v", food.EmailDate, txs[0].EmailDate)
	}
	if food.Confidence < 0.97 || food.Confidence > 0.99 {
		t.Fatalf("tx-food confidence = %v, want ~0.98", food.Confidence)
	}
	if !all[1].InternalTransfer {
		t.Fatal("tx-internal lost its internal_transfer flag")
	}
	if all[3].DuplicateOf != "tx-food" {
		t.Fatalf("tx-duplicate duplicate_of = %q, want tx-food", all[3].DuplicateOf)
	}

	for _, tc := range []struct {
		name   string
		filter db.Filter
		want   []string
	}{
		{name: "exclude internal", filter: db.Filter{ExcludeInternal: true},
			want: []string{"tx-salary", "tx-food", "tx-duplicate"}},
		{name: "exclude duplicates", filter: db.Filter{ExcludeDuplicate: true},
			want: []string{"tx-salary", "tx-internal", "tx-food"}},
		{name: "exclude both", filter: db.Filter{ExcludeInternal: true, ExcludeDuplicate: true},
			want: []string{"tx-salary", "tx-food"}},
		{name: "limit", filter: db.Filter{Limit: 2},
			want: []string{"tx-salary", "tx-internal"}},
	} {
		got, err := st.ListTransactions(ctx, tc.filter)
		if err != nil {
			t.Fatalf("ListTransactions(%s) error = %v", tc.name, err)
		}
		if fmt.Sprint(idsOf(got)) != fmt.Sprint(tc.want) {
			t.Fatalf("ListTransactions(%s) ids = %v, want %v", tc.name, idsOf(got), tc.want)
		}
	}

	// The flag and the date are stored as SQLite integers, so a dashboard or a
	// backup tool reading the file directly sees 0/1 and unix seconds.
	var internal, emailDate int64
	if err := sqlDB.QueryRowContext(ctx,
		"SELECT internal_transfer, email_date FROM transactions WHERE id = 'tx-internal'").
		Scan(&internal, &emailDate); err != nil {
		t.Fatalf("read the raw flag and date columns: %v", err)
	}
	if internal != 1 {
		t.Fatalf("stored internal_transfer = %d, want 1", internal)
	}
	if want := txs[2].EmailDate.Unix(); emailDate != want {
		t.Fatalf("stored email_date = %d, want the unix seconds %d", emailDate, want)
	}
}

// TestSQLiteImportCSV covers the one-time import into SQLite: every CSV row is
// stored, a second import changes nothing, and a missing file stays an error.
func TestSQLiteImportCSV(t *testing.T) {
	st, _ := openSQLiteStore(t, sqlitePath(t))
	ctx := context.Background()

	path := filepath.Join(t.TempDir(), "transactions.csv")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	txs := []agent.Transaction{
		{
			ID:           "tx-1",
			EmailFrom:    "notificaciones@yape.pe",
			EmailSubject: "Yape: pagaste S/ 25.00",
			EmailDate:    time.Date(2026, 12, 1, 10, 30, 0, 0, time.UTC),
			Direction:    agent.DirectionExpense,
			AmountCents:  2500,
			Currency:     "PEN",
			Counterparty: "Juan Perez",
			Category:     "transfer",
			Source:       "yape",
			Confidence:   0.9,
		},
		{
			ID:          "tx-2",
			EmailDate:   time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC),
			Direction:   agent.DirectionIncome,
			AmountCents: 150000,
			Currency:    "PEN",
			Category:    "salary",
			Source:      "bank",
			Confidence:  0.95,
		},
	}
	if err := agent.WriteCSV(f, txs); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close %s: %v", path, err)
	}

	for run := 0; run < 2; run++ {
		n, err := db.ImportCSV(ctx, st, path)
		if err != nil {
			t.Fatalf("ImportCSV() run %d error = %v", run+1, err)
		}
		if n != len(txs) {
			t.Fatalf("ImportCSV() run %d imported %d rows, want %d", run+1, n, len(txs))
		}
	}

	stored, err := st.ListTransactions(ctx, db.Filter{})
	if err != nil {
		t.Fatalf("ListTransactions() error = %v", err)
	}
	if len(stored) != len(txs) {
		t.Fatalf("imported rows = %d after two runs, want %d", len(stored), len(txs))
	}

	if _, err := db.ImportCSV(ctx, st, filepath.Join(t.TempDir(), "missing.csv")); err == nil {
		t.Fatal("ImportCSV(missing file) error = nil, want an error")
	}
}
