package web

import (
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"finance-agent/internal/agent"
)

// dashboardNow is the clock the dashboard tests pin, so "last 30 days",
// "current month" and "previous month" are fixed.
var dashboardNow = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

// dashboardTransactions is the fixture of the v2 sections: two current-month
// expenses, one previous-month expense, an internal transfer, a duplicate, a
// USD expense and an income.
func dashboardTransactions() []agent.Transaction {
	return []agent.Transaction{
		{
			ID:           "tx-food-1",
			EmailFrom:    "notificaciones@yape.pe",
			EmailSubject: "Yapeaste S/ 120.00 a Maria Torres",
			EmailDate:    time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC),
			Direction:    agent.DirectionExpense,
			AmountCents:  12000,
			Currency:     "PEN",
			Category:     "food",
			Source:       "yape",
			Confidence:   0.98,
		},
		{
			ID:           "tx-food-2",
			EmailFrom:    "notificaciones@yape.pe",
			EmailSubject: "Pago de menu",
			EmailDate:    time.Date(2026, 12, 5, 13, 0, 0, 0, time.UTC),
			Direction:    agent.DirectionExpense,
			AmountCents:  3000,
			Currency:     "PEN",
			Category:     "food",
			Source:       "yape",
			Confidence:   0.9,
		},
		{
			ID:           "tx-transport",
			EmailFrom:    "alertas@bcp.com.pe",
			EmailSubject: "Consumo con tu tarjeta",
			EmailDate:    time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC),
			Direction:    agent.DirectionExpense,
			AmountCents:  5000,
			Currency:     "PEN",
			Category:     "transport",
			Source:       "bank",
			Confidence:   0.98,
		},
		{
			ID:               "tx-internal",
			EmailFrom:        "notificaciones@yape.pe",
			EmailSubject:     "Yapeaste S/ 90.00 a Diego Andia",
			EmailDate:        time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC),
			Direction:        agent.DirectionExpense,
			AmountCents:      9000,
			Currency:         "PEN",
			Category:         "transfer",
			Source:           "yape",
			Confidence:       0.98,
			InternalTransfer: true,
		},
		{
			ID:           "tx-duplicate",
			EmailFrom:    "notificaciones@yape.pe",
			EmailSubject: "Yapeaste S/ 20.00 a Juan Perez",
			EmailDate:    time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC),
			Direction:    agent.DirectionExpense,
			AmountCents:  2000,
			Currency:     "PEN",
			Category:     "other",
			Source:       "yape",
			Confidence:   0.9,
			DuplicateOf:  "tx-food-1",
		},
		{
			ID:           "tx-usd",
			EmailFrom:    "alertas@bcp.com.pe",
			EmailSubject: "Consumo en dolares",
			EmailDate:    time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC),
			Direction:    agent.DirectionExpense,
			AmountCents:  1000,
			Currency:     "USD",
			Category:     "food",
			Source:       "bank",
			Confidence:   0.9,
		},
		{
			ID:           "tx-income",
			EmailFrom:    "alertas@bcp.com.pe",
			EmailSubject: "Abono de haberes",
			EmailDate:    time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC),
			Direction:    agent.DirectionIncome,
			AmountCents:  150000,
			Currency:     "PEN",
			Category:     "salary",
			Source:       "bank",
			Confidence:   0.95,
		},
	}
}

// serveAt renders the page of a handler whose clock is pinned to now.
func serveAt(t *testing.T, dir string, now time.Time) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	Handler(Deps{DataDir: dir, Now: func() time.Time { return now }}).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	return rec.Code, rec.Body.String()
}

// TestHandlerDashboardSections covers the v2 sections: the 30-day SVG chart in
// PEN with the USD footnote, the category ranking of net PEN expense and the
// current-vs-previous month table with its delta.
func TestHandlerDashboardSections(t *testing.T) {
	dir := t.TempDir()
	writeTransactions(t, dir, dashboardTransactions())

	code, body := serveAt(t, dir, dashboardNow)
	if code != http.StatusOK {
		t.Fatalf("status = %d, want %d", code, http.StatusOK)
	}
	// Read the rendered text: html/template encodes some characters of the
	// data (the "+" of a positive delta, for one) as HTML entities.
	body = html.UnescapeString(body)

	days := between(t, body, `<section class="dash days">`, "</section>")
	for _, want := range []string{
		"Actividad por día",
		"<svg",
		// 12000 cents is the tallest day (360 units) and 3000 is a quarter of
		// it (90 units), so the bar widths are proportional.
		`width="360"`,
		`width="90"`,
		"S/ 120.00",
		"S/ 30.00",
		"USD 10.00",
	} {
		if !strings.Contains(days, want) {
			t.Fatalf("days section =\n%s\nwant it to contain %q", days, want)
		}
	}

	categories := between(t, body, `<section class="dash categories">`, "</section>")
	for _, want := range []string{
		"Por categoría",
		"food",
		"transport",
		"75.0%",
		"25.0%",
		"S/ 150.00",
		"S/ 50.00",
	} {
		if !strings.Contains(categories, want) {
			t.Fatalf("categories section =\n%s\nwant it to contain %q", categories, want)
		}
	}
	// The internal transfer and the duplicate are net expense of no category.
	if strings.Contains(categories, `<span class="cat-name">transfer</span>`) {
		t.Fatalf("categories section =\n%s\nwant internal transfers excluded", categories)
	}

	months := between(t, body, `<section class="dash months">`, "</section>")
	for _, want := range []string{
		"Mes comparado",
		"2026-12",
		"2026-11",
		"S/ 150.00",
		"S/ 50.00",
		"+200.0%",
	} {
		if !strings.Contains(months, want) {
			t.Fatalf("months section =\n%s\nwant it to contain %q", months, want)
		}
	}
}

