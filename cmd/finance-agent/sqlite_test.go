package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"finance-agent/internal/agent"
	"finance-agent/internal/db"
)

// TestReportReadsSQLiteFileAcrossRuns covers the FINANCE_AGENT_DB_PATH wiring:
// the first run creates the missing parent directory, migrates the file and
// names it in the log, and a second run reads what a previous process stored -
// the guarantee that dashboard, ingest and scheduler data survive a redeploy.
func TestReportReadsSQLiteFileAcrossRuns(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	path := filepath.Join(dataDir, "volume", "mantaraya.db")
	t.Setenv("FINANCE_AGENT_DB_PATH", path)

	var stdout, stderr bytes.Buffer
	if err := run([]string{"report"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(report) error = %v, stderr = %q", err, stderr.String())
	}
	if want := "sqlite persistence at " + path + "\n"; !strings.HasPrefix(stdout.String(), want) {
		t.Fatalf("report stdout = %q, want it to start with %q", stdout.String(), want)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("sqlite file %s was not created: %v", path, err)
	}

	// Seed a row the way a previous deployment would have: another process
	// opening the same file.
	sqlDB, err := db.Open(path, db.DialectSQLite)
	if err != nil {
		t.Fatalf("db.Open() error = %v", err)
	}
	if err := db.Migrate(context.Background(), sqlDB, db.DialectSQLite); err != nil {
		t.Fatalf("db.Migrate() error = %v", err)
	}
	store := db.NewStore(sqlDB, db.DialectSQLite)
	if err := store.UpsertTransactions(context.Background(), []agent.Transaction{{
		ID:           "tx-sqlite",
		EmailDate:    time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC),
		Direction:    agent.DirectionExpense,
		AmountCents:  4500,
		Currency:     "PEN",
		Counterparty: "SQLite report counterparty",
		Source:       "yape",
	}}); err != nil {
		t.Fatalf("UpsertTransactions() error = %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close the sqlite file: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	if err := run([]string{"report"}, &stdout, &stderr); err != nil {
		t.Fatalf("second run(report) error = %v, stderr = %q", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "sqlite persistence at "+path) {
		t.Fatalf("second report stdout = %q, want the sqlite log line", stdout.String())
	}
	if want := "| 2026-11-03 | yape | expense | SQLite report counterparty | S/ 45.00 | PEN |"; !strings.Contains(stdout.String(), want) {
		t.Fatalf("second report stdout =\n%s\nwant it to contain %q", stdout.String(), want)
	}
}

// TestDatabaseURLWinsOverDBPath covers the precedence rule where it decides the
// wiring: with DATABASE_URL set the sqlite path is ignored, so a failing
// PostgreSQL open falls back to the files and never quietly switches to a local
// file.
func TestDatabaseURLWinsOverDBPath(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	path := filepath.Join(dataDir, "mantaraya.db")
	t.Setenv("FINANCE_AGENT_DB_PATH", path)
	// Port 1 is closed, so the connection fails immediately.
	t.Setenv("FINANCE_AGENT_DATABASE_URL", "postgres://postgres:pg@127.0.0.1:1/test?sslmode=disable&connect_timeout=1")
	writeIngestTransactions(t, dataDir)

	var stdout, stderr bytes.Buffer
	if err := run([]string{"report"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(report) error = %v, stderr = %q", err, stderr.String())
	}
	if strings.Contains(stdout.String(), "sqlite persistence at") {
		t.Fatalf("report stdout = %q, want no sqlite open while DATABASE_URL is set", stdout.String())
	}
	for _, want := range []string{"WARN", "file mode"} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("stderr = %q, want it to contain %q", stderr.String(), want)
		}
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sqlite file %s exists, want the DATABASE_URL mode to leave it alone: %v", path, err)
	}
	if want := "| 2026-12-01 | other | income |"; !strings.Contains(stdout.String(), want) {
		t.Fatalf("report stdout =\n%s\nwant the file-mode CSV fallback row %q", stdout.String(), want)
	}
}
