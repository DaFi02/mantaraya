package agent

import (
	"testing"
	"time"
)

// at returns a UTC date in May 2024 at the given hour and minute.
func at(hour, minute int) time.Time {
	return time.Date(2024, 5, 1, hour, minute, 0, 0, time.UTC)
}

// dupTx builds a money movement for the duplicate tests.
func dupTx(id string, date time.Time, amount int64, currency, counterparty string) Transaction {
	return Transaction{
		ID:           id,
		EmailDate:    date,
		Direction:    DirectionExpense,
		AmountCents:  amount,
		Currency:     currency,
		Counterparty: counterparty,
	}
}

// duplicateFlags returns the DuplicateOf of every transaction keyed by ID.
func duplicateFlags(txs []Transaction) map[string]string {
	flags := make(map[string]string, len(txs))
	for _, tx := range txs {
		flags[tx.ID] = tx.DuplicateOf
	}
	return flags
}

func TestFlagDuplicatesKeepsFirstOfWindow(t *testing.T) {
	txs := []Transaction{
		dupTx("tx-c", at(22, 7), 1000, "PEN", "Azumi"),
		dupTx("tx-a", at(22, 5), 1000, "PEN", "Azumi"),
		dupTx("tx-b", at(22, 6), 1000, "PEN", "Azumi"),
	}

	FlagDuplicates(txs, 10*time.Minute)

	want := map[string]string{"tx-a": "", "tx-b": "tx-a", "tx-c": "tx-a"}
	got := duplicateFlags(txs)
	for id, wantOf := range want {
		if got[id] != wantOf {
			t.Fatalf("transaction %s DuplicateOf = %q, want %q", id, got[id], wantOf)
		}
	}
	if len(txs) != 3 {
		t.Fatalf("FlagDuplicates() dropped rows: got %d transactions, want 3 kept", len(txs))
	}
}

// TestFlagDuplicatesWindowEdges covers the boundary: exactly at the window it
// is a duplicate, one minute later it is a new movement.
func TestFlagDuplicatesWindowEdges(t *testing.T) {
	tests := []struct {
		name   string
		later  time.Time
		wantOf string
	}{
		{name: "inside window", later: at(10, 9), wantOf: "tx-a"},
		{name: "on window edge", later: at(10, 10), wantOf: "tx-a"},
		{name: "outside window", later: at(10, 11), wantOf: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			txs := []Transaction{
				dupTx("tx-a", at(10, 0), 2500, "PEN", "Katherina"),
				dupTx("tx-b", tt.later, 2500, "PEN", "Katherina"),
			}
			FlagDuplicates(txs, 10*time.Minute)
			if got := duplicateFlags(txs)["tx-b"]; got != tt.wantOf {
				t.Fatalf("tx-b DuplicateOf = %q, want %q", got, tt.wantOf)
			}
		})
	}
}

// TestFlagDuplicatesRequiresSameKey covers the key: a different amount,
// currency or counterparty is a different movement even inside the window.
func TestFlagDuplicatesRequiresSameKey(t *testing.T) {
	tests := []struct {
		name string
		base Transaction
		next Transaction
	}{
		{name: "different amount", base: dupTx("tx-a", at(10, 0), 1000, "PEN", "Azumi"), next: dupTx("tx-b", at(10, 1), 1001, "PEN", "Azumi")},
		{name: "different currency", base: dupTx("tx-a", at(10, 0), 1000, "PEN", "Azumi"), next: dupTx("tx-b", at(10, 1), 1000, "USD", "Azumi")},
		{name: "different counterparty", base: dupTx("tx-a", at(10, 0), 1000, "PEN", "Azumi"), next: dupTx("tx-b", at(10, 1), 1000, "PEN", "Katherina")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			txs := []Transaction{tt.base, tt.next}
			FlagDuplicates(txs, 10*time.Minute)
			if got := txs[1].DuplicateOf; got != "" {
				t.Fatalf("DuplicateOf = %q, want no duplicate for %s", got, tt.name)
			}
		})
	}
}

// TestFlagDuplicatesNormalizesCounterparty covers the comparison: casing,
// accents and extra whitespace do not make a different counterparty.
func TestFlagDuplicatesNormalizesCounterparty(t *testing.T) {
	txs := []Transaction{
		dupTx("tx-a", at(10, 0), 1000, "PEN", "  Azumi   S.A.C. "),
		dupTx("tx-b", at(10, 1), 1000, "PEN", "azumi s.a.c."),
		dupTx("tx-c", at(10, 2), 500, "PEN", "Diego Muñoz"),
		dupTx("tx-d", at(10, 3), 500, "PEN", "diego MUNOZ"),
	}

	FlagDuplicates(txs, 10*time.Minute)

	got := duplicateFlags(txs)
	if got["tx-b"] != "tx-a" {
		t.Fatalf("tx-b DuplicateOf = %q, want tx-a (case and spacing normalized)", got["tx-b"])
	}
	if got["tx-d"] != "tx-c" {
		t.Fatalf("tx-d DuplicateOf = %q, want tx-c (accents normalized)", got["tx-d"])
	}
}

// TestFlagDuplicatesIgnoresNonMoneyRows covers the boundary: rows that are not
// money movements are never duplicates of each other.
func TestFlagDuplicatesIgnoresNonMoneyRows(t *testing.T) {
	txs := []Transaction{
		{ID: "tx-n1", EmailDate: at(10, 0), Direction: DirectionNone, AmountCents: 1000, Currency: "PEN"},
		{ID: "tx-n2", EmailDate: at(10, 1), Direction: DirectionUnknown, AmountCents: 1000, Currency: "PEN"},
	}

	FlagDuplicates(txs, 10*time.Minute)

	for _, tx := range txs {
		if tx.DuplicateOf != "" {
			t.Fatalf("transaction %s DuplicateOf = %q, want no duplicate for a non-money row", tx.ID, tx.DuplicateOf)
		}
	}
}

// TestFlagDuplicatesZeroWindowDisables covers a non-positive window: nothing is
// flagged instead of everything that shares a key.
func TestFlagDuplicatesZeroWindowDisables(t *testing.T) {
	txs := []Transaction{
		dupTx("tx-a", at(10, 0), 1000, "PEN", "Azumi"),
		dupTx("tx-b", at(10, 0), 1000, "PEN", "Azumi"),
	}

	FlagDuplicates(txs, 0)

	if txs[1].DuplicateOf != "" {
		t.Fatalf("DuplicateOf = %q, want no dedup with a zero window", txs[1].DuplicateOf)
	}
}