// TestHandlerRefreshesOnEvents covers the inline script: the page listens to the
// SSE endpoint and reloads itself when a refresh event arrives.
func TestHandlerRefreshesOnEvents(t *testing.T) {
	dir := t.TempDir()
	writeTransactions(t, dir, dashboardTransactions())

	code, body := serveAt(t, dir, dashboardNow)
	if code != http.StatusOK {
		t.Fatalf("status = %d, want %d", code, http.StatusOK)
	}
	for _, want := range []string{`new EventSource("/events")`, `"refresh"`, "location.reload()"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body =\n%s\nwant it to contain %q", body, want)
		}
	}
}

// TestHandlerDashboardAbsentWithoutData covers the empty page: without
// transactions the v2 sections are left out of the friendly empty message.
func TestHandlerDashboardAbsentWithoutData(t *testing.T) {
	code, body := serveAt(t, t.TempDir(), dashboardNow)
	if code != http.StatusOK {
		t.Fatalf("status = %d, want %d", code, http.StatusOK)
	}
	if !strings.Contains(body, "No transactions yet") {
		t.Fatalf("body =\n%s\nwant the empty page", body)
	}
	for _, unwanted := range []string{"<svg", "Actividad por día", "Por categoría", "Mes comparado"} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("body =\n%s\nwant %q left out without data", body, unwanted)
		}
	}
}

// TestMonthDelta covers the delta cell of the month comparison, including the
// months with no expense to compare.
func TestMonthDelta(t *testing.T) {
	tests := []struct {
		name              string
		current, previous int64
		want              string
	}{
		{name: "growth", current: 15000, previous: 5000, want: "+200.0%"},
		{name: "drop", current: 5000, previous: 10000, want: "-50.0%"},
		{name: "no change", current: 5000, previous: 5000, want: "+0.0%"},
		{name: "first expense", current: 5000, previous: 0, want: "n/a"},
		{name: "no expense at all", current: 0, previous: 0, want: "n/a"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := monthDelta(tt.current, tt.previous); got != tt.want {
				t.Fatalf("monthDelta(%d, %d) = %q, want %q", tt.current, tt.previous, got, tt.want)
			}
		})
	}
}

// dayRow returns the activity chart group of one day label.
func dayRow(t *testing.T, days, label string) string {
	t.Helper()
	for _, group := range strings.Split(days, "<g>") {
		if strings.Contains(group, ">"+label+"</text>") {
			return group
		}
	}
	t.Fatalf("days section =\n%s\nwant a row for %q", days, label)
	return ""
}

// TestDashboardDayHeadingsUseTimezone covers the daily chart and the month
// comparison under a display location: an amount posted at 03:00 UTC is the
// previous day in Lima, so it lands on that day's heading and that month's
// title.
func TestDashboardDayHeadingsUseTimezone(t *testing.T) {
	lima, err := time.LoadLocation("America/Lima")
	if err != nil {
		t.Fatalf("load America/Lima: %v", err)
	}
	dir := t.TempDir()
	writeTransactions(t, dir, []agent.Transaction{{
		ID:           "tx-lima-night",
		EmailFrom:    "notificaciones@yape.pe",
		EmailSubject: "Pago de menu",
		EmailDate:    time.Date(2026, 12, 11, 3, 0, 0, 0, time.UTC),
		Direction:    agent.DirectionExpense,
		AmountCents:  4500,
		Currency:     "PEN",
		Category:     "food",
		Source:       "yape",
		Confidence:   0.9,
	}})

	rec := httptest.NewRecorder()
	Handler(Deps{DataDir: dir, Now: func() time.Time { return dashboardNow }, TZ: lima}).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	body := html.UnescapeString(rec.Body.String())

	days := between(t, body, `<section class="dash days">`, "</section>")
	if got := dayRow(t, days, "2026-12-10"); !strings.Contains(got, "S/ 45.00") {
		t.Fatalf("2026-12-10 row =\n%s\nwant the amount of a 03:00 UTC movement", got)
	}
	if got := dayRow(t, days, "2026-12-11"); strings.Contains(got, "S/ 45.00") {
		t.Fatalf("2026-12-11 row =\n%s\nwant no amount in Lima, where it is still the 10th", got)
	}

	months := between(t, body, `<section class="dash months">`, "</section>")
	for _, want := range []string{"2026-12", "S/ 45.00"} {
		if !strings.Contains(months, want) {
			t.Fatalf("months section =\n%s\nwant it to contain %q", months, want)
		}
	}
}
