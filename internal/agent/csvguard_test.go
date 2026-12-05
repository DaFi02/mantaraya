package agent

import (
	"bytes"
	"encoding/csv"
	"strings"
	"testing"
	"time"
)

// parseCSVRecords parses the output of WriteCSV into records.
func parseCSVRecords(t *testing.T, buf bytes.Buffer) [][]string {
	t.Helper()
	records, err := csv.NewReader(bytes.NewReader(buf.Bytes())).ReadAll()
	if err != nil {
		t.Fatalf("csv parse error = %v", err)
	}
	return records
}

// TestWriteCSVGuardsFormulaInjection covers CWE-1236: a text cell that starts
// with a spreadsheet formula trigger is prefixed with a single quote, so opening
// the file never evaluates it.
func TestWriteCSVGuardsFormulaInjection(t *testing.T) {
	triggers := []struct {
		name    string
		trigger string
	}{
		{name: "equals", trigger: "="},
		{name: "plus", trigger: "+"},
		{name: "minus", trigger: "-"},
		{name: "at", trigger: "@"},
		{name: "tab", trigger: "\t"},
		{name: "carriage_return", trigger: "\r"},
	}
	for _, tc := range triggers {
		t.Run(tc.name, func(t *testing.T) {
			txs := []Transaction{{
				ID:           "tx-1",
				EmailFrom:    tc.trigger + "cmd|calc",
				EmailSubject: tc.trigger + "subject",
				EmailDate:    time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC),
				Direction:    DirectionExpense,
				AmountCents:  1234,
				Currency:     "PEN",
				Counterparty: tc.trigger + "counterparty",
				Category:     tc.trigger + "category",
				Source:       tc.trigger + "source",
				Confidence:   0.5,
			}}

			var buf bytes.Buffer
			if err := WriteCSV(&buf, txs); err != nil {
				t.Fatalf("WriteCSV() error = %v, want nil", err)
			}
			records := parseCSVRecords(t, buf)
			if len(records) != 2 {
				t.Fatalf("records = %v, want header + 1 row", records)
			}
			row := records[1]

			// The five text columns get exactly one quote in front of the
			// trigger, and the value itself is kept.
			want := map[int]string{
				1: "'" + tc.trigger + "cmd|calc",
				2: "'" + tc.trigger + "subject",
				7: "'" + tc.trigger + "counterparty",
				8: "'" + tc.trigger + "category",
				9: "'" + tc.trigger + "source",
			}
			for index, value := range want {
				if row[index] != value {
					t.Fatalf("cell %d = %q, want %q", index, row[index], value)
				}
			}
			// The numerics stay plain, so a spreadsheet still reads them as
			// numbers.
			if row[5] != "1234" {
				t.Fatalf("amount_cents = %q, want %q", row[5], "1234")
			}
			if row[10] != "0.50" {
				t.Fatalf("confidence = %q, want %q", row[10], "0.50")
			}
			if strings.HasPrefix(row[0], "'") {
				t.Fatalf("id = %q, want it unescaped", row[0])
			}
		})
	}
}

// TestWriteCSVLeavesPlainTextAlone covers the untouched cells: only a leading
// trigger is escaped, so normal text and inner trigger characters stay as they
// are.
func TestWriteCSVLeavesPlainTextAlone(t *testing.T) {
	txs := []Transaction{{
		ID:           "tx-1",
		EmailFrom:    "notificaciones@yape.pe",
		EmailSubject: "Yape: pagaste S/ 25.00 - a Juan",
		EmailDate:    time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC),
		Direction:    DirectionExpense,
		AmountCents:  -2500,
		Currency:     "PEN",
		Counterparty: "Juan @ bodega = 1",
		Category:     "transfer",
		Source:       "yape",
		Confidence:   0.9,
	}}

	var buf bytes.Buffer
	if err := WriteCSV(&buf, txs); err != nil {
		t.Fatalf("WriteCSV() error = %v, want nil", err)
	}
	row := parseCSVRecords(t, buf)[1]

	want := map[int]string{
		1: "notificaciones@yape.pe",
		2: "Yape: pagaste S/ 25.00 - a Juan",
		7: "Juan @ bodega = 1",
		8: "transfer",
		9: "yape",
		// A negative amount is a number, not a formula trigger.
		5: "-2500",
	}
	for index, value := range want {
		if row[index] != value {
			t.Fatalf("cell %d = %q, want %q", index, row[index], value)
		}
	}
}
