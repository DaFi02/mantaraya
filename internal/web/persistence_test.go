package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"finance-agent/internal/agent"
	"finance-agent/internal/store"
)

// fakeMessageSink is the database half of the webhook: it remembers the stored
// messages and counts the writes, so the test can prove that a repeated
// notification is answered as a duplicate instead of being written twice.
type fakeMessageSink struct {
	mu       sync.Mutex
	messages map[string]store.Message
	upserts  int
}

func newFakeMessageSink() *fakeMessageSink {
	return &fakeMessageSink{messages: map[string]store.Message{}}
}

// MessageExists reports whether id is already stored.
func (s *fakeMessageSink) MessageExists(_ context.Context, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.messages[id]
	return ok
}

// UpsertMessage stores msg and returns upsertErr when the test set it.
func (s *fakeMessageSink) UpsertMessage(_ context.Context, msg store.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upserts++
	s.messages[msg.ID] = msg
	return nil
}

// TestIngestWritesToMessageSink covers the database mode of the webhook: the
// notification is stored through the sink, no messages.json is written, and a
// notification the sink already has (a restarted process with an empty dedup
// cache) is answered as a duplicate without a second upsert.
func TestIngestWritesToMessageSink(t *testing.T) {
	dir := t.TempDir()
	clock := newIngestClock()
	sink := newFakeMessageSink()

	first := IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now, Messages: sink})
	rec := postNotification(t, first, "secret", newNotification(clock))
	if rec.Code != http.StatusOK {
		t.Fatalf("first status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	if body := ingestBody(t, rec); body["dup"] != false {
		t.Fatalf("first body = %v, want dup:false", body)
	}

	if _, err := os.Stat(filepath.Join(dir, "messages.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("messages.json written in database mode: %v", err)
	}

	// A new handler has an empty in-memory dedup cache; the sink is what keeps
	// the retry idempotent.
	second := IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now, Messages: sink})
	rec = postNotification(t, second, "secret", newNotification(clock))
	if rec.Code != http.StatusOK {
		t.Fatalf("second status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	if body := ingestBody(t, rec); body["dup"] != true {
		t.Fatalf("second body = %v, want dup:true", body)
	}

	sink.mu.Lock()
	defer sink.mu.Unlock()
	if sink.upserts != 1 {
		t.Fatalf("sink received %d upserts, want 1", sink.upserts)
	}
	if len(sink.messages) != 1 {
		t.Fatalf("sink stored %d messages, want 1", len(sink.messages))
	}
	var stored store.Message
	for _, msg := range sink.messages {
		stored = msg
	}
	if !strings.HasPrefix(stored.ID, "notif-") {
		t.Fatalf("stored id = %q, want the notif- prefix", stored.ID)
	}
	if stored.From != "android:com.bcp.innovacxion.yapeapp" {
		t.Fatalf("stored from = %q, want the android package sender", stored.From)
	}
}

// TestHandlerReadsTransactionsFromLoader covers the database mode of the page:
// the loader replaces the CSV read, and a loader failure is a server error
// instead of a silently empty page.
func TestHandlerReadsTransactionsFromLoader(t *testing.T) {
	dir := t.TempDir()
	writeTransactions(t, dir, []agent.Transaction{{
		ID:           "tx-csv",
		EmailDate:    time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC),
		Direction:    agent.DirectionIncome,
		Currency:     "PEN",
		Counterparty: "CSV row",
	}})

	fromDatabase := []agent.Transaction{{
		ID:           "tx-db",
		EmailFrom:    "alertas@bcp.com.pe",
		EmailSubject: "Abono de haberes",
		EmailDate:    time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC),
		Direction:    agent.DirectionIncome,
		AmountCents:  150000,
		Currency:     "PEN",
		Counterparty: "Database row",
		Confidence:   0.98,
	}}
	var calls int
	loader := func(context.Context) ([]agent.Transaction, error) {
		calls++
		return fromDatabase, nil
	}

	rec := httptest.NewRecorder()
	Handler(Deps{DataDir: dir, Transactions: loader}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Database row") || !strings.Contains(body, "Abono de haberes") {
		t.Fatalf("page body =\n%s\nwant the transaction of the loader", body)
	}
	if strings.Contains(body, "CSV row") {
		t.Fatalf("page body =\n%s\nwant the CSV row left out when a loader is set", body)
	}
	if calls != 1 {
		t.Fatalf("loader called %d times, want 1", calls)
	}

	failing := Handler(Deps{DataDir: dir, Transactions: func(context.Context) ([]agent.Transaction, error) {
		return nil, errors.New("database is down")
	}})
	rec = httptest.NewRecorder()
	failing.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d for a failing loader", rec.Code, http.StatusInternalServerError)
	}
	if !strings.Contains(rec.Body.String(), "database is down") {
		t.Fatalf("body = %q, want the loader error", rec.Body.String())
	}
}
