// Package web serves a read-only HTML view of the classified transactions.
package web

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"finance-agent/internal/agent"
)

// transactionsFile is the CSV written by "finance-agent analyze" inside the
// data dir.
const transactionsFile = "transactions.csv"

// Deps are the inputs of the transactions page.
type Deps struct {
	// DataDir is the directory that holds transactions.csv.
	DataDir string
	// Now is the clock of the relative dashboard sections (the 30-day window
	// and the month comparison). Nil uses time.Now.
	Now func() time.Time
	// Transactions loads the classified transactions when the database is the
	// source of truth. Nil reads transactions.csv from DataDir, which keeps the
	// file mode working unchanged.
	Transactions func(ctx context.Context) ([]agent.Transaction, error)
	// DashToken is the dashboard access token (DashEnvToken). Empty means the
	// page is served unprotected, so it warns about it.
	DashToken string
	// TZ is the location every user-facing date is rendered in. Nil keeps UTC.
	TZ *time.Location
}

// Handler returns the http.Handler that serves the single transactions page.
// The CSV is read fresh on every request, so the page always shows the data of
// the last analyze run.
func Handler(deps Deps) http.Handler {
	now := deps.Now
	if now == nil {
		now = time.Now
	}
	return &handler{
		dataDir:      deps.DataDir,
		now:          now,
		tz:           displayLocation(deps.TZ),
		transactions: deps.Transactions,
		dashToken:    deps.DashToken,
		page:         template.Must(template.New("page").Parse(pageTemplate)),
	}
}

// displayLocation returns the location every user-facing date is rendered in. A
// nil location keeps UTC, the rendering of a Deps without TZ.
func displayLocation(loc *time.Location) *time.Location {
	if loc == nil {
		return time.UTC
	}
	return loc
}

