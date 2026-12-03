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

## Tasks

- T1 S3,S4 — route: worker — done — commit: 35a0c89 — Go module scaffold: config (paths, months window, llm base URL/model), env handling, CLI with subcommands (auth, fetch, analyze, report) [commit: pending]
- T2 S1,S3 — route: worker — Gmail connector: OAuth2 flow saving token file, list/fetch messages since N months, extract from/subject/date/body text, persist to local JSON store [commit: pending]
- T3 S2,S4 — route: worker — Banking filter (Yape/Plin/Peruvian bank sender+subject heuristics) and LLM agent: OpenAI-compatible client, per-email classification to structured JSON (direction, amount, currency, counterparty, category, confidence) [commit: pending]
- T4 S2,S5 — route: worker — Aggregation + report: transactions CSV and ordered Markdown report (totals by month, by category, by source Yape/Plin/banks) [commit: pending]
- T5 S3,S4,S5 — route: worker — End-to-end wiring in CLI, README with setup steps (Google Cloud OAuth credentials + API key) and usage examples [commit: pending]

## Log

- L1 (original request, verbatim): "quiero hacer una app pero vamos por partes / primero quiero hacer una automatizacion para medir mis gastos por lo que uqiero que conectemos a mi correo para ver cuando plineo o yapeo y tambien ingresan a mis bancos lo haremos en GO, pero haremos algo importante, quiero un agente ahora para analisis de todos mis correos ! por lo menos de hace un mes o dos meses relacionados a banca y gastos o ingresos!"
- L2 (user answers): Gmail provider; LLM API compatible con OpenAI; deliverable: "hagamos un informe odernado para tener toda la data y luego hacer un dashboard bonito, sera el omcienzo de la APP".
