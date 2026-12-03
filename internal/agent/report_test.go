package agent

import (
	"bytes"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// reportFixture spans two months and several categories. It includes an
// income in a second currency and a low-confidence transaction that must stay
// out of the summary totals.
func reportFixture() []Transaction {
	return []Transaction{
		{
			ID:           "tx-m1",
			EmailDate:    time.Date(2024, 5, 20, 10, 0, 0, 0, time.UTC),
			Direction:    DirectionExpense,
			AmountCents:  2500,
			Currency:     "PEN",
			Counterparty: "Juan Perez",
			Category:     "food",
			Source:       "yape",
			Confidence:   0.9,
		},
		{
			ID:           "tx-m2",
			EmailDate:    time.Date(2024, 5, 8, 18, 0, 0, 0, time.UTC),
			Direction:    DirectionExpense,
			AmountCents:  900,
			Currency:     "PEN",
			Counterparty: "Mercado Central",
			Category:     "food",
			Source:       "plin",
			Confidence:   0.9,
		},
		{
			ID:           "tx-m3",
			EmailDate:    time.Date(2024, 5, 10, 12, 0, 0, 0, time.UTC),
			Direction:    DirectionExpense,
			AmountCents:  1000,
			Currency:     "PEN",
			Counterparty: "Maria Lopez",
			Category:     "transfer",
			Source:       "plin",
			Confidence:   0.9,
		},
		{
			ID:           "tx-m4",
			EmailDate:    time.Date(2024, 5, 5, 8, 0, 0, 0, time.UTC),
			Direction:    DirectionIncome,
			AmountCents:  150000,
			Currency:     "PEN",
			Counterparty: "ACME SAC",
			Category:     "salary",
			Source:       "bank",
			Confidence:   0.9,
		},
		{
			ID:           "tx-m5",
			EmailDate:    time.Date(2024, 5, 25, 9, 0, 0, 0, time.UTC),
			Direction:    DirectionIncome,
			AmountCents:  2000,
			Currency:     "USD",
			Counterparty: "ACME Inc",
			Category:     "salary",
			Source:       "bank",
			Confidence:   0.95,
		},
		{
			ID:           "tx-a1",
			EmailDate:    time.Date(2024, 4, 28, 17, 0, 0, 0, time.UTC),
			Direction:    DirectionExpense,
			AmountCents:  5000,
			Currency:     "PEN",
			Counterparty: "Wong",
			Category:     "food",
			Source:       "bank",
			Confidence:   0.9,
		},
		{
			ID:           "tx-a2",
			EmailDate:    time.Date(2024, 4, 15, 11, 0, 0, 0, time.UTC),
			Direction:    DirectionExpense,
			AmountCents:  1200,
			Currency:     "PEN",
			Counterparty: "Luis Ramos",
			Category:     "transfer",
			Source:       "other",
			Confidence:   0.9,
		},
		{
			ID:           "tx-a3",
			EmailDate:    time.Date(2024, 4, 2, 9, 0, 0, 0, time.UTC),
			Direction:    DirectionExpense,
			AmountCents:  3000,
			Currency:     "PEN",
			Counterparty: "Taxi",
			Category:     "food",
			Source:       "other",
			Confidence:   0.4,
		},
		{
			ID:          "tx-a4",
			EmailDate:   time.Date(2024, 4, 20, 9, 0, 0, 0, time.UTC),
			Direction:   DirectionUnknown,
			AmountCents: 500,
			Currency:    "PEN",
			Category:    "other",
			Source:      "other",
			Confidence:  0.6,
		},
	}
}

func renderFixture(t *testing.T, txs []Transaction) string {
	t.Helper()
	var buf bytes.Buffer
	if err := RenderMarkdown(txs, &buf); err != nil {
		t.Fatalf("RenderMarkdown() error = %v, want nil", err)
	}
	return buf.String()
}

// between returns the slice of s from the first occurrence of start to the
// first occurrence of end after it.
func between(t *testing.T, s, start, end string) string {
	t.Helper()
	i := strings.Index(s, start)
	if i < 0 {
		t.Fatalf("report does not contain %q:\n%s", start, s)
	}
	rest := s[i+len(start):]
	if end == "" {
		return rest
	}
	j := strings.Index(rest, end)
	if j < 0 {
		t.Fatalf("report does not contain %q after %q:\n%s", end, start, s)
	}
	return rest[:j]
}

func TestRenderMarkdownSummary(t *testing.T) {
	out := renderFixture(t, reportFixture())

	if !regexp.MustCompile(`(?m)^Generado: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`).MatchString(out) {
		t.Fatalf("report =\n%s\nwant a UTC RFC3339 generated-at line", out)
	}

	for _, want := range []string{
		"# Informe de gastos e ingresos",
		"| Transacciones analizadas | 9 |",
		"| Ingresos | 2 |",
		"| Total ingresos | S/ 1500.00, USD 20.00 |",
		"| Gastos | 6 |",
		"| Total gastos | S/ 106.00 |",
		"| Sin clasificar | 1 |",
		"| Baja confianza (revisar) | 1 |",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("report =\n%s\nwant it to contain %q", out, want)
		}
	}
}