type handler struct {
	dataDir      string
	now          func() time.Time
	tz           *time.Location
	transactions func(ctx context.Context) ([]agent.Transaction, error)
	dashToken    string
	page         *template.Template
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	txs, err := h.loadTransactions(r.Context())
	if err != nil {
		http.Error(w, "failed to read transactions: "+err.Error(), http.StatusInternalServerError)
		return
	}

	data := buildPage(txs, h.now(), h.tz)
	data.Nonce = nonceFor(w, r)
	data.Unprotected = h.dashToken == ""

	var buf bytes.Buffer
	if err := h.page.Execute(&buf, data); err != nil {
		http.Error(w, "failed to render page: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(buf.Bytes())
}

// loadTransactions returns the transactions of the page: the configured loader
// (the database store) when one is set, the CSV of the data dir otherwise.
func (h *handler) loadTransactions(ctx context.Context) ([]agent.Transaction, error) {
	if h.transactions != nil {
		return h.transactions(ctx)
	}
	return readTransactions(h.dataDir)
}

// readTransactions loads the transactions CSV directly from the data dir. A
// missing or empty file is not an error: it yields no transactions, which the
// page renders as the "no data yet" message.
func readTransactions(dataDir string) ([]agent.Transaction, error) {
	data, err := os.ReadFile(filepath.Join(dataDir, transactionsFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	txs, err := agent.ReadCSV(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return txs, nil
}

// pageData is what the template renders.
type pageData struct {
	// RenderedAt is the page generation time, in the display location.
	RenderedAt string
	// Empty is true when there is no transaction to list.
	Empty bool
	// Total is the number of transactions.
	Total int
	// Income and Expense carry the per-currency totals of their direction.
	Income  directionSummary
	Expense directionSummary
	// Unknown is the number of unclassified transactions.
	Unknown int
	// Transactions are the table rows, newest first.
	Transactions []row

	// ChartWidth, ChartHeight, BarX, BarHeight and AmountX are the fixed
	// geometry of the activity SVG.
	ChartWidth  int
	ChartHeight int
	BarX        int
	BarHeight   int
	AmountX     int
	// Days are the activity rows of the last 30 days, oldest first.
	Days []dayBar
	// USDNote reports the USD net expense of the activity window, which the PEN
	// chart leaves out.
	USDNote string
	// Categories is the net-expense ranking, biggest first.
	Categories []categoryRow
	// Months compares the current month with the previous one.
	Months monthComparison
	// Nonce is the Content-Security-Policy nonce the inline script carries.
	Nonce string
	// Unprotected is true when no dashboard token is configured, so the page
	// warns that anyone who reaches it sees the data.
	Unprotected bool
}

// directionSummary is the count and per-currency display totals of one
// direction.
type directionSummary struct {
	Count  int
	Totals []string
}

// row is one transaction table cell set. Every value is already display-ready.
type row struct {
	Date         string
	From         string
	Subject      string
	Direction    string
	Amount       string
	Currency     string
	Category     string
	Source       string
	Counterparty string
	Confidence   string
	// Markers are the extra badges of the row: internal transfer, duplicate.
	Markers []marker
}

// marker is one extra badge of a row. Class and Label come from the fixed sets
// below, never from stored data.
type marker struct {
	Class string
	Label string
}

// Fixed marker badges. The class is also the CSS hook, so it is allowlisted by
// construction.
var (
	internalMarker  = marker{Class: "internal", Label: "internal"}
	duplicateMarker = marker{Class: "duplicate", Label: "duplicate"}
)

// buildPage sorts the transactions and derives the summary cards, the dashboard
// sections and the table rows. now is the clock of the relative sections and tz
// the location every displayed date is rendered in.
func buildPage(txs []agent.Transaction, now time.Time, tz *time.Location) pageData {
	sorted := make([]agent.Transaction, len(txs))
	copy(sorted, txs)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if !a.EmailDate.Equal(b.EmailDate) {
			return a.EmailDate.After(b.EmailDate)
		}
		return a.ID < b.ID
	})

	data := pageData{
		RenderedAt: now.In(tz).Format("2006-01-02 15:04:05 -07:00"),
		Empty:      len(sorted) == 0,
		Total:      len(sorted),
		Income:     directionSummary{},
		Expense:    directionSummary{},
	}
	incomeTotals := currencyTotals{}
	expenseTotals := currencyTotals{}
	for _, tx := range sorted {
		direction := directionClass(tx.Direction)
		// Internal transfers and duplicates are listed but not net income or
		// expense, so their amounts stay out of the currency totals.
		countsAsNet := !tx.InternalTransfer && tx.DuplicateOf == ""
		switch direction {
		case agent.DirectionIncome:
			data.Income.Count++
			if countsAsNet {
				incomeTotals[currencyOf(tx.Currency)] += tx.AmountCents
			}
		case agent.DirectionExpense:
			data.Expense.Count++
			if countsAsNet {
				expenseTotals[currencyOf(tx.Currency)] += tx.AmountCents
			}
		default:
			data.Unknown++
		}
		data.Transactions = append(data.Transactions, row{
			Date:         tx.EmailDate.In(tz).Format("2006-01-02 15:04"),
			From:         tx.EmailFrom,
			Subject:      tx.EmailSubject,
			Direction:    direction,
			Amount:       agent.HumanizeAmount(tx.AmountCents, currencyOf(tx.Currency)),
			Currency:     currencyOf(tx.Currency),
			Category:     tx.Category,
			Source:       tx.Source,
			Counterparty: tx.Counterparty,
			Confidence:   strconv.FormatFloat(tx.Confidence, 'f', 2, 64),
			Markers:      rowMarkers(tx),
		})
	}
	data.Income.Totals = incomeTotals.humanized()
	data.Expense.Totals = expenseTotals.humanized()
	buildDashboard(&data, sorted, now, tz)
	return data
}

// currencyTotals sums amounts per ISO currency code.
type currencyTotals map[string]int64

// humanized renders the totals in alphabetical currency order, so the page is
// deterministic.
func (c currencyTotals) humanized() []string {
	currencies := make([]string, 0, len(c))
	for currency := range c {
		currencies = append(currencies, currency)
	}
	sort.Strings(currencies)

	out := make([]string, 0, len(currencies))
	for _, currency := range currencies {
		out = append(out, agent.HumanizeAmount(c[currency], currency))
	}
	return out
}

// rowMarkers returns the fixed extra badges of a row.
func rowMarkers(tx agent.Transaction) []marker {
	markers := make([]marker, 0, 2)
	if tx.InternalTransfer {
		markers = append(markers, internalMarker)
	}
	if tx.DuplicateOf != "" {
		markers = append(markers, duplicateMarker)
	}
	if len(markers) == 0 {
		return nil
	}
	return markers
}

// directionClass maps a stored direction onto the fixed badge allowlist, so the
// template never receives an arbitrary class name.
func directionClass(direction string) string {
	switch direction {
	case agent.DirectionIncome:
		return agent.DirectionIncome
	case agent.DirectionExpense:
		return agent.DirectionExpense
	}
	return agent.DirectionUnknown
}

// currencyOf normalizes a stored currency code for grouping and display.
func currencyOf(code string) string {
	if code == "" {
		return agent.DefaultCurrency
	}
	return code
}

// pageTemplate is the whole page: one embedded document, no external assets.
// html/template escapes every data cell, so email content can never inject
// markup.
const pageTemplate = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>finance-agent</title>
<style>
  :root { color-scheme: dark; }
  body { margin: 0; padding: 2rem; background: #12151b; color: #e6e9ef;
         font: 15px/1.5 -apple-system, "Segoe UI", Roboto, sans-serif; }
  header { margin-bottom: 1.5rem; }
  h1 { margin: 0; font-size: 1.5rem; letter-spacing: .01em; }
  .rendered { margin: .25rem 0 0; color: #8b93a7; font-size: .85rem; }
  .cards { display: flex; flex-wrap: wrap; gap: .75rem; margin-bottom: 1.5rem; }
  .card { min-width: 9rem; padding: .75rem 1rem; border: 1px solid #262b36;
          border-radius: .5rem; background: #181c24; }
  .card .label { display: block; color: #8b93a7; font-size: .8rem;
                 text-transform: uppercase; letter-spacing: .05em; }
  .card .value { display: block; font-size: 1.4rem; font-weight: 600; }
  .amounts { margin: .25rem 0 0; padding: 0; list-style: none; color: #9fd3a7; font-size: .85rem; }
  table { width: 100%; border-collapse: collapse; font-size: .875rem; }
  th, td { padding: .45rem .6rem; text-align: left; border-bottom: 1px solid #262b36; }
  th { color: #8b93a7; font-weight: 600; font-size: .75rem;
       text-transform: uppercase; letter-spacing: .05em; }
  tbody tr:hover { background: #181c24; }
  .badge { display: inline-block; padding: .05rem .45rem; border-radius: 999px;
           font-size: .75rem; font-weight: 600; }
  .badge.income { background: #173a24; color: #9fd3a7; }
  .badge.expense { background: #3d1c22; color: #f0a1ac; }
  .badge.unknown { background: #2a2f3a; color: #a8b0c2; }
  .badge.internal { background: #1c2f3d; color: #8fc7f0; }
  .badge.duplicate { background: #33301c; color: #e6d48f; }
  .dash { margin: 0 0 1.75rem; }
  .dash h2 { margin: 0 0 .2rem; font-size: 1.05rem; }
  .hint { margin: 0 0 .6rem; color: #8b93a7; font-size: .8rem; }
  .days svg { width: 100%; max-width: 40rem; height: auto; }
  .bar-label { fill: #8b93a7; font-size: 10px; }
  .bar-amount { fill: #e6e9ef; font-size: 10px; }
  .categories { margin: 0; padding-left: 1.25rem; }
  .categories li { margin: .25rem 0; }
  .cat-name { display: inline-block; min-width: 8rem; }
  .cat-bar { vertical-align: middle; margin: 0 .5rem; }
  .cat-value { color: #c8cdd8; font-size: .85rem; }
  .months th, .months td { padding: .35rem .6rem; }
  .delta { font-weight: 600; }
  .empty { padding: 2rem 0; color: #8b93a7; }
  .empty code { color: #e6e9ef; }
  .warning { margin: 0 0 1.25rem; padding: .75rem 1rem; border: 1px solid #d9534f;
             border-radius: .4rem; background: #3b1d1f; color: #ffd7d7; font-size: .875rem; }
</style>
</head>
<body>
{{if .Unprotected}}<p class="warning"><strong>Unprotected:</strong> FINANCE_AGENT_DASH_TOKEN is not set, so
anyone who can reach this page sees your transactions and the event stream. Set it in
production: the page then asks for the token.</p>{{end}}
<header>
  <h1>finance-agent</h1>
  <p class="rendered">Rendered at {{.RenderedAt}}</p>
</header>
<main>
{{if .Empty}}  <p class="empty">No transactions yet &mdash; run <code>finance-agent analyze</code>.</p>
{{else}}  <section class="cards">
    <div class="card">
      <span class="label">Transactions</span>
      <span class="value">{{.Total}}</span>
    </div>
    <div class="card">
      <span class="label">Income</span>
      <span class="value">{{.Income.Count}}</span>
      <ul class="amounts">{{range .Income.Totals}}<li>{{.}}</li>{{end}}</ul>
    </div>
    <div class="card">
      <span class="label">Expense</span>
      <span class="value">{{.Expense.Count}}</span>
      <ul class="amounts">{{range .Expense.Totals}}<li>{{.}}</li>{{end}}</ul>
    </div>
    <div class="card">
      <span class="label">Unknown</span>
      <span class="value">{{.Unknown}}</span>
    </div>
  </section>
  <section class="dash days">
    <h2>Actividad por día</h2>
    <p class="hint">Last {{len .Days}} days - net PEN expense, internal transfers and duplicates excluded</p>
    <svg viewBox="0 0 {{.ChartWidth}} {{.ChartHeight}}" role="img" aria-label="Net PEN expense of the last 30 days">
      {{range .Days}}<g>
        <text class="bar-label" x="0" y="{{.TextY}}">{{.Label}}</text>
        <rect x="{{$.BarX}}" y="{{.BarY}}" width="{{.Width}}" height="{{$.BarHeight}}" rx="3" fill="#5b8def"></rect>
        <text class="bar-amount" x="{{$.AmountX}}" y="{{.TextY}}">{{.Amount}}</text>
      </g>
      {{end}}</svg>
    {{if .USDNote}}<p class="hint">{{.USDNote}}</p>{{end}}
  </section>
  <section class="dash categories">
    <h2>Por categoría</h2>
    <p class="hint">Net PEN expense share, internal transfers and duplicates excluded</p>
    {{if .Categories}}<ol class="categories">
      {{range .Categories}}<li>
        <span class="cat-name">{{.Name}}</span>
        <svg class="cat-bar" width="240" height="8" aria-hidden="true"><rect width="{{.Width}}" height="8" rx="2" fill="#7c9cf5"></rect></svg>
        <span class="cat-value">{{.Amount}} &middot; {{.Percent}}</span>
      </li>
      {{end}}</ol>
    {{else}}<p class="hint">No category expenses yet.</p>{{end}}
  </section>
  <section class="dash months">
    <h2>Mes comparado</h2>
    <p class="hint">Net PEN expense of this month and the previous one</p>
    <table class="months">
      <thead><tr><th>Month</th><th>Net expense</th></tr></thead>
      <tbody>
        <tr><td>{{.Months.Current.Label}}</td><td>{{.Months.Current.Total}}</td></tr>
        <tr><td>{{.Months.Previous.Label}}</td><td>{{.Months.Previous.Total}}</td></tr>
        <tr><td>Delta</td><td class="delta">{{.Months.Delta}}</td></tr>
      </tbody>
    </table>
  </section>
  <table>
    <thead>
      <tr>
        <th>Date</th>
        <th>From</th>
        <th>Subject</th>
        <th>Direction</th>
        <th>Amount</th>
        <th>Currency</th>
        <th>Category</th>
        <th>Source</th>
        <th>Counterparty</th>
        <th>Confidence</th>
      </tr>
    </thead>
    <tbody>{{range .Transactions}}
      <tr>
        <td>{{.Date}}</td>
        <td>{{.From}}</td>
        <td>{{.Subject}}</td>
        <td><span class="badge {{.Direction}}">{{.Direction}}</span>{{range .Markers}} <span class="badge {{.Class}}">{{.Label}}</span>{{end}}</td>
        <td>{{.Amount}}</td>
        <td>{{.Currency}}</td>
        <td>{{.Category}}</td>
        <td>{{.Source}}</td>
        <td>{{.Counterparty}}</td>
        <td>{{.Confidence}}</td>
      </tr>{{end}}
    </tbody>
  </table>
{{end}}</main>
<script nonce="{{.Nonce}}">
// Reload the page when new data lands. The server answers one refresh event per
// change and closes the stream, so EventSource reconnects on its own.
(function () {
  if (!window.EventSource) { return; }
  var source = new EventSource("/events");
  source.addEventListener("refresh", function () {
    source.close();
    window.location.reload();
  });
}());
</script>
</body>
</html>
`
