package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"finance-agent/internal/agent"
	"finance-agent/internal/config"
	"finance-agent/internal/db"
	"finance-agent/internal/store"
)

// openTestSQLiteFile opens and migrates the SQLite file at path, creating its
// parent directory, so the database-mode tests of this package need no
// container.
func openTestSQLiteFile(t *testing.T, path string) *db.Store {
	t.Helper()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create %s: %v", dir, err)
	}
	sqlDB, err := db.Open(path, db.DialectSQLite)
	if err != nil {
		t.Fatalf("db.Open(%s) error = %v", path, err)
	}
	t.Cleanup(func() { sqlDB.Close() })
	if err := db.Migrate(context.Background(), sqlDB, db.DialectSQLite); err != nil {
		t.Fatalf("db.Migrate() error = %v", err)
	}
	return db.NewStore(sqlDB, db.DialectSQLite)
}

// TestLoadReportTransactionsPropagatesDatabaseError covers the single-source
// rule of report: with a database configured a failing read is reported, and the
// stale transactions.csv the file mode left on disk is never read in its place.
func TestLoadReportTransactionsPropagatesDatabaseError(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	// The leftover CSV has a valid row: reading it in place of the table would
	// return no error and hide the database failure.
	writeTransactionCSV(t, dataDir, reportTransactions())

	cfg, err := config.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}

	dbStore := openTestSQLiteFile(t, filepath.Join(t.TempDir(), "closed.db"))
	if err := dbStore.Close(); err != nil {
		t.Fatalf("close the database: %v", err)
	}

	txs, err := loadReportTransactions(cfg, dbStore)
	if err == nil {
		t.Fatalf("loadReportTransactions() = %#v, want the database error instead of the stale CSV fallback", txs)
	}
	if txs != nil {
		t.Fatalf("loadReportTransactions() returned %d rows with a failing database, want none", len(txs))
	}
	if strings.Contains(err.Error(), "no transactions data") {
		t.Fatalf("error = %q, want the database failure, not the missing-CSV error", err)
	}
}

