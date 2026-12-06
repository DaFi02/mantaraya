# finance-agent

`finance-agent` connects to a Gmail account over OAuth2, finds Yape/Plin and
Peruvian-bank income/expense notification emails from the last N months
(`FINANCE_AGENT_MONTHS`, default 2), extracts one structured transaction per
email - with the data-driven regex registry in `formats.json` first, and an
OpenAI-compatible LLM only for the emails it cannot read - and writes two
artifacts that a future dashboard can consume: `data/transactions.csv` (one
stable CSV row per transaction) and `data/report.md`, an ordered Markdown
report grouped by month, category and source, with net-expense totals that
leave internal transfers and duplicates out.

The tool is a small Go CLI with seven subcommands: `auth`, `fetch`, `senders`,
`analyze`, `report`, `export` and `serve`. Everything it keeps on disk lives
under the data directory; nothing is uploaded anywhere except the email text
sent to the LLM endpoint you configure.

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

A deployed `serve` can replace that refresh token with a browser grant without
touching the file: see
[Connecting Gmail (standard OAuth)](#connecting-gmail-standard-oauth).

### 2. Environment variables

All settings come from the environment; there is no config file. Copy
`env.example` to `.env`, or export the variables; `.env` is loaded automatically
if present and exported variables win.

| Variable | Default | Meaning |
| --- | --- | --- |
| `FINANCE_AGENT_DATA_DIR` | `./data` | Directory for the local store, `transactions.csv` and `report.md`. |
| `FINANCE_AGENT_GMAIL_CREDENTIALS` | `./credentials.json` | OAuth2 credentials: Google's downloaded desktop client JSON, or a flat `{client_id, client_secret, refresh_token}` JSON, which skips the browser login. |
| `FINANCE_AGENT_GMAIL_CREDENTIALS_B64` | (none) | Base64 of the credentials JSON. On the first run, when the credentials path is missing, finance-agent decodes it and writes that file with mode 0600. |
| `FINANCE_AGENT_GMAIL_TOKEN` | `./token.json` | Cached OAuth2 token of the browser flow; written by `auth` or by the dashboard connect flow with mode 0600 and refreshed automatically. A stored token wins over a flat credentials file, which stays the fallback when no token is stored. |
| `FINANCE_AGENT_MONTHS` | `2` | Lookback window, in months, for `fetch` (must be >= 1). |
| `FINANCE_AGENT_LLM_BASE_URL` | (none) | OpenAI-compatible API root, e.g. `https://api.example.com/v1`. Required by `analyze`. |
| `FINANCE_AGENT_LLM_API_KEY` | (none) | Bearer token sent as `Authorization: Bearer ...`. Optional, so keyless local servers work. |
| `FINANCE_AGENT_LLM_MODEL` | (none) | Chat model name, e.g. `gpt-4o-mini`. Required by `analyze`. |
| `FINANCE_AGENT_DEDUP_WINDOW_MINUTES` | `10` | Duplicate window of `analyze`: a movement with the same amount, currency and counterparty inside this many minutes of an earlier one is flagged duplicate. |
| `FINANCE_AGENT_WEB_ADDR` | `:8080` | Listen address of `serve`; the `-addr` flag overrides it. |
| `FINANCE_AGENT_INGEST_TOKEN` | (none) | Bearer token of the `POST /v1/notifications` webhook and of the `GET /connect` Gmail routes, both served by `serve`. Unset means the webhook answers `503` and the connect page is served unprotected with a warning; the read-only web view keeps working. |
| `FINANCE_AGENT_DASH_TOKEN` | (none) | Access token of the dashboard: `GET /` and `GET /events` then answer `401` with a token form until it is entered, and the accepted token is remembered in the `dash_sid` cookie for 7 days. Unset leaves the dashboard open for local development and shows a red **Unprotected** banner. See [Security](#security). |
| `FINANCE_AGENT_CRON_HOURS` | (none = off) | Hours between the Gmail scheduler ticks of `serve`, fractions allowed (`0.5` = every 30 minutes). `6` fetches and analyzes four times a day. `0` or unset leaves the scheduler off; see [Scheduler mode](#scheduler-mode-pull-based-gmail). |
| `FINANCE_AGENT_CRON_MAX_RESULTS` | `200` | New messages one scheduler tick fetches at most, so a first tick on a large mailbox stays bounded. |
| `FINANCE_AGENT_DATABASE_URL` | (none) | PostgreSQL connection string. When set, PostgreSQL is the source of truth and the local files become a fallback/export. It wins over `FINANCE_AGENT_DB_PATH`. |
| `DATABASE_URL` | (none) | Fallback of `FINANCE_AGENT_DATABASE_URL` when that variable is unset (a hosting platform usually injects this name). |
| `FINANCE_AGENT_DB_PATH` | (none) | SQLite database file on the persistent volume, e.g. `/data/mantaraya.db`. When set (and no database URL), SQLite is the source of truth of the dashboard, webhook, scheduler and import, and that data survives a redeploy. Unset keeps the legacy files. See [Persistence](#persistence). |
| `FINANCE_AGENT_TZ` | `America/Lima` | IANA time zone every user-facing date is rendered in: the `Rendered at` line, the daily activity headings, the month comparison and the transaction table of the dashboard. An unknown zone fails at startup with an error naming the variable. |

`auth`, `fetch`, `report` and `serve` never read the LLM settings, so they keep
working while the API details are unset. `analyze` fails fast and names the
missing variable.

On a deployment that cannot upload files to the persistent volume (for example
NaN Apps), set `FINANCE_AGENT_GMAIL_CREDENTIALS_B64` to the base64 encoding of
the credentials JSON and point `FINANCE_AGENT_GMAIL_CREDENTIALS` at a path on
that volume, such as `/data/credentials.json`. The first run decodes it, creates
the parent directory and writes the file atomically with mode 0600; an existing
file always wins, so a restart or a manually rotated file is never overwritten,
and the value is never logged. Keep both the decoded file and the base64 value
private.

The default file names are ignored by git (`.gitignore` covers
`data/`, `credentials.json` and `token.json`), but keep the token and the
client secret private anyway.

## Persistence

The agent has three storage modes, and the same commands, dashboard, webhook and
scheduler run on all of them. Precedence is one rule:
`DATABASE_URL` > `FINANCE_AGENT_DB_PATH` > files.

| Mode | Enabled by | Where the data lives | Use it when |
| --- | --- | --- | --- |
| PostgreSQL | `FINANCE_AGENT_DATABASE_URL` or `DATABASE_URL` | A managed/server database | You have a PostgreSQL server, more than one replica, or its backups. |
| SQLite on the volume | `FINANCE_AGENT_DB_PATH=/data/mantaraya.db` | One file on the persistent volume | A single-replica deployment with a volume and no managed database - the NaN Apps case. |
| Legacy files | nothing (default) | `data/messages.json` + `data/transactions.csv` | Local runs and trials. |

### SQLite on the persistent volume (recommended for NaN Apps)

NaN Apps offers no managed database and its docs recommend SQLite on the
persistent volume. Point the agent at a file there:

```sh
FINANCE_AGENT_DATA_DIR=/data
FINANCE_AGENT_DB_PATH=/data/mantaraya.db
```

- The file is created on the first boot (the parent directory is created if the
  volume is empty), migrated, and named in the log: `sqlite persistence at
  /data/mantaraya.db`. Every later start reads the same file, so the dashboard
  rows, the ingested notifications and the scheduler output survive a redeploy.
- The schema is the same as the PostgreSQL one, expressed for SQLite: integer
  unix seconds for the date columns, `0`/`1` for the flags, `INTEGER` for the
  counters, primary keys on `messages.id` and `transactions.id`. The conversion
  happens inside `internal/db`, so the commands and the dashboard never see the
  difference.
- The driver is `modernc.org/sqlite`, a pure-Go implementation: no CGO, so the
  static distroless image keeps building and running unchanged.
- Backup is a file copy: stop the process (or copy when idle) and copy
  `/data/mantaraya.db`. Restoring is putting the file back. Nothing else holds
  state - `messages.json` and `transactions.csv` are not written in this mode.
- A file that cannot be opened or migrated logs a `WARN` and the command
  continues in file mode, exactly like a failing PostgreSQL, so a broken volume
  never keeps the agent from starting.
- One SQLite file handles one process: keep the replica count at one. Use
  PostgreSQL when you need several.

### PostgreSQL

Set `FINANCE_AGENT_DATABASE_URL` (preferred) or the generic `DATABASE_URL` to a
PostgreSQL connection string and PostgreSQL becomes the source of truth instead:

- On boot, every database-mode command opens the database and applies the
  migrations embedded in the binary, in order, each inside a transaction and
  tracked by `schema_migrations(version, applied_at)`. Re-running is a no-op.
- Migration 1 creates `messages` (one row per fetched email, primary key `id`)
  and `transactions` (one row per movement, primary key `id`, with the
  direction, amount, counterparty, category, source, internal-transfer,
  duplicate and format columns of the analyses) plus the `email_date`,
  `counterparty` and `amount_cents` indexes. Everything is mapped explicitly;
  there are no JSON columns. The SQLite list carries the same tables and
  indexes with its own column types.
- `fetch`, the scheduler and the `/v1/notifications` webhook upsert messages by
  ID, so a retry or a repeated notification is idempotent. The webhook also
  checks the stored ID before writing, which keeps the duplicate answer correct
  across a restart.
- `analyze`, `report`, `senders` and the scheduler read only the database in
  this mode: `analyze` and the scheduler take the messages of the lookback
  window, `report` reads the transactions table and `senders` aggregates the
  messages table. `data/messages.json` and `data/transactions.csv` are read only
  when no database is configured, so an empty database is an empty result and
  never a reason to analyze or print what the file mode left behind.
- `FINANCE_AGENT_CRON_MAX_RESULTS` (default 200) bounds how many new messages one
  scheduler tick fetches. Raise it (`FINANCE_AGENT_CRON_MAX_RESULTS=1200`) when
  the mailbox already holds a large backlog: an email only reaches the database,
  and therefore the report, after a tick fetched it.
- The first time a database boots with no transaction, an existing
  `data/transactions.csv` is imported once and never again. After that the CSV
  is only an export: database mode does not rewrite it. `report` reads the table.
- A database that cannot be opened or migrated logs a `WARN` and the command
  continues in file mode, so an outage never keeps the agent from starting.
- `DATABASE_URL` wins over `FINANCE_AGENT_DB_PATH`: with both set the SQLite
  file is ignored, so a deployment that grew a database never splits its data.

### Manual CSV export

In a database mode the CSV is an export, not a store: `transactions.csv` is
neither written nor read by `fetch`, `analyze`, `report` or `senders`. Dump the
source of truth by hand when you want a spreadsheet:

```sh
finance-agent export > transactions.csv
finance-agent export -out data/transactions.csv
```

`export` writes the transactions table with the same columns `agent.WriteCSV`
always wrote (header `id,email_from,email_subject,email_date,direction,...`,
RFC 3339 dates, cents as integers, the formula-injection guard on free text).
Without `-out` the CSV goes to stdout; with it, the file is written atomically
and the summary line names it. Without a configured database the command stops
with an error naming the variable to set, because there is nothing to dump.

### Legacy files

Without either variable nothing changes: the JSON store and the CSV keep working
exactly as before. The only external dependencies of the binary are
`github.com/lib/pq` (PostgreSQL) and `modernc.org/sqlite` (SQLite); both are
pure Go, so the binary needs no CGO and runs on distroless/static.

The PostgreSQL integration tests start (or reuse) a `podman` container named
`mantaraya-test-pg` publishing `127.0.0.1:55432` with password `pg`, and create
one database per test package. When `podman` or the port is unavailable they
skip with the reason instead of failing. The SQLite tests need no container:
they open a database in the test's temporary directory.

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
receipts and similar keywords in sender or subject) and writes
`data/transactions.csv`. Extraction is regex-first: the entry of `formats.json`
that matches the email's sender and body produces the transaction with no model
call (confidence 0.98 and the entry ID in `format_id`), and only the unmatched
emails are sent to the LLM. `-limit N` caps how many financial emails are
extracted:

```text
analyzed 137 of 137 emails
income: 3 transactions, sum 485000 cents
expense: 42 transactions, sum 127350 cents
unknown: 2 transactions
internal transfers: 27 transactions
duplicates: 4 transactions
saved 47 transactions to data/transactions.csv
```

After extraction the command also flags the movements between your own accounts
(`internal transfers`) and the repeated ones (`duplicates`); see
[Format registry](#format-registry-formatsjson) for the rules.

The CSV header is stable for the future dashboard:

```text
id,email_from,email_subject,email_date,direction,amount_cents,currency,counterparty,category,source,confidence,internal_transfer,duplicate_of,format_id
```

`internal_transfer` is `true`/`false`, `duplicate_of` holds the ID of the row it
repeats (empty otherwise) and `format_id` names the `formats.json` entry that
extracted it (empty for the LLM fallback). A CSV written by an older version -
the first eleven columns - still reads back with the three new columns empty.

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
Transferencias internas: 2 (S/ 120.00) — no cuentan
Duplicados: 1 (S/ 25.00)

## 2024-05

### transfer

| Fecha | Fuente | Tipo | Contraparte | Monto | Moneda |
| --- | --- | --- | --- | --- | --- |
| 2024-05-01 | yape | expense (interna) | Diego Andia | S/ 100.00 | PEN |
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
  "include_senders": ["notificaciones@yape.pe", "alertas@bcp.com.pe"],
  "my_identifiers": ["andia"]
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

`my_identifiers` holds substrings of your own names. `analyze` marks a movement
as an internal transfer when its counterparty or the email subject contains one
of them (case-insensitive and accent-insensitive, so `andia` matches
`Diego Paolo Andia F`). The list defaults to `["andia"]` when the file or the
field is missing; an explicit empty list `[]` disables the name check.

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

## Format registry (formats.json)

`formats.json` lives next to the binary's working directory and is required by
`analyze`: when it is missing or malformed the command stops with an error that
names the file. It is the parametric half of the extraction - a new bank or
payment channel is a JSON entry, not a code change:

```json
{
  "own_account_markers": ["cuenta simple propia", "propio", "mi numero"],
  "formats": [
    {
      "id": "yape-yapeaste",
      "comment": "Yape outgoing: 'Yapeaste S/ 120.00 a Maria Torres'",
      "sender": "yape",
      "kind": "expense",
      "amount": "Yapeaste\\s*(?:S/\\.?|PEN)?\\s*([\\d,]+(?:\\.\\d+)?)",
      "counterparty": "Yapeaste[^\\n]*?a\\s+([A-ZÁÉÍÓÚÑa-z. ]{3,})",
      "currency_default": "PEN"
    }
  ]
}
```

Every pattern is a Go regular expression matched case-insensitively:

| Key | Meaning |
| --- | --- |
| `id` | Name of the format, written to the `format_id` CSV column. Required and unique by convention. |
| `comment` | Free text that documents the wording the entry reads. Write it for the next person. |
| `sender` | Pattern matched against the email `From`. Required. |
| `kind` | `expense` or `income`. Required. |
| `amount` | Pattern whose **first capture group** is the amount. Commas are thousands separators (`S/ 1,234.56`), `S/`, `S/.`, `PEN` means PEN, and `US$`/`USD` means USD. Required. |
| `counterparty` | Optional pattern whose first capture group is the other party. When present it must match too. |
| `direction` | Optional body pattern that must also match, e.g. `Destino\s+Plin`, to tell one destination from another. |
| `currency_default` | Currency used when the amount carries no currency the engine recognizes. A bare `$` is not a currency marker, so the dollar entries of the registry declare `USD` here. Default `PEN`. |

The registry ships ten entries: the Yape/Plin notifications (`yape-yapeaste`,
`yape-recibiste`, `yape-bcp-yapeo`, `yape-bcp-recibido`), the Interbank
constancias (`interbank-constancia` for the `Destino Plin` ones and
`constancia-transferencia` for the transfer receipts, whose amount label is
inverted - `Moneda y monto` instead of `Monto y moneda` - and which carry no
`Destinatario`), the card purchase alerts (`card-consumo-consumo` plus the
`card-monto-colon-pen` / `card-monto-colon-usd` pair that reads the `Monto:`
line of the Interbank Amex receipts in soles and in dollars) and the BCP dollar
transfer (`transfer-bcp-dolar`, `transferencia de $ 68.37`).

The entries are tried in file order and the **first match wins**. A match
produces the transaction directly: `direction` comes from `kind`, the amount
from the capture group, the counterparty from its capture group, and the
confidence is 0.98 because the registry read the fields itself. An email no
entry matches falls back to the LLM, and an email neither reads keeps the
`unknown` direction.

### Adding a bank

1. Run `finance-agent fetch` and find one notification of the new bank in
   `data/messages.json`, or read the notification's text in your mail client.
2. Add one entry to `formats.json`: keep the examples above as a template, and
   put the exact wording you saw in `comment`.
3. Pick `sender` (part of the `From` address), `kind`, an `amount` pattern with
   one capture group, and optionally `counterparty` and a `direction` guard.
4. Run `finance-agent analyze` again. Emails of the new bank are now extracted
   without any model call; only the rest reaches the LLM.

A broken entry (missing `id`, an invalid regex, no capture group) stops
`analyze` with an error naming the file and the entry, so a registry mistake
never produces half-read transactions.

### Internal transfers and duplicates

Two post-extraction rules keep the report honest about the user's real spending:

- **Internal transfers.** A movement is marked `internal_transfer=true` when its
  counterparty or the email subject contains one of `filters.json`'s
  `my_identifiers`, or when the email body contains one of `formats.json`'s
  `own_account_markers` (e.g. `cuenta simple propia`). Moving money between your
  own accounts is not an expense.
- **Duplicates.** Two movements with the same amount, currency and normalized
  counterparty (casing, accents and spacing ignored) within
  `FINANCE_AGENT_DEDUP_WINDOW_MINUTES` (default 10) are a duplicate pair: the
  earlier one is the original and every later one gets its ID in
  `duplicate_of`. Both rows are kept so the data stays auditable.

The Markdown report and the web view leave both groups out of the income and
expense totals, report them on their own lines/cards, and mark their rows
`(interna)`/`(dup)` (or with an `internal`/`duplicate` badge on the web page).

## Running the web view

`serve` starts a local, read-only HTML page built from the `transactions`
table when a database is configured (PostgreSQL or the SQLite file) and from
`data/transactions.csv` otherwise, and, on the same port, the Android
notification webhook described in
the next section. The page shows
summary cards with the transaction count, the income and expense counts and
totals per currency, three dashboard sections (below), and a table of every
transaction sorted by date, newest first. Internal transfers and duplicates are
listed with an `internal` or `duplicate` badge, and their amounts stay out of the
income and expense totals. It uses only the Go standard library, reads the CSV
fresh on every request (rerun `analyze` and reload the page), and shows a
friendly "No transactions yet - run analyze" page when there is no data instead
of an error.

```sh
finance-agent serve
```

Then open <http://localhost:8080>. Pass `-addr` or set
`FINANCE_AGENT_WEB_ADDR` to use another port:

```sh
FINANCE_AGENT_WEB_ADDR=:9000 finance-agent serve
```

Press Ctrl-C to stop it.

On the same port, `GET /connect` offers the Gmail browser consent flow and
`GET /connect/callback` stores the token it returns; see
[Connecting Gmail (standard OAuth)](#connecting-gmail-standard-oauth).

### Dashboard v2

Three sections sit between the summary cards and the transaction table. All of
them count **net expense**: internal transfers and duplicates are money that
stayed in your own accounts, so they appear in no bar, no percentage and no
month total. Amounts are listed in soles, the currency of the report; a USD
expense in the activity window is reported on its own footnote line instead of
being mixed into the bars.

- **Actividad por día** - a pure-SVG horizontal bar chart of the net PEN expense
  of each of the last 30 days (one row per day, so the days without a movement
  are visible gaps). The bars are proportional to the tallest day of the window
  and use one fixed color; no JavaScript is involved in drawing them.
- **Por categoría** - the top 8 categories of the CSV ordered by net PEN expense,
  each with the amount, its share of the total (e.g. `75.0%`) and a small bar of
  the same proportion.
- **Mes comparado** - a two-column table with the net PEN expense of the current
  month and of the previous one, plus the signed percentage change (`+200.0%`,
  `-50.0%`, or `n/a` when the previous month had no expense to compare with).

The sections come from data the CSV already has; they are left out of the
friendly empty page.

### Live refresh (SSE)

Every page holds a server-sent-events stream on `GET /events` (same port as the
page). The endpoint answers `text/event-stream` with the current data version on
connect, then waits. When the server writes new data it bumps that version and
the stream answers one `refresh` event and closes; the browser's `EventSource`
reconnects on its own and the page reloads, so an open tab follows the data
without polling.

The stream is a convenience, not a queue: it remembers at most eight pending
changes and drops the signal of a slow or absent listener instead of delaying
the write that produced it. Two writers of the serve process bump the version:

- an accepted `POST /v1/notifications` (a duplicate answers `dup:true` and bumps
  nothing), and
- a finished scheduler tick that saved the transactions (to the database, or to
  `transactions.csv` in file mode).

`POST /v1/notifications` stays the realtime ingestion path: it is what makes a
phone notification show up seconds later, while the scheduler only pulls mail
every few hours. A `finance-agent analyze` run in another process cannot reach
the running server, so its CSV is picked up on the next page load (or on any
later ingest or tick event).

## Connecting Gmail (standard OAuth)

A deployed `serve` has no terminal, so it cannot run the loopback flow of
`finance-agent auth`. The dashboard offers the standard browser consent flow
instead. Both routes need the server's `FINANCE_AGENT_INGEST_TOKEN`: the callback
stores the grant the scheduler then uses, so an unprotected callback would let a
remote caller replace it. The token is only accepted in the `Authorization`
header, never in the query string, and a missing or wrong one answers an HTML
`401`. Without the variable the routes stay open for local development and the
page shows a red **Unprotected** banner.

```sh
curl -sS -H "Authorization: Bearer $FINANCE_AGENT_INGEST_TOKEN" \
  -L https://<your-host>/connect | grep -o 'https://accounts.google.com/[^"]*'
```

1. Open the consent URL that command printed. The page prints the exact redirect
   URI it will use, for example `https://gastos.example.com/connect/callback`. It is
   derived from the host the browser reached the server on - `X-Forwarded-Proto`
   and `X-Forwarded-Host` when the HTTPS proxy sets them, the request host
   otherwise - so the deployment behind the proxy decides the scheme and host.

2. Add that exact URI to the OAuth client in the Google Cloud Console: **APIs &
   Services -> Credentials -> your OAuth client -> Authorized redirect URIs ->
   Add URI**. A **Desktop app** client accepts a redirect URI it did not ship
   with, and a **Web application** client works as well; what matters is that the
   URI matches the printed one exactly.
3. Press **Authorize Gmail** and approve the consent screen. The app asks only
   for `https://www.googleapis.com/auth/gmail.readonly` (read mail). It never
   modifies, sends or deletes mail.
4. Google redirects back to `/connect/callback`. That browser request carries no
   `Authorization` header, so a protected deployment answers `401` and stores
   nothing: copy the callback URL from the address bar and replay it with the
   token. The server validates the anti-CSRF `state` it issued (single use,
   ten-minute lifetime), exchanges the code with the same redirect URI and stores
   the token at `FINANCE_AGENT_GMAIL_TOKEN` (`/data/token.json` on the persistent
   volume) with mode 0600, atomically. The page confirms the connection and links
   back to the dashboard; unprotected local-dev mode completes the redirect by
   itself.

`access_type=offline` plus `prompt=consent` make Google return a refresh token
every time, so later refreshes never ask again. Once a token is stored, `/connect`
reports **Gmail already connected** and offers **Reconnect Gmail**
(`/connect?reconnect=1`), which starts a fresh authorization - for example after
revoking access in your Google account.

The running scheduler picks the token up on its next tick: every tick opens the
Gmail client again from the configured paths, so no restart is needed, and a
stored token wins over the refresh token of a flat credentials file. That means
the pre-authorized layout can be replaced by a browser grant without editing
`credentials.json`; delete `token.json` to fall back to the flat refresh token.

When Google rejects the redirect URI, the callback page names the problem with
the exact URI to register. When the URI is not registered at all, Google answers
`Error 400: redirect_uri_mismatch` itself and never reaches the app, which is why
the `/connect` page prints the URI before you authorize.

`FINANCE_AGENT_GMAIL_CREDENTIALS_B64` is unchanged: when the credentials path
is missing it materializes the file on the first run, and that file supplies the
`client_id`/`client_secret` the connect flow needs - the token it stores
(`token.json`) is a separate file. The browser flow never rewrites the
credentials file and never echoes the client secret.

## Scheduler mode (pull-based Gmail)

Gmail has no webhook for ordinary accounts without a Pub/Sub push, so the tool
pulls: `serve` can run the same fetch+analyze cycle as the CLI on a
timer, inside the server process. It is off unless you ask for it.

```sh
FINANCE_AGENT_CRON_HOURS=6 finance-agent serve
```

`FINANCE_AGENT_CRON_HOURS` is the interval in hours and accepts fractions: `6`
is the recommended value (a tick every six hours, four times a day), `0.5` runs
every 30 minutes, and `0` or unset leaves the scheduler off. The first tick runs
one interval after start, so a restart does not trigger an immediate fetch.

One tick does exactly what the CLI steps do:

1. Reads `filters.json` and `formats.json` (`formats.json` is required, and a
   mistake in it is reported instead of ignored).
2. Checks the Gmail files first. If the credentials file is missing or not
   valid JSON, or the Google desktop-layout credentials have no readable token
   file, it logs a `WARN scheduler: tick skipped (phase=credentials): ...` line
   on stderr and skips the tick instead of failing the server or opening an
   interactive login.
3. Fetches the messages of the last `FINANCE_AGENT_MONTHS` months that the store
   does not have yet, at most `FINANCE_AGENT_CRON_MAX_RESULTS` of them (default
   200), and merges them into `data/messages.json`. The fetch is incremental and
   resumable: stored message IDs are skipped, downloads are paced, and a Gmail
   rate limit is retried with the same backoff as `fetch`. A tick interrupted
   halfway keeps what it already stored and the next one continues from there.
4. Runs the analysis exactly like `analyze`: `formats.json` first, the
   OpenAI-compatible LLM only for the unmatched emails, then internal transfers
   and duplicates flagged. Without `FINANCE_AGENT_LLM_BASE_URL` or
   `FINANCE_AGENT_LLM_MODEL` the tick logs a warning and runs deterministic-only:
   the registry emails are still extracted, the rest stay `unknown`.
5. Saves the transactions to the database (or rewrites `data/transactions.csv` in
   file mode) and bumps the data version, so an open page reloads (see
   [Live refresh](#live-refresh-sse)).

A running tick never overlaps itself: the next ticker firing is logged and
skipped while the previous one is still fetching. Any error inside a tick is
logged and the scheduler waits for the next interval; `serve` itself keeps
answering HTTP the whole time.

Every finished tick leaves one outcome line on stdout, so the result is visible
even when only a few log lines survive a long-running container:

```text
scheduler: tick: fetched 12 new (3 skipped mbox, 0 errs), analyzed 4, saved 4 txs (0 LLM failures), 1 internal, 0 dups
```

`fetched` counts the messages the tick added, `skipped mbox` the ones the store
already had, `analyzed` the emails that passed the sender filters, and `internal`
and `dups` the transactions flagged as own-account transfers and as repeats. A
skipped or failed tick prints the same line with its cause code instead of the
counters: `tick: skipped (phase=credentials): ...` and
`tick: failed (phase=fetch): ...` (or `phase=analyze`), each repeated on stderr
as a `WARN scheduler: ...` line. Neither line carries email contents or tokens.

In a container, put the Gmail files on the same volume as the data and point the
paths there, for example `FINANCE_AGENT_GMAIL_CREDENTIALS=/data/credentials.json`
and `FINANCE_AGENT_GMAIL_TOKEN=/data/token.json` on a `/data` volume. The flat
`{client_id, client_secret, refresh_token}` layout needs no token file, which is
the usual choice for an unattended deployment; a token stored by the dashboard
connect flow ([Connecting Gmail](#connecting-gmail-standard-oauth)) is picked up
on the next tick and wins over the flat refresh token, and the Google desktop
layout needs the token written by `auth` to be on that volume too.

## Android notifications (webhook)

Android notification-catcher apps (MacroDroid, Tasker) can forward a phone
notification to the same `serve` process. The webhook is deliberately dumb and
fast: it validates, deduplicates and appends the notification to
`data/messages.json`. It does not parse amounts or call a model. The next
`analyze` run reads those messages from the store and extracts them through
`formats.json` exactly like an email, so the listen-only ingestion path stays
independent from the slower analysis path.

The endpoint is `POST /v1/notifications` on the `serve` port.

### Authentication

The request needs `Authorization: Bearer <token>`. The token is the
`FINANCE_AGENT_INGEST_TOKEN` environment variable of the server, compared in
constant time.

| Situation | Status | Body |
| --- | --- | --- |
| `FINANCE_AGENT_INGEST_TOKEN` unset | `503` | `{"ok":false,"error":"ingest disabled: FINANCE_AGENT_INGEST_TOKEN not set"}` |
| missing or wrong token | `401` | `{"ok":false,"error":"unauthorized"}` |
| accepted | `200` | `{"ok":true,"dup":false}` |
| already seen within one hour | `200` | `{"ok":true,"dup":true}` and no store write |

The web UI is never disabled by the token: without it, `GET /` still renders
`data/transactions.csv`.

### Payload

| Field | Type | Meaning |
| --- | --- | --- |
| `app_package` | string, required | Android package that posted the notification. Stored as `android:<app_package>` in the message `From`. |
| `title` | string | Notification title; stored as the message `Subject`. Truncated to 8 KB on a UTF-8 boundary. |
| `text` | string | Notification text; stored as the message `BodyText`. Truncated to 8 KB on a UTF-8 boundary. |
| `posted_at` | int64 Unix milliseconds, optional | Notification time; defaults to the server clock. Rejected when it differs from the server clock by more than 10 minutes. |
| `event_id` | string, optional | Client dedup key. When absent the server derives it as `sha256(app_package\|title\|text\|posted_at/60000)`, so the same text inside one minute is one event. |

Unknown fields are ignored. The whole body is capped at 32 KB (`413` beyond
that) and malformed JSON gets `400` with
`{"ok":false,"error":"invalid JSON: ..."}`. Every accepted notification is
appended atomically with `MergeMessages`, with ID `notif-` plus the first 16 hex
characters of the event-key digest.

Deduplication is an in-memory LRU of 5000 event keys for the process lifetime:
a key seen within one hour answers `dup:true` and the store is not touched.
Restarting `serve` clears it. Rate limiting is a per-IP token bucket of 20
requests per minute; beyond it the endpoint answers `429`.

### MacroDroid example

In a MacroDroid "HTTP Request" action set the method to `POST`, the URL to
`http://<server>:8080/v1/notifications`, the header
`Authorization: Bearer <token>` and this JSON body, using MacroDroid's magic
text for the notification fields:

```json
{
  "app_package": "[notification_package]",
  "title": "[notification_title]",
  "text": "[notification_text]",
  "posted_at": [notification_time]
}
```

The same request with `curl`:

```sh
curl -sS -X POST http://localhost:8080/v1/notifications \
  -H "Authorization: Bearer $FINANCE_AGENT_INGEST_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"app_package":"com.bcp.innovacxion.yapeapp","title":"Yape: pagaste S/ 25.00","text":"Pagaste S/ 25.00 a Juan Perez.","posted_at":'"$(date +%s%3N)"'}'
```

After one or more notifications land in the store, run `analyze` and `report` as
usual. `senders` lists them under the `android:<package>` sender so
`filters.json` can include or exclude an app.

## Security

Four measures harden what `serve` exposes and what `analyze` writes. None of
them adds a command or an option: they apply to the existing routes, the
`transactions.csv` export and the `analyze` summary.

**Dashboard access token.** Set `FINANCE_AGENT_DASH_TOKEN` and `serve` asks for
it before it serves anything page-facing: `GET /` and `GET /events` answer
`401` with a small form until the token is entered. The form posts the token in
the body (never in the query string, which would land in logs and history), the
comparison is constant-time, and an accepted token is remembered in the
`dash_sid` cookie: `HttpOnly`, `SameSite=Lax`, valid for 7 days, and `Secure`
only when the request arrives over TLS or an HTTPS proxy announces itself with
`X-Forwarded-Proto: https`. The cookie value is an HMAC-SHA256 of a fixed string
keyed with the token, so a restart of `serve` keeps open browsers signed in and a
forged cookie is worth nothing. Without the variable the page is served
unprotected behind a red **Unprotected** banner, which is what local
development wants.

The other routes keep their own gates: `POST /v1/notifications` and the
`GET /connect` routes still require `Authorization: Bearer
$FINANCE_AGENT_INGEST_TOKEN`.

**Hardening headers.** Every response - page, event stream, webhook, connect
routes - carries `Content-Security-Policy: default-src 'none'; style-src
'unsafe-inline'; script-src 'nonce-<random>'; connect-src 'self'; form-action
'self'`, plus `X-Content-Type-Options: nosniff` and `X-Frame-Options: DENY`. The
inline refresh script carries a fresh random nonce per response (16 bytes,
base64url), so no hash has to be kept in sync with the script; `connect-src
'self'` is what lets the page open its `/events` stream.

**CSV formula injection.** `transactions.csv` is written for spreadsheets, and a
counterparty named `=HYPERLINK(...)` would be evaluated when the file is opened
(CWE-1236). Every text column - `email_from`, `email_subject`, `counterparty`,
`category`, `source` - gets a leading single quote when its value starts with
`=`, `+`, `-`, `@`, a tab or a carriage return; the rest of the value is kept
as-is. Numbers are untouched, so a negative amount stays a number.

**LLM failure counter.** `analyze` and every scheduler tick count the messages
whose model call failed (transport error, empty completion or an answer that is
not the expected JSON). Those messages produce no transaction, so the run names
them: `LLM failures: N messages` in the `analyze` summary and in the
`N LLM failures` field of the scheduler outcome line.

## Docker / Podman

The repository ships a portable multi-stage `Dockerfile`: a `golang:1.27-alpine`
build with `CGO_ENABLED=0` and `-trimpath`, and a
`gcr.io/distroless/static:nonroot` runtime holding only the static binary and
`formats.json`. No architecture-specific binaries are used.

```sh
podman build -t finance-agent:dev .
podman run --rm -p 8080:8080 \
  -e FINANCE_AGENT_INGEST_TOKEN=change-me \
  -v "$PWD/data:/app/data" \
  finance-agent:dev
```

`CMD` is `serve`, so the web view is at <http://localhost:8080>, the webhook at
`/v1/notifications` and the event stream at `/events`. The default data
directory is `./data`, which is `/app/data` inside the image: mount your local
`data/` there so the store survives the container. The image runs as the
distroless `nonroot` user (uid 65532), so that directory must be writable by it;
with rootless Podman:

```sh
podman unshare chown -R 65532:65532 data
```

Add `-e FINANCE_AGENT_CRON_HOURS=6` and the Gmail files on the mounted volume to
let the container fetch mail on its own; see
[Scheduler mode](#scheduler-mode-pull-based-gmail).

To run `analyze` in the container, pass the LLM variables and the Gmail files
too, for example `-e FINANCE_AGENT_LLM_BASE_URL=... -e FINANCE_AGENT_LLM_MODEL=...
-v "$PWD/credentials.json:/app/credentials.json:ro"`. `formats.json` is already
in the image and is read from `/app` (the working directory).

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

The PostgreSQL tests need `podman` and a free port `55432`: `internal/db`,
`cmd/finance-agent` and `internal/scheduler` reuse one `mantaraya-test-pg`
container (image `postgres:16-alpine`, password `pg`) and create their own
database in it. Without podman they skip and say why. The SQLite tests need no
container and no network: they open a database in the test's temporary
directory.
