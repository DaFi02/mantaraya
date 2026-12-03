# finance-agent

`finance-agent` connects to a Gmail account over OAuth2, finds Yape/Plin and
Peruvian-bank income/expense notification emails from the last N months
(`FINANCE_AGENT_MONTHS`, default 2), extracts one structured transaction per
email with an OpenAI-compatible LLM, and writes two artifacts that a future
dashboard can consume: `data/transactions.csv` (one stable CSV row per
transaction) and `data/report.md`, an ordered Markdown report grouped by
month, category and source.

The tool is a small Go CLI with six subcommands: `auth`, `fetch`, `senders`,
`analyze`, `report` and `serve`. Everything it keeps on disk lives under the
data directory; nothing is uploaded anywhere except the email text sent to the
LLM endpoint you configure.

## Requirements

- Go 1.27 or newer.
- A Google account with the notification emails you want to analyze.
- An OpenAI-compatible chat-completions API (base URL + API key).

## Setup

### 1. Google Cloud OAuth credentials

The Gmail connector uses the OAuth2 "desktop app" flow, so you need your own
Google Cloud client. It is free for personal use.

1. Open <https://console.cloud.google.com/> and create a new project (or pick an
   existing one).
2. In "APIs & Services -> Library", search for **Gmail API** and click
   **Enable**.
3. In "APIs & Services -> OAuth consent screen", choose the **External** user
   type, fill in the app name and your email, and - while the app is still in
   **Testing** - add your own Google account under **Test users**. Without a
   test user, Google rejects the consent request with `access_denied`.
4. In "APIs & Services -> Credentials", click **Create credentials ->
   OAuth client ID**, choose application type **Desktop app**, and create it.
5. Download the client JSON with the download button and save it as
   `credentials.json` in the repository root (the default location), or point
   `FINANCE_AGENT_GMAIL_CREDENTIALS` at it.

The only scope requested by that flow is
`https://www.googleapis.com/auth/gmail.readonly`: the app can read mail and
cannot modify, send or delete anything.

#### Alternate: a credentials file that already has a refresh token

If you already have a refresh token (from an earlier `auth` run or another
OAuth2 tool), skip the browser flow and write `credentials.json` yourself as a
flat JSON object with these three root keys:

```json
{
  "client_id": "...",
  "client_secret": "...",
  "refresh_token": "..."
}
```

`auth` then only validates the file and prints `authenticated ok`: there is no
consent screen, no network call and no `token.json`, because the refresh token
is already in the file. `fetch` refreshes access tokens from it on demand. The
refresh request carries no scope list, so the token keeps the scopes it was
originally granted, which may be broader than `gmail.readonly` - keep the file
private.

### 2. Environment variables

All settings come from the environment; there is no config file. Copy
`env.example` to `.env`, or export the variables; `.env` is loaded automatically
if present and exported variables win.

| Variable | Default | Meaning |
| --- | --- | --- |
| `FINANCE_AGENT_DATA_DIR` | `./data` | Directory for the local store, `transactions.csv` and `report.md`. |
| `FINANCE_AGENT_GMAIL_CREDENTIALS` | `./credentials.json` | OAuth2 credentials: Google's downloaded desktop client JSON, or a flat `{client_id, client_secret, refresh_token}` JSON, which skips the browser login. |
| `FINANCE_AGENT_GMAIL_TOKEN` | `./token.json` | Cached OAuth2 token of the browser flow; written by `auth` with mode 0600 and refreshed automatically. Not used by the flat credentials layout. |
| `FINANCE_AGENT_MONTHS` | `2` | Lookback window, in months, for `fetch` (must be >= 1). |
| `FINANCE_AGENT_LLM_BASE_URL` | (none) | OpenAI-compatible API root, e.g. `https://api.example.com/v1`. Required by `analyze`. |
| `FINANCE_AGENT_LLM_API_KEY` | (none) | Bearer token sent as `Authorization: Bearer ...`. Optional, so keyless local servers work. |
| `FINANCE_AGENT_LLM_MODEL` | (none) | Chat model name, e.g. `gpt-4o-mini`. Required by `analyze`. |
| `FINANCE_AGENT_WEB_ADDR` | `:8080` | Listen address of `serve`; the `-addr` flag overrides it. |

