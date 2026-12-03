package agent

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// lowConfidenceThreshold is the model confidence below which a transaction's
// amount is kept out of the summary totals and reported separately for
// review.
const lowConfidenceThreshold = 0.5

// reportSources is the fixed order of the Fuentes section.
var reportSources = []string{"yape", "plin", "bank", "other"}

// RenderMarkdown writes an ordered Markdown report of txs to w.
//
// The output is deterministic: summary totals are grouped per currency in
// alphabetical order, months are ordered descending, categories by expense
// amount descending and rows by date descending. Every transaction is listed,
// but amounts of transactions whose Confidence is below 0.5 are kept out of the
// totals and reported as a separate low-confidence count for review, and
// internal transfers and duplicates are totalled on their own lines instead of
// counting as income or expense.
func RenderMarkdown(txs []Transaction, w io.Writer) error {
	if len(txs) == 0 {
		_, err := io.WriteString(w, "No transactions registered.\n")
		return err
	}
	_, err := io.WriteString(w, renderReport(txs, time.Now().UTC()))
	return err
}

// renderReport builds the whole report. now is passed in so the generated-at
// line is easy to reason about.
func renderReport(txs []Transaction, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Informe de gastos e ingresos\n\n")
	fmt.Fprintf(&b, "Generado: %s\n\n", now.Format(time.RFC3339))
	writeSummary(&b, txs)
	writeMonths(&b, txs)
	writeSources(&b, txs)
	return b.String()
}

// writeSummary renders the summary table. Every transaction is counted by
// direction, but only amounts at or above lowConfidenceThreshold contribute
// to the totals; the rest are shown as a review count. Rows of direction none
// are not money movements, so they appear in no count and no total at all.
//
// Internal transfers and duplicates are not net income or expense: they are
// counted and totalled on their own lines and stay out of the direction sums.
func writeSummary(b *strings.Builder, txs []Transaction) {
	counts := map[string]int{}
	totals := map[string]map[string]int64{}
	lowConfidence := 0
	internalCount, duplicateCount := 0, 0
	internalTotals := map[string]int64{}
	duplicateTotals := map[string]int64{}
	for _, tx := range txs {
		direction := normalizeDirection(tx.Direction)
		if direction == DirectionNone {
			continue
		}
		if tx.InternalTransfer || tx.DuplicateOf != "" {
			currency := reportCurrency(tx.Currency)
			if tx.InternalTransfer {
				internalCount++
				internalTotals[currency] += tx.AmountCents
			}
			if tx.DuplicateOf != "" {
				duplicateCount++
				duplicateTotals[currency] += tx.AmountCents
			}
			continue
		}
		counts[direction]++
		if tx.Confidence < lowConfidenceThreshold {
			lowConfidence++
			continue
		}
		currency := reportCurrency(tx.Currency)
		if totals[direction] == nil {
			totals[direction] = map[string]int64{}
		}
		totals[direction][currency] += tx.AmountCents
	}

	fmt.Fprintf(b, "| Resumen | Valor |\n")
	fmt.Fprintf(b, "| --- | --- |\n")
	fmt.Fprintf(b, "| Transacciones analizadas | %d |\n", len(txs))
	fmt.Fprintf(b, "| Ingresos | %d |\n", counts[DirectionIncome])
	fmt.Fprintf(b, "| Total ingresos | %s |\n", formatTotals(totals[DirectionIncome]))
	fmt.Fprintf(b, "| Gastos | %d |\n", counts[DirectionExpense])
	fmt.Fprintf(b, "| Total gastos | %s |\n", formatTotals(totals[DirectionExpense]))
	fmt.Fprintf(b, "| Sin clasificar | %d |\n", counts[DirectionUnknown])
	fmt.Fprintf(b, "| Baja confianza (revisar) | %d |\n", lowConfidence)
	fmt.Fprintf(b, "Transferencias internas: %d (%s) — no cuentan\n", internalCount, formatTotals(internalTotals))
	fmt.Fprintf(b, "Duplicados: %d (%s)\n\n", duplicateCount, formatTotals(duplicateTotals))
}

