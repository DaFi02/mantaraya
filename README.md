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
| `FINANCE_AGENT_GMAIL_CREDENTIALS_B64` | (none) | Base64 of the credentials JSON. On the first run, when the credentials path is missing, finance-agent decodes it and writes that file with mode 0600. |
| `FINANCE_AGENT_GMAIL_TOKEN` | `./token.json` | Cached OAuth2 token of the browser flow; written by `auth` with mode 0600 and refreshed automatically. Not used by the flat credentials layout. |
| `FINANCE_AGENT_MONTHS` | `2` | Lookback window, in months, for `fetch` (must be >= 1). |
| `FINANCE_AGENT_LLM_BASE_URL` | (none) | OpenAI-compatible API root, e.g. `https://api.example.com/v1`. Required by `analyze`. |
| `FINANCE_AGENT_LLM_API_KEY` | (none) | Bearer token sent as `Authorization: Bearer ...`. Optional, so keyless local servers work. |
| `FINANCE_AGENT_LLM_MODEL` | (none) | Chat model name, e.g. `gpt-4o-mini`. Required by `analyze`. |
| `FINANCE_AGENT_DEDUP_WINDOW_MINUTES` | `10` | Duplicate window of `analyze`: a movement with the same amount, currency and counterparty inside this many minutes of an earlier one is flagged duplicate. |
| `FINANCE_AGENT_WEB_ADDR` | `:8080` | Listen address of `serve`; the `-addr` flag overrides it. |
| `FINANCE_AGENT_INGEST_TOKEN` | (none) | Bearer token of the `POST /v1/notifications` webhook served by `serve`. Unset means the webhook answers `503` and is disabled; the web view keeps working. |
| `FINANCE_AGENT_CRON_HOURS` | (none = off) | Hours between the Gmail scheduler ticks of `serve`, fractions allowed (`0.5` = every 30 minutes). `6` fetches and analyzes four times a day. `0` or unset leaves the scheduler off; see [Scheduler mode](#scheduler-mode-pull-based-gmail). |
| `FINANCE_AGENT_CRON_MAX_RESULTS` | `200` | New messages one scheduler tick fetches at most, so a first tick on a large mailbox stays bounded. |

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
| `currency_default` | Currency used when the amount carries no symbol. Default `PEN`. |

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

`serve` starts a local, read-only HTML page built from `data/transactions.csv`
and, on the same port, the Android notification webhook described in the next
section. The page shows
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
- a finished scheduler tick that rewrote `transactions.csv`.

`POST /v1/notifications` stays the realtime ingestion path: it is what makes a
phone notification show up seconds later, while the scheduler only pulls mail
every few hours. A `finance-agent analyze` run in another process cannot reach
the running server, so its CSV is picked up on the next page load (or on any
later ingest or tick event).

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
   file, it logs a `WARN scheduler: ...` line on stderr and skips the tick
   instead of failing the server or opening an interactive login.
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
5. Rewrites `data/transactions.csv` and bumps the data version, so an open page
   reloads (see [Live refresh](#live-refresh-sse)).

A running tick never overlaps itself: the next ticker firing is logged and
skipped while the previous one is still fetching. Any error inside a tick is
logged and the scheduler waits for the next interval; `serve` itself keeps
answering HTTP the whole time.

In a container, put the Gmail files on the same volume as the data and point the
paths there, for example `FINANCE_AGENT_GMAIL_CREDENTIALS=/data/credentials.json`
and `FINANCE_AGENT_GMAIL_TOKEN=/data/token.json` on a `/data` volume. The flat
`{client_id, client_secret, refresh_token}` layout needs no token file, which is
the usual choice for an unattended deployment; the browser layout needs the
token written by `auth` to be on that volume too.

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
