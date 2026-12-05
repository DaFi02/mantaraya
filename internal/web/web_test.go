package web

import (
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"finance-agent/internal/agent"
)

// writeTransactions stores txs as transactions.csv under dir.
func writeTransactions(t *testing.T, dir string, txs []agent.Transaction) {
	t.Helper()
	path := filepath.Join(dir, "transactions.csv")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	defer f.Close()
	if err := agent.WriteCSV(f, txs); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// testTransactions is one expense and one income, with the income newer so the
// descending date order is observable.
func testTransactions() []agent.Transaction {
	return []agent.Transaction{
		{
			ID:           "tx-1",
			EmailFrom:    "notificaciones@yape.pe",
			EmailSubject: "Yape: pagaste S/ 25.00",
			EmailDate:    time.Date(2024, 5, 1, 10, 30, 0, 0, time.UTC),
			Direction:    agent.DirectionExpense,
			AmountCents:  2500,
			Currency:     "PEN",
			Counterparty: "Juan Perez",
			Category:     "transfer",
			Source:       "yape",
			Confidence:   0.9,
		},
		{
			ID:           "tx-2",
			EmailFrom:    "alertas@bcp.com.pe",
			EmailSubject: "Abono de haberes",
			EmailDate:    time.Date(2024, 5, 2, 8, 0, 0, 0, time.UTC),
			Direction:    agent.DirectionIncome,
			AmountCents:  150000,
			Currency:     "PEN",
			Counterparty: "BCP",
			Category:     "salary",
			Source:       "bank",
			Confidence:   0.95,
		},
	}
}

// serve renders one response of a fresh handler for dataDir.
func serve(t *testing.T, dataDir string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	Handler(Deps{DataDir: dataDir}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	return rec.Code, rec.Body.String()
}

// TestHandlerNoData covers a missing transactions.csv: HTTP 200 with the
// friendly empty page instead of an error.
func TestHandlerNoData(t *testing.T) {
	code, body := serve(t, t.TempDir())

	if code != http.StatusOK {
		t.Fatalf("status = %d, want %d", code, http.StatusOK)
	}
	for _, want := range []string{"finance-agent", "No transactions yet", "analyze"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body =\n%s\nwant it to contain %q", body, want)
		}
	}
	if strings.Contains(body, "<table") {
		t.Fatalf("body =\n%s\nwant no transactions table on the empty page", body)
	}
}

// TestHandlerEmptyData covers a CSV that exists but has no rows or is empty:
// both render the same empty page with HTTP 200.
func TestHandlerEmptyData(t *testing.T) {
	t.Run("header only", func(t *testing.T) {
		dir := t.TempDir()
		writeTransactions(t, dir, nil)
		code, body := serve(t, dir)
		if code != http.StatusOK {
			t.Fatalf("status = %d, want %d", code, http.StatusOK)
		}
		if !strings.Contains(body, "No transactions yet") {
			t.Fatalf("body =\n%s\nwant the empty page", body)
		}
	})

	t.Run("zero bytes", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "transactions.csv")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatalf("create %s: %v", path, err)
		}
		code, body := serve(t, dir)
		if code != http.StatusOK {
			t.Fatalf("status = %d, want %d", code, http.StatusOK)
		}
		if !strings.Contains(body, "No transactions yet") {
			t.Fatalf("body =\n%s\nwant the empty page", body)
		}
	})
}

