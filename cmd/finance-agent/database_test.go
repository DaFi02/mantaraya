package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"finance-agent/internal/agent"
	"finance-agent/internal/config"
	"finance-agent/internal/db"
	"finance-agent/internal/db/dbtest"
	"finance-agent/internal/store"
)

// wiringDatabase is the database this package's dual-mode tests share inside
// the podman test container. It is separate from the databases of the other
// packages, so the parallel `go test ./...` packages cannot truncate each
// other's rows.
const wiringDatabase = "finance_agent_wiring"

// openWiringDatabase provisions the test database and returns its store and
// DSN. Without podman the test skips with the real reason.
func openWiringDatabase(t *testing.T) (*db.Store, string) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	dsn, err := dbtest.Ensure(ctx, wiringDatabase)
	cancel()
	if err != nil {
		t.Skipf("PostgreSQL integration instance unavailable: %v", err)
	}

	sqlDB, err := db.Open(dsn, db.DialectPostgres)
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
	return db.NewStore(sqlDB, db.DialectPostgres), dsn
}

// writeTransactionCSV stores txs as <dataDir>/transactions.csv.
func writeTransactionCSV(t *testing.T, dataDir string, txs []agent.Transaction) {
	t.Helper()
	f, err := os.Create(filepath.Join(dataDir, "transactions.csv"))
	if err != nil {
		t.Fatalf("create transactions.csv: %v", err)
	}
	defer f.Close()
	if err := agent.WriteCSV(f, txs); err != nil {
		t.Fatalf("write transactions.csv: %v", err)
	}
}

// TestServePageReadsDatabase covers the dual-mode page wiring: with
// FINANCE_AGENT_DATABASE_URL set, serve renders the transactions of PostgreSQL
// and never the transactions.csv left on disk.
func TestServePageReadsDatabase(t *testing.T) {
	dbStore, dsn := openWiringDatabase(t)
	ctx := context.Background()

	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	t.Setenv("FINANCE_AGENT_DATABASE_URL", dsn)
	// The CSV is a leftover of the file mode: it must not leak into the page.
	writeIngestTransactions(t, dataDir)

	if err := dbStore.UpsertTransactions(ctx, []agent.Transaction{{
		ID:           "tx-db",
		EmailID:      "m-db",
		EmailDate:    time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC),
		Direction:    agent.DirectionIncome,
		AmountCents:  9900,
		Currency:     "PEN",
		Counterparty: "Database counterparty",
		Category:     "salary",
		Source:       "bank",
		Confidence:   0.98,
	}}); err != nil {
		t.Fatalf("UpsertTransactions() error = %v", err)
	}

	cfg, err := config.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	if !cfg.HasDatabase {
		t.Fatal("HasDatabase = false with FINANCE_AGENT_DATABASE_URL set")
	}

	var warnings bytes.Buffer
	pageStore := openDatabase(cfg, io.Discard, &warnings)
	if pageStore == nil {
		t.Fatalf("openDatabase() = nil, want the configured store (warnings %q)", warnings.String())
	}
	defer pageStore.Close()

	rec := httptest.NewRecorder()
	serveHandlerWithDB(cfg, pageStore).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("page status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Database counterparty") {
		t.Fatalf("page body =\n%s\nwant the transaction stored in PostgreSQL", body)
	}
	if strings.Contains(body, "Abono de haberes") {
		t.Fatalf("page body =\n%s\nwant the transactions.csv row left out in database mode", body)
	}
}