func TestRenderMarkdownMonthAndCategoryOrder(t *testing.T) {
	out := renderFixture(t, reportFixture())

	may := strings.Index(out, "\n## 2024-05\n")
	april := strings.Index(out, "\n## 2024-04\n")
	sources := strings.Index(out, "\n## Fuentes\n")
	if may < 0 || april < 0 || sources < 0 {
		t.Fatalf("report =\n%s\nwant the 2024-05, 2024-04 and Fuentes sections", out)
	}
	if !(may < april && april < sources) {
		t.Fatalf("section order = may:%d april:%d fuentes:%d, want descending months then Fuentes", may, april, sources)
	}

	maySection := between(t, out[may:], "## 2024-05", "## 2024-04")
	food := strings.Index(maySection, "### food")
	transfer := strings.Index(maySection, "### transfer")
	salary := strings.Index(maySection, "### salary")
	if food < 0 || transfer < 0 || salary < 0 {
		t.Fatalf("May section =\n%s\nwant the food, transfer and salary categories", maySection)
	}
	if !(food < transfer && transfer < salary) {
		t.Fatalf("May category order = food:%d transfer:%d salary:%d, want expense amount descending", food, transfer, salary)
	}

	foodTable := between(t, maySection, "### food", "\n### ")
	newest := strings.Index(foodTable, "2024-05-20")
	oldest := strings.Index(foodTable, "2024-05-08")
	if newest < 0 || oldest < 0 {
		t.Fatalf("food table =\n%s\nwant both May food rows", foodTable)
	}
	if newest > oldest {
		t.Fatalf("food row order = 2024-05-20 at %d, 2024-05-08 at %d, want date descending", newest, oldest)
	}
	if !strings.Contains(foodTable, "| 2024-05-20 | yape | expense | Juan Perez | S/ 25.00 | PEN |") {
		t.Fatalf("food table =\n%s\nwant the formatted Juan Perez row", foodTable)
	}
}

func TestRenderMarkdownSources(t *testing.T) {
	out := renderFixture(t, reportFixture())

	fuentes := between(t, out, "## Fuentes", "")
	for _, want := range []string{
		"| yape | 1 |",
		"| plin | 2 |",
		"| bank | 3 |",
		"| other | 3 |",
	} {
		if !strings.Contains(fuentes, want) {
			t.Fatalf("Fuentes section =\n%s\nwant it to contain %q", fuentes, want)
		}
	}
}

func TestRenderMarkdownEmpty(t *testing.T) {
	var buf bytes.Buffer
	if err := RenderMarkdown(nil, &buf); err != nil {
		t.Fatalf("RenderMarkdown(nil) error = %v, want nil", err)
	}
	if got := buf.String(); got != "No transactions registered.\n" {
		t.Fatalf("RenderMarkdown(nil) = %q, want the plain empty message", got)
	}
}

