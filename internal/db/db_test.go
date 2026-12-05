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
	"finance-agent/internal/db/dbtest"
	"finance-agent/internal/store"
)

// testDatabase is the database of this package inside the shared container.
const testDatabase = "finance_agent_test"

var (
	testDSN      string
	testSetupErr error
)

// TestMain provisions the shared PostgreSQL container once. A failure is kept
// in testSetupErr so every test skips with the real reason instead of failing
// the package.
func TestMain(m *testing.M) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	testDSN, testSetupErr = dbtest.Ensure(ctx, testDatabase)
	cancel()
	os.Exit(m.Run())
}

// openTestStore opens the migrated test database and clears the two tables, so
// every test starts from a known state. Tests of this package run sequentially.
func openTestStore(t *testing.T) (*db.Store, *sql.DB) {
	t.Helper()
	if testSetupErr != nil {
		t.Skipf("PostgreSQL integration instance unavailable: %v", testSetupErr)
	}

	sqlDB, err := db.Open(testDSN, db.DialectPostgres)
	if err != nil {
		t.Fatalf("db.Open() error = %v", err)
	}
	t.Cleanup(func() { sqlDB.Close() })

	if err := db.Migrate(context.Background(), sqlDB, db.DialectPostgres); err != nil {
		t.Fatalf("db.Migrate() error = %v", err)
	}
	if _, err := sqlDB.ExecContext(context.Background(), "TRUNCATE messages, transactions"); err != nil {
		t.Fatalf("truncate the test tables: %v", err)
	}
	return db.NewStore(sqlDB, db.DialectPostgres), sqlDB
}

// TestMigrateIsIdempotent covers the version tracking: a second and third run
// apply nothing, schema_migrations stays at version 1 and the documented
// columns exist.
func TestMigrateIsIdempotent(t *testing.T) {
	_, sqlDB := openTestStore(t)
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		if err := db.Migrate(ctx, sqlDB, db.DialectPostgres); err != nil {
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

	for table, columns := range map[string][]string{
		"messages":     {"id", "thread_id", "from_addr", "subject", "body_text", "date", "created_at"},
		"transactions": {"id", "email_id", "direction", "amount_cents", "currency", "counterparty", "category", "source", "internal_transfer", "duplicate_of", "format_id", "confidence", "email_date", "created_at"},
	} {
		for _, column := range columns {
			var found bool
			if err := sqlDB.QueryRowContext(ctx,
				`SELECT EXISTS (SELECT 1 FROM information_schema.columns
				 WHERE table_schema = current_schema() AND table_name = $1 AND column_name = $2)`,
				table, column).Scan(&found); err != nil {
				t.Fatalf("look up column %s.%s: %v", table, column, err)
			}
			if !found {
				t.Fatalf("column %s.%s is missing after migration", table, column)
			}
		}
	}
}

// TestMessageUpsertAndList covers the message roundtrip: an upsert by ID
// replaces the row instead of duplicating it, MessageExists answers for both
// states, and ListMessages applies the since window and the limit in date
// descending order.
func TestMessageUpsertAndList(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := context.Background()

	m1 := store.Message{
		ID:       "m1",
		ThreadID: "t1",
		From:     "Yape <notificaciones@yape.pe>",
		Subject:  "Pago Yape",
		Date:     time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC),
		BodyText: "Yapeaste S/ 120.00 a Maria Torres",
	}
	m2 := store.Message{
		ID:      "m2",
		From:    "newsletter@example.test",
		Subject: "Weekly digest",
		Date:    time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC),
	}
	for _, msg := range []store.Message{m1, m2} {
		if err := st.UpsertMessage(ctx, msg); err != nil {
			t.Fatalf("UpsertMessage(%s) error = %v", msg.ID, err)
		}
	}

	// The second upsert of m1 must replace it, not add a second row.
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
	if messages[1].Subject != "Pago Yape corregido" {
		t.Fatalf("m1 subject = %q, want the upserted value", messages[1].Subject)
	}
	if messages[1].ThreadID != "t1" || messages[1].BodyText != m1.BodyText {
		t.Fatalf("m1 = %#v, want the thread and body roundtrip", messages[1])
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
}

// TestUpsertTransactionsIdempotentAndFilters covers the transaction roundtrip:
// re-running the same batch changes nothing, the joined message fills the email
// columns of the page, and the filters exclude internal transfers, duplicates
// and apply the limit over the date-descending order.
func TestUpsertTransactionsIdempotentAndFilters(t *testing.T) {
	st, _ := openTestStore(t)
	ctx := context.Background()

	if st.HasAnyTransaction(ctx) {
		t.Fatal("HasAnyTransaction() = true on an empty table, want false")
	}

	// The first transaction points at a stored message, so its email columns
	// come from the messages table.
	if err := st.UpsertMessage(ctx, store.Message{
		ID:      "m-food",
		From:    "notificaciones@yape.pe",
		Subject: "Yapeaste S/ 120.00 a Maria Torres",
		Date:    time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("UpsertMessage() error = %v", err)
	}

	txs := []agent.Transaction{
		{
			ID:           "tx-food",
			EmailID:      "m-food",
			EmailFrom:    "ignored-by-the-read",
			EmailSubject: "ignored-by-the-read",
			EmailDate:    time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC),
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
			EmailDate:   time.Date(2026, 12, 12, 8, 0, 0, 0, time.UTC),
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
			EmailDate:        time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC),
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
			EmailDate:    time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC),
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
	for i, want := range wantOrder {
		if all[i].ID != want {
			t.Fatalf("ListTransactions() order = %v, want %v", idsOf(all), wantOrder)
		}
	}
	food := all[2]
	if food.EmailFrom != "notificaciones@yape.pe" || food.EmailSubject != "Yapeaste S/ 120.00 a Maria Torres" {
		t.Fatalf("tx-food email columns = (%q, %q), want the joined message values",
			food.EmailFrom, food.EmailSubject)
	}
	if food.AmountCents != 12000 || food.Currency != "PEN" || food.Counterparty != "Maria Torres" ||
		food.Category != "food" || food.Source != "yape" || food.FormatID != "yape-yapeaste" ||
		food.Direction != agent.DirectionExpense || !food.EmailDate.Equal(txs[0].EmailDate) {
		t.Fatalf("tx-food roundtrip = %#v, want every stored column", food)
	}
	if food.Confidence < 0.97 || food.Confidence > 0.99 {
		t.Fatalf("tx-food confidence = %v, want ~0.98", food.Confidence)
	}
	if all[1].InternalTransfer != true {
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
}

// TestImportCSV covers the one-time migration helper: every CSV row is stored,
// a second import of the same file changes nothing, and a missing file is an
// error instead of a silent zero.
func TestImportCSV(t *testing.T) {
	st, _ := openTestStore(t)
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

// idsOf returns the transaction IDs in slice order.
func idsOf(txs []agent.Transaction) []string {
	ids := make([]string, len(txs))
	for i, tx := range txs {
		ids[i] = tx.ID
	}
	return ids
}