// TestServeFallsBackToFileModeOnDatabaseOutage covers the resilience rule: an
// unreachable database logs a warning and serve keeps rendering the CSV instead
// of failing.
func TestServeFallsBackToFileModeOnDatabaseOutage(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	// Port 1 is closed, so the connection fails immediately.
	t.Setenv("FINANCE_AGENT_DATABASE_URL", "postgres://postgres:pg@127.0.0.1:1/test?sslmode=disable&connect_timeout=1")
	writeIngestTransactions(t, dataDir)

	cfg, err := config.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}

	var warnings bytes.Buffer
	if dbStore := openDatabase(cfg, io.Discard, &warnings); dbStore != nil {
		dbStore.Close()
		t.Fatal("openDatabase() opened a database on a closed port")
	}
	for _, want := range []string{"WARN", "file mode"} {
		if !strings.Contains(warnings.String(), want) {
			t.Fatalf("warnings = %q, want it to contain %q", warnings.String(), want)
		}
	}

	rec := httptest.NewRecorder()
	serveHandler(cfg).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("page status = %d, want %d", rec.Code, http.StatusOK)
	}
	if !strings.Contains(rec.Body.String(), "Abono de haberes") {
		t.Fatalf("page body =\n%s\nwant the CSV fallback", rec.Body.String())
	}
}

// TestBootImportsCSVOnce covers the one-time import: the first database-mode
// command imports data/transactions.csv, and a later run with a different CSV
// does not touch the database again.
func TestBootImportsCSVOnce(t *testing.T) {
	dbStore, dsn := openWiringDatabase(t)
	ctx := context.Background()

	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	t.Setenv("FINANCE_AGENT_DATABASE_URL", dsn)
	writeTransactionCSV(t, dataDir, []agent.Transaction{{
		ID:           "tx-imported",
		EmailFrom:    "alertas@bcp.com.pe",
		EmailSubject: "Abono de haberes",
		EmailDate:    time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC),
		Direction:    agent.DirectionIncome,
		AmountCents:  150000,
		Currency:     "PEN",
		Category:     "salary",
		Source:       "bank",
		Confidence:   0.95,
	}})

	var stdout, stderr bytes.Buffer
	if err := run([]string{"report"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(report) error = %v, stderr = %q", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "imported 1 transactions from") {
		t.Fatalf("report stdout = %q, want the one-time import line", stdout.String())
	}

	imported, err := dbStore.ListTransactions(ctx, db.Filter{})
	if err != nil {
		t.Fatalf("ListTransactions() error = %v", err)
	}
	if len(imported) != 1 || imported[0].ID != "tx-imported" {
		t.Fatalf("imported transactions = %#v, want only tx-imported", imported)
	}

	// A later boot sees a transaction and must not import the changed CSV.
	writeTransactionCSV(t, dataDir, []agent.Transaction{{
		ID:          "tx-not-imported",
		EmailDate:   time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC),
		Direction:   agent.DirectionExpense,
		AmountCents: 100,
		Currency:    "PEN",
		Confidence:  0.5,
	}})
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"report"}, &stdout, &stderr); err != nil {
		t.Fatalf("second run(report) error = %v, stderr = %q", err, stderr.String())
	}

	after, err := dbStore.ListTransactions(ctx, db.Filter{})
	if err != nil {
		t.Fatalf("ListTransactions() error = %v", err)
	}
	if len(after) != 1 || after[0].ID != "tx-imported" {
		t.Fatalf("transactions after the second boot = %#v, want the import to be skipped", after)
	}
}

