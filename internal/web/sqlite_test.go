package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"finance-agent/internal/agent"
	"finance-agent/internal/db"
	"finance-agent/internal/store"
)

// openSQLiteStore opens and migrates a SQLite database in the test's temporary
// directory, so the dashboard and the webhook tests run without a container.
func openSQLiteStore(t *testing.T) *db.Store {
	t.Helper()

	path := filepath.Join(t.TempDir(), "mantaraya.db")
	sqlDB, err := db.Open(path, db.DialectSQLite)
	if err != nil {
		t.Fatalf("db.Open(%s, sqlite) error = %v", path, err)
	}
	t.Cleanup(func() { sqlDB.Close() })

	if err := db.Migrate(context.Background(), sqlDB, db.DialectSQLite); err != nil {
		t.Fatalf("db.Migrate(sqlite) error = %v", err)
	}
	return db.NewStore(sqlDB, db.DialectSQLite)
}

// TestHandlerReadsTransactionsFromSQLiteStore covers the page against the
// SQLite store: the loader is the store's own ListTransactions, so the page
// renders the rows the migrations wrote and the CSV of the old file mode stays
// out of it.
func TestHandlerReadsTransactionsFromSQLiteStore(t *testing.T) {
	dir := t.TempDir()
	writeTransactions(t, dir, []agent.Transaction{{
		ID:           "tx-csv",
		EmailDate:    time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC),
		Direction:    agent.DirectionIncome,
		Currency:     "PEN",
		Counterparty: "CSV row",
	}})

	dbStore := openSQLiteStore(t)
	ctx := context.Background()
	if err := dbStore.UpsertMessage(ctx, store.Message{
		ID:      "m-sqlite",
		From:    "alertas@bcp.com.pe",
		Subject: "Abono de haberes",
		Date:    time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("UpsertMessage() error = %v", err)
	}
	if err := dbStore.UpsertTransactions(ctx, []agent.Transaction{{
		ID:           "tx-sqlite",
		EmailID:      "m-sqlite",
		EmailDate:    time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC),
		Direction:    agent.DirectionIncome,
		AmountCents:  150000,
		Currency:     "PEN",
		Counterparty: "SQLite row",
		Confidence:   0.98,
	}}); err != nil {
		t.Fatalf("UpsertTransactions() error = %v", err)
	}

	page := Handler(Deps{DataDir: dir, Transactions: func(ctx context.Context) ([]agent.Transaction, error) {
		return dbStore.ListTransactions(ctx, db.Filter{})
	}})
	rec := httptest.NewRecorder()
	page.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("page status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "SQLite row") || !strings.Contains(body, "Abono de haberes") {
		t.Fatalf("page body =\n%s\nwant the transaction of the SQLite store", body)
	}
	if strings.Contains(body, "CSV row") {
		t.Fatalf("page body =\n%s\nwant the CSV row left out in SQLite mode", body)
	}
}

// TestIngestWritesToSQLiteStore covers the webhook against the SQLite store: the
// notification lands in the messages table and a retry from a restarted process,
// whose in-memory dedup cache is empty, is answered as a duplicate because the
// stored ID answers MessageExists.
func TestIngestWritesToSQLiteStore(t *testing.T) {
	dir := t.TempDir()
	clock := newIngestClock()
	dbStore := openSQLiteStore(t)
	ctx := context.Background()

	first := IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now, Messages: dbStore})
	rec := postNotification(t, first, "secret", newNotification(clock))
	if rec.Code != http.StatusOK {
		t.Fatalf("first status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	if body := ingestBody(t, rec); body["dup"] != false {
		t.Fatalf("first body = %v, want dup:false", body)
	}

	second := IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now, Messages: dbStore})
	rec = postNotification(t, second, "secret", newNotification(clock))
	if rec.Code != http.StatusOK {
		t.Fatalf("second status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	if body := ingestBody(t, rec); body["dup"] != true {
		t.Fatalf("second body = %v, want dup:true", body)
	}

	stored, err := dbStore.ListMessages(ctx, time.Time{}, 0)
	if err != nil {
		t.Fatalf("ListMessages() error = %v", err)
	}
	if len(stored) != 1 {
		t.Fatalf("messages table has %d rows, want 1: %#v", len(stored), stored)
	}
	if !strings.HasPrefix(stored[0].ID, "notif-") {
		t.Fatalf("stored id = %q, want the notif- prefix", stored[0].ID)
	}
	if stored[0].From != "android:com.bcp.innovacxion.yapeapp" {
		t.Fatalf("stored from = %q, want the android package sender", stored[0].From)
	}
}