// formatTotals renders one amount per currency, currencies sorted so the
// output never depends on map iteration order.
func formatTotals(totals map[string]int64) string {
	if len(totals) == 0 {
		return "0.00"
	}
	currencies := make([]string, 0, len(totals))
	for currency := range totals {
		currencies = append(currencies, currency)
	}
	sort.Strings(currencies)

	parts := make([]string, 0, len(currencies))
	for _, currency := range currencies {
		parts = append(parts, HumanizeAmount(totals[currency], currency))
	}
	return strings.Join(parts, ", ")
}

// writeMonths renders one section per month, newest first.
func writeMonths(b *strings.Builder, txs []Transaction) {
	byMonth := map[string][]Transaction{}
	for _, tx := range txs {
		month := tx.EmailDate.UTC().Format("2006-01")
		byMonth[month] = append(byMonth[month], tx)
	}
	months := make([]string, 0, len(byMonth))
	for month := range byMonth {
		months = append(months, month)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(months)))

	for _, month := range months {
		fmt.Fprintf(b, "## %s\n\n", month)
		writeMonth(b, byMonth[month])
	}
}

// writeMonth renders the category tables of one month.
func writeMonth(b *strings.Builder, txs []Transaction) {
	byCategory := map[string][]Transaction{}
	expense := map[string]int64{}
	for _, tx := range txs {
		category := normalizeLabel(tx.Category, "other")
		byCategory[category] = append(byCategory[category], tx)
		if normalizeDirection(tx.Direction) == DirectionExpense && !tx.InternalTransfer && tx.DuplicateOf == "" {
			expense[category] += tx.AmountCents
		}
	}

	categories := make([]string, 0, len(byCategory))
	for category := range byCategory {
		categories = append(categories, category)
	}
	sort.Slice(categories, func(i, j int) bool {
		if expense[categories[i]] != expense[categories[j]] {
			return expense[categories[i]] > expense[categories[j]]
		}
		return categories[i] < categories[j]
	})

	for _, category := range categories {
		fmt.Fprintf(b, "### %s\n\n", category)
		fmt.Fprintf(b, "| Fecha | Fuente | Tipo | Contraparte | Monto | Moneda |\n")
		fmt.Fprintf(b, "| --- | --- | --- | --- | --- | --- |\n")
		rows := byCategory[category]
		sort.Slice(rows, func(i, j int) bool {
			if !rows[i].EmailDate.Equal(rows[j].EmailDate) {
				return rows[i].EmailDate.After(rows[j].EmailDate)
			}
			return rows[i].ID < rows[j].ID
		})
		for _, tx := range rows {
			currency := reportCurrency(tx.Currency)
			fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s |\n",
				tx.EmailDate.UTC().Format("2006-01-02"),
				sourceBucket(tx.Source),
				directionCell(tx),
				cell(tx.Counterparty),
				HumanizeAmount(tx.AmountCents, currency),
				currency)
		}
		fmt.Fprintf(b, "\n")
	}
}

// writeSources renders the fixed source table.
func writeSources(b *strings.Builder, txs []Transaction) {
	counts := map[string]int{}
	for _, tx := range txs {
		counts[sourceBucket(tx.Source)]++
	}
	fmt.Fprintf(b, "## Fuentes\n\n")
	fmt.Fprintf(b, "| Fuente | Cantidad |\n")
	fmt.Fprintf(b, "| --- | --- |\n")
	for _, source := range reportSources {
		fmt.Fprintf(b, "| %s | %d |\n", source, counts[source])
	}
}

// reportCurrency normalizes a currency code for grouping and display.
func reportCurrency(code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return DefaultCurrency
	}
	return code
}

