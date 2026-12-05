# Expenses Mail Agent (intento_1)

Go app that connects to Gmail, detects Yape/Plin payments and bank income/expenses
from notification emails of the last 1–2 months, and runs an LLM agent to produce
an ordered report (Markdown + CSV) that a future dashboard will consume.

## Specs

- S1: "quiero hacer una automatizacion para medir mis gastos por lo que uqiero que conectemos a mi correo para ver cuando plineo o yapeo y tambien ingresan a mis bancos lo haremos en GO" — connector to user's Gmail, detect Yape/Plin payments and bank debits/credits.
- S2: "quiero un agente ahora para analisis de todos mis correos ! por lo menos de hace un mes o dos meses relacionados a banca y gastos o ingresos!" — LLM agent analyzing the last 1–2 months of banking/expense/income related emails.
- S3: Email provider confirmed as Gmail ("Email provider: Gmail"). Auth via OAuth2 desktop flow; token stored locally and refresh-able.
- S4: LLM backend confirmed as an OpenAI-compatible API ("tengo una api compatible con openai") — base URL + API key configurable via env/config; no vendor lock-in in the agent code.
- S5: Deliverable confirmed as "hagamos un informe odernado para tener toda la data y luego hacer un dashboard bonito, sera el omcienzo de la APP" — an ordered, structured report (Markdown + CSV of transactions) is the output basis for a future dashboard. Dashboard UI is out of scope for this feature.
- S6 (2026-12-03): "haz una web algo sencilla" — a simple web view of the existing data: Go stdlib-only HTTP server listing transactions from data/transactions.csv with basic totals. No external web frameworks.
- S7 (2026-12-03): "ver que correos valen y que no y luego filtrar para que las siguientes corridas sean mucho mas rapidas sencillas y precisas" — sender-level parametrization: filters.json with exclude_senders/include_senders (substring match on From), a `senders` command listing stored senders with counts to inform the file, filters applied in fetch (skip download) and analyze (skip LLM) with order exclude > include > heuristic.
- S8 (2026-12-03): "tenemos que parametrizarlo y alistarlo por si se agrega un banco la IA lo detecte rapido" — deterministic amount extraction in Go (regex-first) with a data-driven format registry (formats.json) so a new bank is added by editing JSON, not code; LLM is fallback for unknown formats and semantic fields; internal transfers between own accounts (my_identifiers in filters.json) do not count as net expense; duplicates (same amount+counterparty within a time window) are flagged duplicate_of; report shows net external expense; validated against real store data: 153 amounts missed by pure-LLM, 27 internal transfers, 4 duplicate pairs.
- S9 (2026-12-03): Android notification ingestion over HTTP — webhook POST /v1/notifications with bearer token, deterministic parse through formats.json, dedup, no pub/sub
- S10 (2026-12-05): "busca las mejor manera de hacerlo" — Gmail stays pull-based (polling del workspace, no Google Pub/Sub push): an internal scheduler in the serve process (FINANCE_AGENT_CRON_HOURS, default off) runs incremental fetch+analyze; plus "podriamos poner un dashboard bonito" — dashboard v2 with category breakdown, monthly comparison, SVG bar charts and SSE-driven live refresh when new data lands (webhook, scheduler or manual run).
- S11 (2026-12-05): standard OAuth consent flow from the dashboard — the server offers GET /connect which redirects to Google's consent screen and GET /connect/callback which exchanges the code and stores the token at FINANCE_AGENT_GMAIL_TOKEN path on the persistent volume; B64 bootstrap stays as silent fallback only when token.json is missing.
- S12 (2026-12-05): proper persistence — PostgreSQL as the source of truth when DATABASE_URL is set (NaN's env), embedded versioned SQL migrations, CSV demoted to export-only with one-time import fallback; journal entry: user criticized CSV-as-DB and asked for the NaN Postgres; decision: database/sql + lib/pq, dual-mode.
- S13 (2026-12-05): security hardening batch from the external findings review, priorities 1-4, stdlib only — (1) dashboard access token `FINANCE_AGENT_DASH_TOKEN` (internal/config `DashToken`): a gate in internal/web shared by the page handler requires it for `GET /` and `GET /events`, answers `401` with a small token form, accepts the token in a constant-time `POST` and remembers it in a signed `HttpOnly` `dash_sid` cookie (HMAC-SHA256 over a constant with the token as key, base64url, 7-day Max-Age, `SameSite=Lax`, `Secure` only over TLS / `X-Forwarded-Proto: https`); `POST /v1/notifications` and `/connect` keep their bearer gates; unset leaves the page open with the red Unprotected banner; (2) `runServe` uses `http.Server` instead of `http.ListenAndServe` with `ReadHeaderTimeout` 10s and `IdleTimeout` 60s, `ReadTimeout` deliberately unset because `/events` holds the connection open; (3) CSV formula-injection guard (CWE-1236) in `WriteCSV` — a text column starting with `=`, `+`, `-`, `@`, tab or CR gets a leading single quote, numbers untouched; (4) hardening headers on every response — CSP `default-src 'none'` with a per-response base64url nonce for the inline refresh script (`connect-src 'self'` for the SSE stream, `form-action 'self'` for the token form), `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`; (5) LLM failure counter — `agent.Analyze` returns `AnalysisStats{Total, Deterministic, LLMCalls, LLMFailures}` and `analyze` / the scheduler tick report the failures.

## Tasks

- T1 S3,S4 — route: worker — done — commit: 35a0c89 — Go module scaffold: config (paths, months window, llm base URL/model), env handling, CLI with subcommands (auth, fetch, analyze, report) [commit: pending]
- T2 S1,S3 — route: worker — done — commit: 8e11c10
- T3 S2,S4 — route: worker — done — commit: 090b59d
- T4 S2,S5 — route: worker — done — commit: 1b11f3c
- T5 S3,S4,S5 — route: worker — done — commit: 1ec865b
- T9 S6 — route: worker — done — commit: 4fd19e7 — `serve` web subcommand (stdlib-only HTML view of transactions.csv)
- T10 S7 — route: worker — done — commit: 83a46d5 — sender filters: internal/agent filter file (filters.json exclude/include senders), `senders` command (per-sender counts from store), filters applied in fetch (skip download) and analyze (skip LLM), help/README docs
- T12 S8 — route: worker — deterministic Go extraction with parametric format registry (formats.json), internal-transfer detection via my_identifiers, duplicate flagging (amount+counterparty+window), LLM fallback only, net-expense report [commit: pending]
- T13 S9 — route: worker — done — commit: 50e9226 — Android webhook POST /v1/notifications (bearer, dedup LRU, rate limit, fail-closed) + Dockerfile distroless, verified E2E in Podman
- T14 S9,S10 — route: worker — gmail scheduler mode inside serve (FINANCE_AGENT_CRON_HOURS, default off; incremental fetch+analyze loop writing CSV for web), dashboard v2: category breakdown, monthly comparison, SVG bars, SSE auto-refresh on ingest; README docs [commit: pending]
- T16 S11 — route: worker — dashboard Gmail OAuth connect + callback routes [commit: pending]
- T17 S12 — route: worker — internal/db package, migrations, transactions/messages tables, CSV import, dual-mode wiring [commit: pending]
- T19 S13 — route: worker — security hardening batch: dashboard token gate + signed cookie (internal/web), http.Server timeouts, CSV formula-injection guard (CWE-1236), CSP nonce + nosniff + frame denial on every response, LLM failure counter in agent.Analyze reported by analyze and the scheduler; README Security section [commit: pending]

## Log

- L1 (original request, verbatim): "quiero hacer una app pero vamos por partes / primero quiero hacer una automatizacion para medir mis gastos por lo que uqiero que conectemos a mi correo para ver cuando plineo o yapeo y tambien ingresan a mis bancos lo haremos en GO, pero haremos algo importante, quiero un agente ahora para analisis de todos mis correos ! por lo menos de hace un mes o dos meses relacionados a banca y gastos o ingresos!"
- L4: User asked where to put the API key, then requested .env support; chose godotenv (env vars exported in shell win over .env values); security policy blocks creating any `.env*` path, so the template ships as `env.example` (no leading dot), copied to `.env` by the user. Done in commit 6ff1432.
