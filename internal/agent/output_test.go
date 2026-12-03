package agent

import (
	"bytes"
	"encoding/csv"
	"testing"
	"time"
)

func sampleTransactions() []Transaction {
	return []Transaction{
		{
			ID:           "tx-1",
			EmailID:      "18f0a1",
			EmailFrom:    "notificaciones@yape.pe",
			EmailSubject: "Yape: pagaste S/ 25.00 a PERES, JUAN",
			EmailDate:    time.Date(2024, 5, 1, 10, 30, 0, 0, time.UTC),
			Direction:    "expense",
			AmountCents:  2500,
			Currency:     "PEN",
			Counterparty: "Juan Perez",
			Category:     "transfer",
			Source:       "yape",
			Confidence:   0.9,
		},
		{
			ID:           "tx-2",
			EmailID:      "18f0b2",
			EmailFrom:    "alertas@bcp.com.pe",
			EmailSubject: "Abono de haberes",
			EmailDate:    time.Date(2024, 5, 2, 8, 0, 0, 0, time.UTC),
			Direction:    "income",
			AmountCents:  150000,
			Currency:     "PEN",
			Counterparty: "ACME SAC",
			Category:     "salary",
			Source:       "bank",
			Confidence:   0.75,
		},
	}
}

func TestWriteCSV(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteCSV(&buf, sampleTransactions()); err != nil {
		t.Fatalf("WriteCSV() error = %v, want nil", err)
	}

	records, err := csv.NewReader(bytes.NewReader(buf.Bytes())).ReadAll()
	if err != nil {
		t.Fatalf("csv parse error = %v", err)
	}
	if len(records) != 3 {
		t.Fatalf("csv has %d records, want header + 2 rows", len(records))
	}

	wantHeader := []string{
		"id", "email_from", "email_subject", "email_date", "direction",
		"amount_cents", "currency", "counterparty", "category", "source", "confidence",
		"internal_transfer", "duplicate_of", "format_id",
	}
	if len(records[0]) != len(wantHeader) {
		t.Fatalf("header = %v, want %v", records[0], wantHeader)
	}
	for i, want := range wantHeader {
		if records[0][i] != want {
			t.Fatalf("header[%d] = %q, want %q", i, records[0][i], want)
		}
	}

	wantRow := []string{
		"tx-1", "notificaciones@yape.pe", "Yape: pagaste S/ 25.00 a PERES, JUAN",
		"2024-05-01T10:30:00Z", "expense", "2500", "PEN", "Juan Perez", "transfer", "yape", "0.90",
		"false", "", "",
	}
	if len(records[1]) != len(wantRow) {
		t.Fatalf("row = %v, want %v", records[1], wantRow)
	}
	for i, want := range wantRow {
		if records[1][i] != want {
			t.Fatalf("row[%d] = %q, want %q", i, records[1][i], want)
		}
	}
	if records[2][0] != "tx-2" || records[2][5] != "150000" || records[2][4] != "income" {
		t.Fatalf("second row = %v, want the second transaction", records[2])
	}
}

func TestWriteCSVEmpty(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteCSV(&buf, nil); err != nil {
		t.Fatalf("WriteCSV() error = %v, want nil", err)
	}
	records, err := csv.NewReader(bytes.NewReader(buf.Bytes())).ReadAll()
	if err != nil {
		t.Fatalf("csv parse error = %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("csv has %d records, want only the header row", len(records))
	}
}
