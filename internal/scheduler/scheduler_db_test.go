package scheduler

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"finance-agent/internal/agent"
	"finance-agent/internal/db"
	"finance-agent/internal/db/dbtest"
	"finance-agent/internal/store"
)

// schedulerDatabase is the database of this package inside the shared test
// container, separate from the other packages' databases.
const schedulerDatabase = "finance_agent_scheduler"

// openSchedulerDatabase provisions the package test database.
func openSchedulerDatabase(t *testing.T) *db.Store {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	dsn, err := dbtest.Ensure(ctx, schedulerDatabase)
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
	return db.NewStore(sqlDB, db.DialectPostgres)
}

// datedMessageResponse writes a users.messages.get response whose Date header is
// inside the fetch window of the test clock, which the shared messageResponse
// fixture (year 2006) is not.
func datedMessageResponse(w http.ResponseWriter, id, from, subject, body, date string) {
	payload := fmt.Sprintf(`{"mimeType": "text/plain", "headers": [
		{"name": "From", "value": %q},
		{"name": "Subject", "value": %q},
		{"name": "Date", "value": %q}
	], "body": {"data": %q}}`, from, subject, date, base64.URLEncoding.EncodeToString([]byte(body)))

	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"id": %q, "threadId": "thread-%s", "payload": %s}`, id, id, payload)
}

// TestTickUsesDatabaseWhenConfigured covers the database mode of the scheduler:
// the fetched messages and the extracted transactions land in PostgreSQL, no
// JSON store or transactions.csv is written, and the tick still bumps the view
// version.
func TestTickUsesDatabaseWhenConfigured(t *testing.T) {
	deps, rec := newTestDeps(t)
	deps.DB = openSchedulerDatabase(t)
	ctx := context.Background()

	svc := newFakeService(t, func(w http.ResponseWriter, r *http.Request) {
		if isListRequest(r) {
			listPage(w, "m1", "m2")
			return
		}
		switch messageID(r) {
		case "m1":
			datedMessageResponse(w, "m1", "Yape <notificaciones@yape.pe>", "Pago Yape",
				"Yapeaste S/ 120.00 a Maria Torres", "Fri, 04 Dec 2026 10:00:00 -0700")
		default:
			datedMessageResponse(w, "m2", "newsletter@example.test", "Weekly digest",
				"Nothing financial here.", "Fri, 04 Dec 2026 11:00:00 -0700")
		}
	})
	deps.OpenService = openService(svc)

	if err := New(deps).Tick(ctx); err != nil {
		t.Fatalf("Tick() error = %v, want nil", err)
	}

	messages, err := deps.DB.ListMessages(ctx, time.Time{}, 0)
	if err != nil {
		t.Fatalf("ListMessages() error = %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("database has %d messages, want 2", len(messages))
	}

	txs, err := deps.DB.ListTransactions(ctx, db.Filter{})
	if err != nil {
		t.Fatalf("ListTransactions() error = %v", err)
	}
	if len(txs) != 1 {
		t.Fatalf("database has %d transactions, want 1: %#v", len(txs), txs)
	}
	if txs[0].ID != "tx-m1" || txs[0].AmountCents != 12000 || txs[0].Direction != agent.DirectionExpense {
		t.Fatalf("transaction = %#v, want the deterministic Yape expense", txs[0])
	}

	if _, err := os.Stat(filepath.Join(deps.DataDir, "transactions.csv")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("transactions.csv written in database mode: %v", err)
	}
	fileMessages, err := store.New(deps.DataDir).LoadMessages()
	if err != nil {
		t.Fatalf("LoadMessages() error = %v", err)
	}
	if len(fileMessages) != 0 {
		t.Fatalf("messages.json has %d messages in database mode, want 0", len(fileMessages))
	}

	if got := rec.versionValues(); len(got) != 1 || got[0] != 1 {
		t.Fatalf("versions = %v, want exactly [1]", got)
	}
	if !containsLine(rec.logLines(), "saved 1 transactions to the database") {
		t.Fatalf("logs = %v, want the database summary", rec.logLines())
	}
}