func TestHumanizeAmount(t *testing.T) {
	tests := []struct {
		name     string
		cents    int64
		currency string
		want     string
	}{
		{name: "pen", cents: 1250, currency: "PEN", want: "S/ 12.50"},
		{name: "usd", cents: 1250, currency: "USD", want: "USD 12.50"},
		{name: "other currency", cents: 1250, currency: "EUR", want: "EUR 12.50"},
		{name: "zero", cents: 0, currency: "PEN", want: "S/ 0.00"},
		{name: "cents only", cents: 99, currency: "PEN", want: "S/ 0.99"},
		{name: "large", cents: 123456789, currency: "PEN", want: "S/ 1234567.89"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := HumanizeAmount(tt.cents, tt.currency); got != tt.want {
				t.Fatalf("HumanizeAmount(%d, %q) = %q, want %q", tt.cents, tt.currency, got, tt.want)
			}
		})
	}
}

func TestReadCSVRoundTrip(t *testing.T) {
	txs := []Transaction{
		{
			ID:           "tx-1",
			EmailFrom:    "alertas@bcp.com.pe",
			EmailSubject: "Abono de haberes",
			EmailDate:    time.Date(2024, 5, 2, 8, 0, 0, 0, time.UTC),
			Direction:    DirectionIncome,
			AmountCents:  150000,
			Currency:     "PEN",
			Counterparty: "ACME SAC",
			Category:     "salary",
			Source:       "bank",
			Confidence:   1,
			FormatID:     "interbank-constancia",
		},
		{
			ID:               "tx-2",
			EmailFrom:        "notificaciones@yape.pe",
			EmailSubject:     "Movimiento Yape",
			EmailDate:        time.Date(2024, 5, 1, 10, 30, 0, 0, time.UTC),
			Direction:        DirectionUnknown,
			AmountCents:      0,
			Currency:         "PEN",
			Category:         "other",
			Source:           "other",
			Confidence:       0.4,
			InternalTransfer: true,
			DuplicateOf:      "tx-1",
		},
	}

	var buf bytes.Buffer
	if err := WriteCSV(&buf, txs); err != nil {
		t.Fatalf("WriteCSV() error = %v, want nil", err)
	}
	got, err := ReadCSV(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("ReadCSV() error = %v, want nil", err)
	}
	if len(got) != len(txs) {
		t.Fatalf("ReadCSV() returned %d transactions, want %d", len(got), len(txs))
	}
	for i := range txs {
		want := txs[i]
		if got[i].ID != want.ID ||
			got[i].EmailFrom != want.EmailFrom ||
			got[i].EmailSubject != want.EmailSubject ||
			!got[i].EmailDate.Equal(want.EmailDate) ||
			got[i].Direction != want.Direction ||
			got[i].AmountCents != want.AmountCents ||
			got[i].Currency != want.Currency ||
			got[i].Counterparty != want.Counterparty ||
			got[i].Category != want.Category ||
			got[i].Source != want.Source ||
			got[i].Confidence != want.Confidence ||
			got[i].InternalTransfer != want.InternalTransfer ||
			got[i].DuplicateOf != want.DuplicateOf ||
			got[i].FormatID != want.FormatID {
			t.Fatalf("transaction %d = %+v, want %+v", i, got[i], want)
		}
	}
}

// TestReadCSVCSVShape pins the values the dashboard reads, including the
// unknown direction and the two-decimal confidence.
func TestReadCSVCSVShape(t *testing.T) {
	txs := []Transaction{{
		ID:           "tx-2",
		EmailFrom:    "notificaciones@yape.pe",
		EmailSubject: "Movimiento Yape",
		EmailDate:    time.Date(2024, 5, 1, 10, 30, 0, 0, time.UTC),
		Direction:    DirectionUnknown,
		AmountCents:  0,
		Currency:     "PEN",
		Category:     "other",
		Source:       "other",
		Confidence:   0.4,
	}}

	var buf bytes.Buffer
	if err := WriteCSV(&buf, txs); err != nil {
		t.Fatalf("WriteCSV() error = %v, want nil", err)
	}
	if !strings.Contains(buf.String(), "tx-2,notificaciones@yape.pe,Movimiento Yape,2024-05-01T10:30:00Z,unknown,0,PEN,,other,other,0.40") {
		t.Fatalf("CSV =\n%s\nwant the unknown direction and 0.40 confidence", buf.String())
	}

	got, err := ReadCSV(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("ReadCSV() error = %v, want nil", err)
	}
	if !reflect.DeepEqual(got, txs) {
		t.Fatalf("ReadCSV() = %+v, want %+v", got, txs)
	}
}