// TestHandlerListsTransactions covers the one page: both rows with humanized
// amounts, dates, fields and the direction badge class, income before expense
// because the date order is descending.
func TestHandlerListsTransactions(t *testing.T) {
	dir := t.TempDir()
	writeTransactions(t, dir, testTransactions())

	code, body := serve(t, dir)
	if code != http.StatusOK {
		t.Fatalf("status = %d, want %d", code, http.StatusOK)
	}
	for _, want := range []string{
		"finance-agent",
		"2024-05-01 10:30",
		"2024-05-02 08:00",
		"Yape: pagaste S/ 25.00",
		"Abono de haberes",
		"Juan Perez",
		"transfer",
		"yape",
		"bank",
		"S/ 25.00",
		"S/ 1500.00",
		"0.90",
		"0.95",
		`class="badge expense"`,
		`class="badge income"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("body =\n%s\nwant it to contain %q", body, want)
		}
	}

	income := strings.Index(body, "Abono de haberes")
	expense := strings.Index(body, "Yape: pagaste")
	if income < 0 || expense < 0 {
		t.Fatalf("body =\n%s\nwant both transaction rows", body)
	}
	if income > expense {
		t.Fatalf("body =\n%s\nwant the 2024-05-02 income row before the 2024-05-01 expense row", body)
	}

	// Summary cards: total, income count + sum, expense count + sum, unknown.
	for _, want := range []string{
		`(?s)<span class="label">Transactions</span>\s*<span class="value">2</span>`,
		`(?s)<span class="label">Income</span>\s*<span class="value">1</span>`,
		`(?s)<span class="label">Expense</span>\s*<span class="value">1</span>`,
		`(?s)<span class="label">Unknown</span>\s*<span class="value">0</span>`,
	} {
		if !regexp.MustCompile(want).MatchString(body) {
			t.Fatalf("body =\n%s\nwant the summary card matching %q", body, want)
		}
	}
}

// TestHandlerSortsByDateThenID covers deterministic ordering for transactions
// with the same date: the ID breaks the tie, ascending.
func TestHandlerSortsByDateThenID(t *testing.T) {
	sameDate := time.Date(2024, 6, 1, 12, 0, 0, 0, time.UTC)
	txs := []agent.Transaction{
		{ID: "tx-2", EmailSubject: "second row", EmailDate: sameDate, Direction: agent.DirectionUnknown, Currency: "PEN"},
		{ID: "tx-1", EmailSubject: "first row", EmailDate: sameDate, Direction: agent.DirectionUnknown, Currency: "PEN"},
		{ID: "tx-3", EmailSubject: "third row", EmailDate: sameDate, Direction: agent.DirectionUnknown, Currency: "PEN"},
	}
	dir := t.TempDir()
	writeTransactions(t, dir, txs)

	code, body := serve(t, dir)
	if code != http.StatusOK {
		t.Fatalf("status = %d, want %d", code, http.StatusOK)
	}
	first := strings.Index(body, "first row")
	second := strings.Index(body, "second row")
	third := strings.Index(body, "third row")
	if first < 0 || second < 0 || third < 0 {
		t.Fatalf("body =\n%s\nwant all three rows", body)
	}
	if first > second || second > third {
		t.Fatalf("body =\n%s\nwant rows ordered by ID asc on equal dates", body)
	}
}

// TestHandlerDirectionClassAllowlist covers the badge class: an unexpected
// stored direction never reaches the class attribute.
func TestHandlerDirectionClassAllowlist(t *testing.T) {
	txs := []agent.Transaction{
		{
			ID:           "tx-inject",
			EmailFrom:    "yape@example.test",
			EmailSubject: "hostile direction",
			EmailDate:    time.Date(2024, 6, 2, 9, 0, 0, 0, time.UTC),
			Direction:    `income" onmouseover="alert(1)`,
			Currency:     "PEN",
		},
	}
	dir := t.TempDir()
	writeTransactions(t, dir, txs)

	code, body := serve(t, dir)
	if code != http.StatusOK {
		t.Fatalf("status = %d, want %d", code, http.StatusOK)
	}
	if !strings.Contains(body, `class="badge unknown"`) {
		t.Fatalf("body =\n%s\nwant the unknown badge for an unexpected direction", body)
	}
	if strings.Contains(body, "onmouseover") {
		t.Fatalf("body =\n%s\nwant the stored direction kept out of the markup", body)
	}
}

// TestHandlerEscapesData covers html/template auto-escaping: email content is
// rendered as text, never as markup.
func TestHandlerEscapesData(t *testing.T) {
	txs := []agent.Transaction{
		{
			ID:           "tx-hostile",
			EmailFrom:    `<script>alert("from")</script>`,
			EmailSubject: `<img src=x onerror=alert("subject")>`,
			EmailDate:    time.Date(2024, 6, 3, 9, 0, 0, 0, time.UTC),
			Direction:    agent.DirectionUnknown,
			AmountCents:  100,
			Currency:     "PEN",
			Counterparty: `<b>bold</b>`,
			Category:     `<i>cat</i>`,
			Source:       `<u>src</u>`,
			Confidence:   0.1,
		},
	}
	dir := t.TempDir()
	writeTransactions(t, dir, txs)

	code, body := serve(t, dir)
	if code != http.StatusOK {
		t.Fatalf("status = %d, want %d", code, http.StatusOK)
	}
	for _, unwanted := range []string{"<script>alert", "<img src=x", "<b>bold", "<i>cat", "<u>src"} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("body =\n%s\nwant %q escaped", body, unwanted)
		}
	}
	for _, want := range []string{"&lt;script&gt;", "&lt;img", "&lt;b&gt;bold", "&lt;i&gt;cat", "&lt;u&gt;src"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body =\n%s\nwant it to contain the escaped text %q", body, want)
		}
	}
}

// TestHandlerReloadsEachRequest covers the fresh read: the same handler shows
// transactions written after an earlier request.
func TestHandlerReloadsEachRequest(t *testing.T) {
	dir := t.TempDir()
	h := Handler(Deps{DataDir: dir})

	before := httptest.NewRecorder()
	h.ServeHTTP(before, httptest.NewRequest(http.MethodGet, "/", nil))
	if before.Code != http.StatusOK {
		t.Fatalf("first status = %d, want %d", before.Code, http.StatusOK)
	}
	if !strings.Contains(before.Body.String(), "No transactions yet") {
		t.Fatalf("first body =\n%s\nwant the empty page", before.Body.String())
	}

	writeTransactions(t, dir, testTransactions())

	after := httptest.NewRecorder()
	h.ServeHTTP(after, httptest.NewRequest(http.MethodGet, "/", nil))
	if after.Code != http.StatusOK {
		t.Fatalf("second status = %d, want %d", after.Code, http.StatusOK)
	}
	if !strings.Contains(after.Body.String(), "Abono de haberes") {
		t.Fatalf("second body =\n%s\nwant the transactions written after the first request", after.Body.String())
	}
}

// TestServerRealListener covers the served page over a real loopback listener:
// GET / returns the HTML page.
func TestServerRealListener(t *testing.T) {
	dir := t.TempDir()
	writeTransactions(t, dir, testTransactions())

	srv := httptest.NewServer(Handler(Deps{DataDir: dir}))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatalf("GET %s: %v", srv.URL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
		t.Fatalf("Content-Type = %q, want text/html", got)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	for _, want := range []string{"finance-agent", "Abono de haberes", "S/ 1500.00"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("body =\n%s\nwant it to contain %q", body, want)
		}
	}
}

// TestHandlerExcludesNoneFromTotals covers the "not a transaction" direction
// in the CSV: the row is listed, but its amount never reaches the income or
// expense cards, whatever its confidence.
func TestHandlerExcludesNoneFromTotals(t *testing.T) {
	txs := append(testTransactions(), agent.Transaction{
		ID:           "tx-none",
		EmailFrom:    "promos@yape.pe",
		EmailSubject: "Yape: Promos de la semana",
		EmailDate:    time.Date(2024, 5, 3, 9, 0, 0, 0, time.UTC),
		Direction:    "none",
		AmountCents:  5000,
		Currency:     "PEN",
		Category:     "other",
		Source:       "yape",
		Confidence:   0.99,
	})
	dir := t.TempDir()
	writeTransactions(t, dir, txs)

	code, body := serve(t, dir)
	if code != http.StatusOK {
		t.Fatalf("status = %d, want %d", code, http.StatusOK)
	}
	cards := between(t, body, `<section class="cards">`, "</section>")
	for _, want := range []string{
		`(?s)<span class="label">Income</span>\s*<span class="value">1</span>`,
		`(?s)<span class="label">Expense</span>\s*<span class="value">1</span>`,
		"<li>S/ 1500.00</li>",
		"<li>S/ 25.00</li>",
	} {
		if !regexp.MustCompile(want).MatchString(cards) {
			t.Fatalf("cards =\n%s\nwant %q", cards, want)
		}
	}
	if strings.Contains(cards, "S/ 50.00") {
		t.Fatalf("cards =\n%s\nwant the not-a-transaction amount kept out of the totals", cards)
	}
	if !strings.Contains(body, "Yape: Promos de la semana") {
		t.Fatalf("body =\n%s\nwant the not-a-transaction row listed for auditability", body)
	}
}

// between returns the slice of s from the first occurrence of start to the
// first occurrence of end after it.
func between(t *testing.T, s, start, end string) string {
	t.Helper()
	i := strings.Index(s, start)
	if i < 0 {
		t.Fatalf("page does not contain %q:\n%s", start, s)
	}
	rest := s[i+len(start):]
	j := strings.Index(rest, end)
	if j < 0 {
		t.Fatalf("page does not contain %q after %q:\n%s", end, start, s)
	}
	return rest[:j]
}

// TestHandlerExcludesInternalAndDuplicatesFromTotals covers net totals: the
// internal transfer and the duplicate row are listed and badged, but their
// amounts never reach the income or expense currency totals.
func TestHandlerExcludesInternalAndDuplicatesFromTotals(t *testing.T) {
	txs := []agent.Transaction{
		{
			ID:               "tx-internal",
			EmailFrom:        "notificaciones@yape.pe",
			EmailSubject:     "Yapeaste S/ 25.00 a Diego Andia",
			EmailDate:        time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC),
			Direction:        agent.DirectionExpense,
			AmountCents:      2500,
			Currency:         "PEN",
			Counterparty:     "Diego Andia",
			Category:         "other",
			Source:           "other",
			Confidence:       0.98,
			InternalTransfer: true,
			FormatID:         "yape-yapeaste",
		},
		{
			ID:           "tx-duplicate",
			EmailFrom:    "notificaciones@yape.pe",
			EmailSubject: "Yapeaste S/ 10.00 a Juan Perez",
			EmailDate:    time.Date(2024, 5, 2, 10, 0, 0, 0, time.UTC),
			Direction:    agent.DirectionExpense,
			AmountCents:  1000,
			Currency:     "PEN",
			Counterparty: "Juan Perez",
			Category:     "other",
			Source:       "other",
			Confidence:   0.98,
			DuplicateOf:  "tx-original",
		},
		{
			ID:           "tx-income",
			EmailFrom:    "alertas@bcp.com.pe",
			EmailSubject: "Abono de haberes",
			EmailDate:    time.Date(2024, 5, 3, 8, 0, 0, 0, time.UTC),
			Direction:    agent.DirectionIncome,
			AmountCents:  150000,
			Currency:     "PEN",
			Counterparty: "ACME SAC",
			Category:     "salary",
			Source:       "bank",
			Confidence:   0.98,
		},
	}
	dir := t.TempDir()
	writeTransactions(t, dir, txs)

	code, body := serve(t, dir)
	if code != http.StatusOK {
		t.Fatalf("status = %d, want %d", code, http.StatusOK)
	}

	cards := between(t, body, `<section class="cards">`, "</section>")
	if !strings.Contains(cards, "<li>S/ 1500.00</li>") {
		t.Fatalf("cards =\n%s\nwant the income total", cards)
	}
	for _, unwanted := range []string{"<li>S/ 25.00</li>", "<li>S/ 10.00</li>"} {
		if strings.Contains(cards, unwanted) {
			t.Fatalf("cards =\n%s\nwant %q kept out of the totals", cards, unwanted)
		}
	}

	for _, want := range []string{
		`class="badge internal">internal<`,
		`class="badge duplicate">duplicate<`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("body =\n%s\nwant the fixed badge %q", body, want)
		}
	}
}

// serveIn renders one response of a fresh handler for dataDir whose clock is
// pinned to now and whose display location is tz (nil keeps UTC).
func serveIn(t *testing.T, dataDir string, now time.Time, tz *time.Location) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	Handler(Deps{DataDir: dataDir, Now: func() time.Time { return now }, TZ: tz}).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	return rec.Code, rec.Body.String()
}

// TestHandlerRendersInTimezone covers the display location: with TZ set, the
// "Rendered at" line and the table dates carry that zone's offset and date,
// while a nil TZ keeps the UTC rendering.
func TestHandlerRendersInTimezone(t *testing.T) {
	lima, err := time.LoadLocation("America/Lima")
	if err != nil {
		t.Fatalf("load America/Lima: %v", err)
	}
	// 12:00 UTC is 07:00 in Lima on the same date; the fixture dates are
	// 10:30 and 08:00 UTC, which are 05:30 and 03:00 in Lima.
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	t.Run("Lima", func(t *testing.T) {
		dir := t.TempDir()
		writeTransactions(t, dir, testTransactions())

		code, body := serveIn(t, dir, now, lima)
		if code != http.StatusOK {
			t.Fatalf("status = %d, want %d", code, http.StatusOK)
		}
		// The template escapes the "+" of the offset as an HTML entity, so read
		// the rendered text.
		body = html.UnescapeString(body)
		for _, want := range []string{
			"Rendered at 2026-12-15 07:00:00 -05:00",
			"2024-05-01 05:30",
			"2024-05-02 03:00",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("body =\n%s\nwant it to contain %q", body, want)
			}
		}
	})

	t.Run("nil TZ keeps UTC", func(t *testing.T) {
		dir := t.TempDir()
		writeTransactions(t, dir, testTransactions())

		code, body := serveIn(t, dir, now, nil)
		if code != http.StatusOK {
			t.Fatalf("status = %d, want %d", code, http.StatusOK)
		}
		body = html.UnescapeString(body)
		for _, want := range []string{
			"Rendered at 2026-12-15 12:00:00 +00:00",
			"2024-05-01 10:30",
			"2024-05-02 08:00",
		} {
			if !strings.Contains(body, want) {
				t.Fatalf("body =\n%s\nwant it to contain %q", body, want)
			}
		}
	})
}

// TestHandlerPreservesUtcDefaultsWithoutTimezone covers the previous behavior of
// a handler without TZ: the table dates and the Rendered line are the UTC ones
// the page always showed.
func TestHandlerPreservesUtcDefaultsWithoutTimezone(t *testing.T) {
	dir := t.TempDir()
	writeTransactions(t, dir, testTransactions())

	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	code, body := serveIn(t, dir, now, nil)
	if code != http.StatusOK {
		t.Fatalf("status = %d, want %d", code, http.StatusOK)
	}
	card := between(t, body, `<section class="cards">`, "</section>")
	if !strings.Contains(card, "<li>S/ 1500.00</li>") {
		t.Fatalf("cards =\n%s\nwant the unchanged UTC totals", card)
	}
	if !strings.Contains(body, "2024-05-02 08:00") {
		t.Fatalf("body =\n%s\nwant the UTC table date", body)
	}
}
