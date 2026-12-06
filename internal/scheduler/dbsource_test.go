package scheduler

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"finance-agent/internal/db"
	"finance-agent/internal/store"
)

// openSchedulerSQLiteStore opens and migrates a throwaway SQLite database, so the
// scheduler's database read can be tested without the shared container.
func openSchedulerSQLiteStore(t *testing.T) *db.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "scheduler.db")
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

// TestLoadMessagesIgnoresStaleFile covers the scheduler read: with a database
// configured, an empty table is an empty result and the tick does not analyze
// the stale messages.json the file mode left behind.
func TestLoadMessagesIgnoresStaleFile(t *testing.T) {
	dataDir := t.TempDir()
	fileStore := store.New(dataDir)
	if err := fileStore.SaveMessages([]store.Message{{
		ID:       "m-file",
		ThreadID: "t-file",
		From:     "Yape <notificaciones@yape.pe>",
		Subject:  "Yape: pagaste S/ 25.00",
		Date:     time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC),
		BodyText: "Pagaste S/ 25.00 a Juan Perez.",
	}}); err != nil {
		t.Fatalf("SaveMessages() error = %v", err)
	}
	path := filepath.Join(dataDir, "messages.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}

	messages, err := loadMessages(context.Background(), openSchedulerSQLiteStore(t), fileStore, time.Time{})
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
		t.Fatalf("%s changed from the tick read:\n%s\nwant the file left untouched", path, after)
	}
}

// TestLoadMessagesReadsDatabaseRows covers the other half of the rule: the rows
// of the database are what the tick analyzes when it has any.
func TestLoadMessagesReadsDatabaseRows(t *testing.T) {
	dbStore := openSchedulerSQLiteStore(t)
	ctx := context.Background()
	msg := store.Message{
		ID:       "m-db",
		ThreadID: "t-db",
		From:     "BCP <alertas@bcp.com.pe>",
		Subject:  "Consumo con tu tarjeta",
		Date:     time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC),
		BodyText: "Consumiste S/ 45.00 en Tienda.",
	}
	if err := dbStore.UpsertMessage(ctx, msg); err != nil {
		t.Fatalf("UpsertMessage() error = %v", err)
	}

	messages, err := loadMessages(ctx, dbStore, store.New(t.TempDir()), time.Time{})
	if err != nil {
		t.Fatalf("loadMessages() error = %v", err)
	}
	if len(messages) != 1 || messages[0].ID != "m-db" || messages[0].From != "BCP <alertas@bcp.com.pe>" {
		t.Fatalf("loadMessages() = %#v, want the stored database row", messages)
	}
}
