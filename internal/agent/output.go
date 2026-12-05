package agent

import (
	"encoding/csv"
	"io"
	"strconv"
	"time"
)

// csvHeader is the column order of the transactions CSV. It is kept stable so
// the dashboard can depend on it.
var csvHeader = []string{
	"id",
	"email_from",
	"email_subject",
	"email_date",
	"direction",
	"amount_cents",
	"currency",
	"counterparty",
	"category",
	"source",
	"confidence",
	"internal_transfer",
	"duplicate_of",
	"format_id",
}

// legacyCSVHeader is the 11-column layout written before the internal-transfer,
// duplicate and format columns existed. ReadCSV still accepts it, so an existing
// data/transactions.csv keeps loading with the new columns at their zero value.
var legacyCSVHeader = csvHeader[:11]

// WriteCSV writes the header row followed by one row per transaction.
// Dates are RFC 3339 and confidence has two decimals, both easy to parse from a
// dashboard.
func WriteCSV(w io.Writer, txs []Transaction) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(csvHeader); err != nil {
		return err
	}
	for _, tx := range txs {
		record := []string{
			tx.ID,
			csvText(tx.EmailFrom),
			csvText(tx.EmailSubject),
			tx.EmailDate.UTC().Format(time.RFC3339),
			tx.Direction,
			strconv.FormatInt(tx.AmountCents, 10),
			tx.Currency,
			csvText(tx.Counterparty),
			csvText(tx.Category),
			csvText(tx.Source),
			strconv.FormatFloat(tx.Confidence, 'f', 2, 64),
			strconv.FormatBool(tx.InternalTransfer),
			tx.DuplicateOf,
			tx.FormatID,
		}
		if err := cw.Write(record); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// csvText guards a free-text cell against spreadsheet formula injection
// (CWE-1236): opening the CSV in Excel, LibreOffice or Google Sheets evaluates a
// cell that starts with =, +, -, @, a tab or a carriage return. A leading single
// quote makes the cell text without hiding anything, and only the leading
// trigger is escaped, so the stored value stays readable. Numbers are written
// untouched: a negative amount is not a formula.
func csvText(value string) string {
	if value == "" {
		return value
	}
	switch value[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + value
	}
	return value
}