// TestLoadMessagesIgnoresStaleFile covers the analyze read: with a database
// configured, an empty table is an empty result and the stale messages.json is
// left untouched instead of being analyzed again.
func TestLoadMessagesIgnoresStaleFile(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	if err := store.New(dataDir).SaveMessages(financialMessages()); err != nil {
		t.Fatalf("SaveMessages() error = %v", err)
	}
	path := filepath.Join(dataDir, "messages.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	beforeInfo, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}

	messages, err := loadMessages(context.Background(),
		openTestSQLiteFile(t, filepath.Join(t.TempDir(), "empty.db")), dataDir, time.Time{})
	if err != nil {
		t.Fatalf("loadMessages() error = %v", err)
	}
	if len(messages) != 0 {
		t.Fatalf("loadMessages() = %d messages, want none from the empty database", len(messages))
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !bytes.Equal(after, before) {
		t.Fatalf("%s changed from the analyze read:\n%s\nwant the file left untouched", path, after)
	}
	afterInfo, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Fatalf("%s modification time = %v, want %v", path, afterInfo.ModTime(), beforeInfo.ModTime())
	}
}

// sendersFixture is the message set both storage modes of the senders command
// read.
func sendersFixture() []store.Message {
	return []store.Message{
		{ID: "1", From: "Yape <notificaciones@yape.pe>", Subject: "Yape: pagaste S/ 25.00"},
		{ID: "2", From: "Yape <notificaciones@yape.pe>", Subject: "Constancia de operacion"},
		{ID: "3", From: "BCP <alertas@bcp.com.pe>", Subject: "Consumo con tu tarjeta"},
	}
}

// TestSendersReadsDatabase covers the senders wiring: with a database
// configured the table is built from the messages table, and it matches the
// table the file mode prints for the same rows.
func TestSendersReadsDatabase(t *testing.T) {
	t.Chdir(t.TempDir())

	fileDir := t.TempDir()
	setBaseEnv(t, fileDir)
	if err := store.New(fileDir).SaveMessages(sendersFixture()); err != nil {
		t.Fatalf("SaveMessages() error = %v", err)
	}
	var fileOut, fileErr bytes.Buffer
	if err := run([]string{"senders"}, &fileOut, &fileErr); err != nil {
		t.Fatalf("run(senders) in file mode error = %v, stderr = %q", err, fileErr.String())
	}

	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	path := filepath.Join(dataDir, "volume", "mantaraya.db")
	dbStore := openTestSQLiteFile(t, path)
	ctx := context.Background()
	for _, msg := range sendersFixture() {
		if err := dbStore.UpsertMessage(ctx, msg); err != nil {
			t.Fatalf("UpsertMessage() error = %v", err)
		}
	}
	if err := dbStore.Close(); err != nil {
		t.Fatalf("close the database: %v", err)
	}
	t.Setenv("FINANCE_AGENT_DB_PATH", path)

	var dbOut, dbErr bytes.Buffer
	if err := run([]string{"senders"}, &dbOut, &dbErr); err != nil {
		t.Fatalf("run(senders) in database mode error = %v, stderr = %q", err, dbErr.String())
	}
	out := dbOut.String()
	logLine := "sqlite persistence at " + path + "\n"
	if !strings.HasPrefix(out, logLine) {
		t.Fatalf("senders stdout = %q, want it to start with %q", out, logLine)
	}
	if got := strings.TrimPrefix(out, logLine); got != fileOut.String() {
		t.Fatalf("database senders =\n%s\nwant the file-mode table\n%s", got, fileOut.String())
	}
}

// TestExportWritesDatabaseCSV covers the manual export: the subcommand dumps the
// transactions table as CSV to stdout, and -out writes the same bytes to a file.
func TestExportWritesDatabaseCSV(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	path := filepath.Join(dataDir, "volume", "mantaraya.db")
	// The email columns of the CSV come from the linked message row, and this
	// fixture row names no message, so the dump keeps them empty.
	txs := []agent.Transaction{{
		ID:           "tx-export",
		EmailDate:    time.Date(2024, 5, 1, 10, 30, 0, 0, time.UTC),
		Direction:    agent.DirectionExpense,
		AmountCents:  2500,
		Currency:     "PEN",
		Counterparty: "Juan Perez",
		Category:     "transfer",
		Source:       "yape",
		Confidence:   0.9,
	}}

	dbStore := openTestSQLiteFile(t, path)
	if err := dbStore.UpsertTransactions(context.Background(), txs); err != nil {
		t.Fatalf("UpsertTransactions() error = %v", err)
	}
	if err := dbStore.Close(); err != nil {
		t.Fatalf("close the database: %v", err)
	}
	t.Setenv("FINANCE_AGENT_DB_PATH", path)

	var want bytes.Buffer
	if err := agent.WriteCSV(&want, txs); err != nil {
		t.Fatalf("agent.WriteCSV() error = %v", err)
	}

	var stdout, stderr bytes.Buffer
	if err := run([]string{"export"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(export) error = %v, stderr = %q", err, stderr.String())
	}
	logLine := "sqlite persistence at " + path + "\n"
	out := stdout.String()
	if !strings.HasPrefix(out, logLine) {
		t.Fatalf("export stdout = %q, want it to start with %q", out, logLine)
	}
	if got := strings.TrimPrefix(out, logLine); got != want.String() {
		t.Fatalf("export stdout =\n%s\nwant the WriteCSV dump\n%s", got, want.String())
	}

	outPath := filepath.Join(t.TempDir(), "export.csv")
	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"export", "-out", outPath}, &stdout, &stderr); err != nil {
		t.Fatalf("run(export -out) error = %v, stderr = %q", err, stderr.String())
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read %s: %v", outPath, err)
	}
	if string(data) != want.String() {
		t.Fatalf("%s =\n%s\nwant the same WriteCSV dump", outPath, data)
	}
	if got, wantLine := stdout.String(), "wrote 1 transactions to "+outPath+"\n"; !strings.HasSuffix(got, wantLine) {
		t.Fatalf("export -out stdout = %q, want it to end with %q", got, wantLine)
	}
}

// TestExportNeedsDatabase covers the missing configuration: the manual dump
// names the database it needs instead of writing the legacy CSV back out.
func TestExportNeedsDatabase(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)

	var stdout, stderr bytes.Buffer
	err := run([]string{"export"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("run(export) error = nil, want an error naming the missing database")
	}
	for _, want := range []string{"export:", "FINANCE_AGENT_DB_PATH"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want it to contain %q", err, want)
		}
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want no CSV without a database", stdout.String())
	}
}