// TestFetchWritesMessagesToDatabase covers the fetch half of the database mode:
// the fetched messages land in PostgreSQL, no messages.json is written, and a
// second fetch still resumes from the stored IDs.
func TestFetchWritesMessagesToDatabase(t *testing.T) {
	dbStore, dsn := openWiringDatabase(t)
	ctx := context.Background()

	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	t.Setenv("FINANCE_AGENT_DATABASE_URL", dsn)

	var gets int
	stubFetchSeams(t, fakeGmailService(t, &gets))

	var stdout, stderr bytes.Buffer
	if err := run([]string{"fetch", "-max-results", "2"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(fetch) error = %v, stderr = %q", err, stderr.String())
	}
	if got, want := stdout.String(), "fetched 2 new messages (0 skipped, 0 errors)\n"; got != want {
		t.Fatalf("first run stdout = %q, want %q", got, want)
	}

	stored, err := dbStore.ListMessages(ctx, time.Time{}, 0)
	if err != nil {
		t.Fatalf("ListMessages() error = %v", err)
	}
	if len(stored) != 2 {
		t.Fatalf("database has %d messages, want 2", len(stored))
	}

	stdout.Reset()
	if err := run([]string{"fetch", "-max-results", "2"}, &stdout, &stderr); err != nil {
		t.Fatalf("second run(fetch) error = %v, stderr = %q", err, stderr.String())
	}
	if got, want := stdout.String(), "fetched 0 new messages (2 skipped, 0 errors)\n"; got != want {
		t.Fatalf("second run stdout = %q, want %q", got, want)
	}
	if gets != 2 {
		t.Fatalf("messages.get requests = %d, want 2 (nothing re-fetched)", gets)
	}
}

// TestAnalyzeReadsDatabaseAndWritesDatabase covers the analyze half of the
// database mode: the messages come from PostgreSQL, the extracted transactions
// are upserted there and no transactions.csv is written.
func TestAnalyzeReadsDatabaseAndWritesDatabase(t *testing.T) {
	dbStore, dsn := openWiringDatabase(t)
	ctx := context.Background()

	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	t.Setenv("FINANCE_AGENT_DATABASE_URL", dsn)
	t.Setenv("FINANCE_AGENT_LLM_BASE_URL", "http://127.0.0.1:1/v1")
	t.Setenv("FINANCE_AGENT_LLM_MODEL", "test-model")
	chdirFormats(t)

	if err := dbStore.UpsertMessage(ctx, store.Message{
		ID:       "m1",
		ThreadID: "t1",
		From:     "Yape <notificaciones@yape.pe>",
		Subject:  "Pago Yape",
		BodyText: "Yapeaste S/ 120.00 a Maria Torres",
		Date:     time.Now().Add(-time.Hour).UTC(),
	}); err != nil {
		t.Fatalf("UpsertMessage() error = %v", err)
	}

	var stdout, stderr bytes.Buffer
	if err := run([]string{"analyze"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(analyze) error = %v, stderr = %q", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "analyzed 1 of 1 emails") {
		t.Fatalf("analyze stdout = %q, want the analyzed count", stdout.String())
	}

	txs, err := dbStore.ListTransactions(ctx, db.Filter{})
	if err != nil {
		t.Fatalf("ListTransactions() error = %v", err)
	}
	if len(txs) != 1 {
		t.Fatalf("database has %d transactions, want 1: %#v", len(txs), txs)
	}
	if txs[0].ID != "tx-m1" || txs[0].AmountCents != 12000 || txs[0].Currency != "PEN" ||
		txs[0].Direction != agent.DirectionExpense {
		t.Fatalf("stored transaction = %#v, want the deterministic Yape extraction", txs[0])
	}

	if _, err := os.Stat(filepath.Join(dataDir, "transactions.csv")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("transactions.csv written in database mode: %v", err)
	}
}

// TestReportReadsDatabase covers the report half of the database mode: with a
// database configured report renders the table, not the CSV analyze stops writing.
func TestReportReadsDatabase(t *testing.T) {
	dbStore, dsn := openWiringDatabase(t)
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	t.Setenv("FINANCE_AGENT_DATABASE_URL", dsn)

	if err := dbStore.UpsertTransactions(context.Background(), []agent.Transaction{{
		ID:           "tx-report",
		EmailDate:    time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC),
		Direction:    agent.DirectionExpense,
		AmountCents:  4500,
		Currency:     "PEN",
		Counterparty: "Database report counterparty",
		Source:       "yape",
	}}); err != nil {
		t.Fatalf("UpsertTransactions() error = %v", err)
	}
	var stdout, stderr bytes.Buffer
	if err := run([]string{"report"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(report) error = %v, stderr = %q", err, stderr.String())
	}
	if want := "| 2026-11-03 | yape | expense | Database report counterparty | S/ 45.00 | PEN |"; !strings.Contains(stdout.String(), want) {
		t.Fatalf("report stdout =\n%s\nwant it to contain %q", stdout.String(), want)
	}
}
