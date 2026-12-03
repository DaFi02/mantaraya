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

## Tasks

- T1 S3,S4 — route: worker — done — commit: 35a0c89 — Go module scaffold: config (paths, months window, llm base URL/model), env handling, CLI with subcommands (auth, fetch, analyze, report) [commit: pending]
- T2 S1,S3 — route: worker — done — commit: 8e11c10
- T3 S2,S4 — route: worker — done — commit: 090b59d
- T4 S2,S5 — route: worker — done — commit: 1b11f3c
- T5 S3,S4,S5 — route: worker — done — commit: 1ec865b
- T9 S6 — route: worker — `serve` web subcommand: stdlib-only HTTP server, reads data/transactions.csv, one HTML page with summary (income/expense totals per currency) + transactions table sorted by date desc; auto-refresh-safe handshake none; port from FINANCE_AGENT_WEB_ADDR default :8080 [commit: pending]

## Log

- L1 (original request, verbatim): "quiero hacer una app pero vamos por partes / primero quiero hacer una automatizacion para medir mis gastos por lo que uqiero que conectemos a mi correo para ver cuando plineo o yapeo y tambien ingresan a mis bancos lo haremos en GO, pero haremos algo importante, quiero un agente ahora para analisis de todos mis correos ! por lo menos de hace un mes o dos meses relacionados a banca y gastos o ingresos!"
- L4: User asked where to put the API key, then requested .env support; chose godotenv (env vars exported in shell win over .env values); security policy blocks creating any `.env*` path, so the template ships as `env.example` (no leading dot), copied to `.env` by the user. Done in commit 6ff1432.