`auth`, `fetch`, `report` and `serve` never read the LLM settings, so they keep
working while the API details are unset. `analyze` fails fast and names the
missing variable.

The default file names are ignored by git (`.gitignore` covers
`data/`, `credentials.json` and `token.json`), but keep the token and the
client secret private anyway.

## Usage

Run the four steps in order. The first one opens a browser (or prints a URL)
for the consent screen unless the credentials file already carries a refresh
token; the rest are non-interactive.

```sh
go run ./cmd/finance-agent auth
go run ./cmd/finance-agent fetch
go run ./cmd/finance-agent analyze
go run ./cmd/finance-agent report
```

`auth` starts a loopback listener, prints the consent URL to stderr and stores
the token once you approve. With a flat pre-authorized credentials file it
validates the file instead - no browser, no token file - and still prints:

```text
authenticated ok
```

`fetch` asks Gmail for messages after the lookback window, keeps their
headers and text bodies, and merges them into `data/messages.json`:

```text
fetched 23 new messages (114 skipped, 0 errors)
```

The fetch is resumable and paced:

- messages already in the store are skipped, so running `fetch` again only asks
  Gmail for new mail and costs almost no quota;
- message downloads are spaced about 600ms apart, which keeps even a large
  first run inside Gmail's per-user quota;
- a Gmail rate limit (`403` with `rateLimitExceeded`, or `429`) is retried
  after 5s, 10s and 20s. A message that still fails is reported on stderr, the
  rest of the window is fetched and stored anyway, and the summary counts it as
  an error, so an interrupted or throttled run never loses what it already got.

Use `-max-results N` to cap the number of new messages fetched during a first,
cheap trial run (`0` means no limit):

```sh
go run ./cmd/finance-agent fetch -max-results 50
```

`analyze` keeps the stored emails that look like banking or payment
notifications (Yape, Plin, BCP, BBVA, Interbank, Scotiabank, transfers,
receipts and similar keywords in sender or subject), sends each one to the LLM
and writes `data/transactions.csv`. `-limit N` caps how many financial emails
are sent:

```text
analyzed 137 of 137 emails
income: 3 transactions, sum 485000 cents
expense: 42 transactions, sum 127350 cents
unknown: 2 transactions
saved 47 transactions to data/transactions.csv
```

The CSV header is stable for the future dashboard:

```text
id,email_from,email_subject,email_date,direction,amount_cents,currency,counterparty,category,source,confidence
```

`report` reads that CSV and writes `data/report.md`, printing the same Markdown
to stdout. The report is deterministic: months newest first, categories by
expense amount, rows by date, and transactions below 0.5 confidence are counted
but kept out of the totals and flagged for review:

```text
# Informe de gastos e ingresos

Generado: 2024-06-01T12:00:00Z

| Resumen | Valor |
| --- | --- |
| Transacciones analizadas | 47 |
| Ingresos | 3 |
| Total ingresos | S/ 4850.00 |
| Gastos | 42 |
| Total gastos | S/ 1273.50 |
| Sin clasificar | 2 |
| Baja confianza (revisar) | 1 |

## 2024-05

### transfer

| Fecha | Fuente | Tipo | Contraparte | Monto | Moneda |
| --- | --- | --- | --- | --- | --- |
| 2024-05-01 | yape | expense | Juan Perez | S/ 25.00 | PEN |

## Fuentes

| Fuente | Cantidad |
| --- | --- |
| yape | 18 |
| plin | 9 |
| bank | 15 |
| other | 5 |
```

When there are no transactions, both the stdout output and `report.md` contain
a single line, `No transactions registered.`

Any subcommand accepts `-h` for its own flags, and `finance-agent help` prints
the full usage text with the environment variable list.