// sourceBucket maps a free-form source onto the report's four buckets.
func sourceBucket(raw string) string {
	label := normalizeLabel(raw, "other")
	switch label {
	case "yape", "plin", "bank":
		return label
	}
	return "other"
}

// directionCell renders the type cell of one row, marking the rows the report
// keeps out of the sums: "expense (interna)" for an internal transfer and
// "expense (dup)" for a duplicate.
func directionCell(tx Transaction) string {
	label := normalizeDirection(tx.Direction)
	if tx.InternalTransfer {
		label += " (interna)"
	}
	if tx.DuplicateOf != "" {
		label += " (dup)"
	}
	return label
}

// cell keeps a free-form value from breaking the Markdown table.
func cell(s string) string {
	s = strings.ReplaceAll(s, "|", `\|`)
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

// HumanizeAmount renders an amount in minor units for display, e.g. "S/ 12.50"
// for PEN, "USD 12.50" for USD and "<CUR> 12.50" for any other currency.
func HumanizeAmount(cents int64, currency string) string {
	switch currency {
	case "PEN":
		return fmt.Sprintf("S/ %.2f", float64(cents)/100)
	case "USD":
		return fmt.Sprintf("USD %.2f", float64(cents)/100)
	default:
		return fmt.Sprintf("%s %.2f", currency, float64(cents)/100)
	}
}

// ReadCSV parses the transactions CSV written by WriteCSV. EmailID and
// RawEvidence are not part of the CSV and stay empty.
func ReadCSV(r io.Reader) ([]Transaction, error) {
	records, err := csv.NewReader(r).ReadAll()
	if err != nil {
		return nil, fmt.Errorf("read transactions CSV: %w", err)
	}
	if len(records) == 0 {
		return nil, errors.New("read transactions CSV: missing header row")
	}
	if !slices.Equal(records[0], csvHeader) && !slices.Equal(records[0], legacyCSVHeader) {
		return nil, fmt.Errorf("read transactions CSV: header = %v, want %v", records[0], csvHeader)
	}

	txs := make([]Transaction, 0, len(records)-1)
	for i, record := range records[1:] {
		line := i + 2
		if len(record) != len(records[0]) {
			return nil, fmt.Errorf("read transactions CSV: line %d has %d columns, want %d", line, len(record), len(records[0]))
		}
		date, err := time.Parse(time.RFC3339, record[3])
		if err != nil {
			return nil, fmt.Errorf("read transactions CSV: line %d: parse email_date: %w", line, err)
		}
		amount, err := strconv.ParseInt(record[5], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("read transactions CSV: line %d: parse amount_cents: %w", line, err)
		}
		confidence, err := strconv.ParseFloat(record[10], 64)
		if err != nil {
			return nil, fmt.Errorf("read transactions CSV: line %d: parse confidence: %w", line, err)
		}

		// A legacy CSV stops at the confidence column; the new columns keep
		// their zero values.
		internalTransfer := false
		duplicateOf, formatID := "", ""
		if len(record) > len(legacyCSVHeader) {
			if raw := record[11]; raw != "" {
				internalTransfer, err = strconv.ParseBool(raw)
				if err != nil {
					return nil, fmt.Errorf("read transactions CSV: line %d: parse internal_transfer: %w", line, err)
				}
			}
			duplicateOf = record[12]
			formatID = record[13]
		}

		txs = append(txs, Transaction{
			ID:           record[0],
			EmailFrom:    record[1],
			EmailSubject: record[2],
			EmailDate:    date,
			Direction:    record[4],
			AmountCents:  amount,
			Currency:     record[6],
			Counterparty: record[7],
			Category:     record[8],
			Source:       record[9],
			Confidence:   confidence,
			// The four new columns of a current CSV; a legacy row keeps the zero
			// values read above.
			InternalTransfer: internalTransfer,
			DuplicateOf:      duplicateOf,
			FormatID:         formatID,
		})
	}
	return txs, nil
}