// TestRenderMarkdownExcludesNoneFromTotals covers the "not a transaction"
// direction: those rows are listed for auditability but never contribute to
// the income or expense counts and totals, whatever their confidence, and they
// are not low-confidence review items either.
func TestRenderMarkdownExcludesNoneFromTotals(t *testing.T) {
	txs := []Transaction{
		{
			ID:           "tx-e",
			EmailDate:    time.Date(2024, 5, 20, 10, 0, 0, 0, time.UTC),
			Direction:    DirectionExpense,
			AmountCents:  2500,
			Currency:     "PEN",
			Counterparty: "Juan Perez",
			Category:     "transfer",
			Source:       "yape",
			Confidence:   0.9,
		},
		{
			ID:          "tx-i",
			EmailDate:   time.Date(2024, 5, 10, 8, 0, 0, 0, time.UTC),
			Direction:   DirectionIncome,
			AmountCents: 150000,
			Currency:    "PEN",
			Category:    "salary",
			Source:      "bank",
			Confidence:  0.9,
		},
		{
			ID:          "tx-none-high",
			EmailDate:   time.Date(2024, 5, 12, 9, 0, 0, 0, time.UTC),
			Direction:   "none",
			AmountCents: 5000,
			Currency:    "PEN",
			Category:    "other",
			Source:      "bank",
			Confidence:  0.99,
		},
		{
			ID:          "tx-none-low",
			EmailDate:   time.Date(2024, 5, 13, 9, 0, 0, 0, time.UTC),
			Direction:   "none",
			AmountCents: 900,
			Currency:    "PEN",
			Category:    "other",
			Source:      "other",
			Confidence:  0.3,
		},
	}

	out := renderFixture(t, txs)
	summary := between(t, out, "| Resumen | Valor |", "\n\n")
	for _, want := range []string{
		"| Ingresos | 1 |",
		"| Total ingresos | S/ 1500.00 |",
		"| Gastos | 1 |",
		"| Total gastos | S/ 25.00 |",
		"| Sin clasificar | 0 |",
		"| Baja confianza (revisar) | 0 |",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary =\n%s\nwant it to contain %q", summary, want)
		}
	}
	if strings.Contains(summary, "S/ 50.00") || strings.Contains(summary, "S/ 9.00") {
		t.Fatalf("summary =\n%s\nwant the not-a-transaction amounts kept out of the totals", summary)
	}
}

// TestWriteCSVNewColumns covers the three trailing columns the report and the
// dashboard read: internal_transfer, duplicate_of and format_id.
func TestWriteCSVNewColumns(t *testing.T) {
	txs := []Transaction{{
		ID:               "tx-1",
		EmailFrom:        "notificaciones@yape.pe",
		EmailSubject:     "Yapeaste S/ 50.00 a Diego Andia",
		EmailDate:        time.Date(2024, 5, 1, 10, 30, 0, 0, time.UTC),
		Direction:        DirectionExpense,
		AmountCents:      5000,
		Currency:         "PEN",
		Counterparty:     "Diego Andia",
		Category:         "other",
		Source:           "other",
		Confidence:       0.98,
		InternalTransfer: true,
		DuplicateOf:      "tx-0",
		FormatID:         "yape-yapeaste",
	}}

	var buf bytes.Buffer
	if err := WriteCSV(&buf, txs); err != nil {
		t.Fatalf("WriteCSV() error = %v, want nil", err)
	}
	if !strings.Contains(buf.String(), ",0.98,true,tx-0,yape-yapeaste") {
		t.Fatalf("CSV =\n%s\nwant the internal_transfer, duplicate_of and format_id columns", buf.String())
	}
	if !strings.Contains(buf.String(), "confidence,internal_transfer,duplicate_of,format_id") {
		t.Fatalf("CSV =\n%s\nwant the three trailing header columns", buf.String())
	}
}