## Sender filters (filters.json)

`filters.json` is optional. When it sits in the working directory you run the
CLI from, it makes `fetch` and `analyze` faster and more precise by naming whole
senders instead of relying on the keyword heuristic. Without the file every
stored email keeps the current banking/payment keyword behaviour.

```json
{
  "exclude_senders": ["newsletter", "github.com", "promociones@tienda"],
  "include_senders": ["notificaciones@yape.pe", "alertas@bcp.com.pe"]
}
```

Both lists hold case-insensitive substrings of the `From` header (a full sender
address or any part of it); spaces around an entry are trimmed. For each email
the precedence is:

1. `exclude_senders` - the email is dropped. Exclude wins when a sender matches
   both lists.
2. `include_senders` - the email is kept and sent to the LLM even when the
   keyword heuristic would skip it.
3. keyword heuristic - the existing Yape/Plin/bank keyword match on sender and
   subject.

An entry that trims to an empty string is ignored, so it cannot exclude every
sender. A malformed `filters.json` stops the command with an error naming the
file instead of being silently ignored.

Run `senders` to see the stored senders, how many emails each one sent, and the
decision the current filters make (`excluded`, `included`, `heuristic` or `no`):

```text
Stored senders - edit filters.json with substrings of the senders you want to include or exclude:
COUNT  DECISION   SENDER
12     heuristic  notificaciones@yape.pe
8      excluded   notifications@github.com
3      no         newsletter@example.com
```

`senders` reads the local store, so run `fetch` at least once first.

`fetch` applies the filters at merge time: an excluded message is downloaded
but not saved, so it never enters `data/messages.json`. Because skipped messages
are not stored, a later fetch asks Gmail for them again and filters them again;
that is the cost of leaving the fetch pagination and resume logic unchanged.
The summary reports the filtered count:

```text
fetched 23 new messages (114 skipped, 0 errors, 8 skipped by filters)
```

`analyze` drops excluded stored emails before any LLM call and extends the
summary with the same count, while `include_senders` forces an otherwise
non-financial sender into the LLM batch:

```text
analyzed 41 of 55 emails (8 skipped by filters)
```

## Running the web view

`serve` starts a local, read-only HTML page built from `data/transactions.csv`:
summary cards with the transaction count, the income and expense counts and
totals per currency, and a table of every transaction sorted by date, newest
first. It uses only the Go standard library, reads the CSV fresh on every
request (rerun `analyze` and reload the page), and shows a friendly "No
transactions yet - run analyze" page when there is no data instead of an error.

```sh
finance-agent serve
```

Then open <http://localhost:8080>. Pass `-addr` or set
`FINANCE_AGENT_WEB_ADDR` to use another port:

```sh
FINANCE_AGENT_WEB_ADDR=:9000 finance-agent serve
```

Press Ctrl-C to stop it.

## Privacy

Email contents - sender, subject, date and body text - are sent to the LLM
endpoint set in `FINANCE_AGENT_LLM_BASE_URL` so the model can extract
transactions. Choose an endpoint you trust to process that data, and note that
whatever that provider logs is outside this tool's control. Only the emails
that pass `filters.json` (when present) and the banking/payment keyword filter
are sent, not the whole mailbox; `exclude_senders` emails are not saved either.

Gmail access is read-only (`gmail.readonly`) in the browser flow: the app cannot
send, label or delete email. A flat credentials file requests no scopes at all
and keeps the scopes its token was granted. Locally, `data/messages.json` stores
the fetched emails, `credentials.json` holds the OAuth client secret (and, in
the flat layout, the refresh token) and `token.json` holds the browser flow's
refresh token; all three stay on your machine and are ignored by git.

## Development

```sh
go test ./...
go vet ./...
gofmt -l .
```

The CLI tests run end to end without network access: `analyze` is exercised
against a fake OpenAI-compatible `httptest` server, and error paths such as a
missing credentials file are checked in dry-run form.