// TestReadCSVLegacyHeader covers the back-compatible read: a CSV written before
// the new columns existed still loads, with their zero values.
func TestReadCSVLegacyHeader(t *testing.T) {
	const legacy = `id,email_from,email_subject,email_date,direction,amount_cents,currency,counterparty,category,source,confidence
tx-1,notificaciones@yape.pe,Yape: pagaste S/ 25.00,2024-05-01T10:30:00Z,expense,2500,PEN,Juan Perez,transfer,yape,0.90
`
	txs, err := ReadCSV(strings.NewReader(legacy))
	if err != nil {
		t.Fatalf("ReadCSV(legacy header) error = %v, want nil", err)
	}
	if len(txs) != 1 {
		t.Fatalf("ReadCSV() returned %d transactions, want 1", len(txs))
	}
	tx := txs[0]
	if tx.ID != "tx-1" || tx.AmountCents != 2500 || tx.Counterparty != "Juan Perez" {
		t.Fatalf("transaction = %#v, want the legacy row parsed", tx)
	}
	if tx.InternalTransfer || tx.DuplicateOf != "" || tx.FormatID != "" {
		t.Fatalf("transaction = %#v, want the new columns defaulted on a legacy row", tx)
	}
}

// TestRenderMarkdownExcludesInternalAndDuplicates covers net-expense reporting:
// internal transfers and duplicates are counted and totalled on their own lines
// but stay out of the income and expense sums, and their rows are marked.
func TestRenderMarkdownExcludesInternalAndDuplicates(t *testing.T) {
	txs := []Transaction{
		{
			ID:               "tx-internal",
			EmailDate:        time.Date(2024, 5, 20, 10, 0, 0, 0, time.UTC),
			Direction:        DirectionIncome,
			AmountCents:      150000,
			Currency:         "PEN",
			Counterparty:     "Diego Andia",
			Category:         "transfer",
			Source:           "other",
			Confidence:       0.98,
			InternalTransfer: true,
		},
		{
			ID:           "tx-expense",
			EmailDate:    time.Date(2024, 5, 21, 10, 0, 0, 0, time.UTC),
			Direction:    DirectionExpense,
			AmountCents:  2500,
			Currency:     "PEN",
			Counterparty: "Juan Perez",
			Category:     "transfer",
			Source:       "other",
			Confidence:   0.98,
		},
		{
			ID:           "tx-duplicate",
			EmailDate:    time.Date(2024, 5, 21, 10, 5, 0, 0, time.UTC),
			Direction:    DirectionExpense,
			AmountCents:  2500,
			Currency:     "PEN",
			Counterparty: "Juan Perez",
			Category:     "transfer",
			Source:       "other",
			Confidence:   0.98,
			DuplicateOf:  "tx-expense",
		},
	}

	out := renderFixture(t, txs)
	summary := between(t, out, "| Resumen | Valor |", "\n\n")
	for _, want := range []string{
		"| Ingresos | 0 |",
		"| Total ingresos | 0.00 |",
		"| Gastos | 1 |",
		"| Total gastos | S/ 25.00 |",
		"Transferencias internas: 1 (S/ 1500.00) — no cuentan",
		"Duplicados: 1 (S/ 25.00)",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary =\n%s\nwant it to contain %q", summary, want)
		}
	}
	if !strings.Contains(out, "| income (interna) |") {
		t.Fatalf("report =\n%s\nwant the internal row marked", out)
	}
	if !strings.Contains(out, "| expense (dup) |") {
		t.Fatalf("report =\n%s\nwant the duplicate row marked", out)
	}
	if !strings.Contains(out, "| expense |") {
		t.Fatalf("report =\n%s\nwant the kept expense row unmarked", out)
	}
}
