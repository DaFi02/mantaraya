package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"finance-agent/internal/store"
)

// setBaseEnv points every configurable path at a temporary directory so the
// command never touches the real data dir.
func setBaseEnv(t *testing.T, dataDir string) {
	t.Helper()
	t.Setenv("FINANCE_AGENT_DATA_DIR", dataDir)
	t.Setenv("FINANCE_AGENT_GMAIL_CREDENTIALS", filepath.Join(dataDir, "credentials.json"))
	t.Setenv("FINANCE_AGENT_GMAIL_CREDENTIALS_B64", "")
	t.Setenv("FINANCE_AGENT_GMAIL_TOKEN", filepath.Join(dataDir, "token.json"))
	t.Setenv("FINANCE_AGENT_MONTHS", "2")
	t.Setenv("FINANCE_AGENT_LLM_BASE_URL", "")
	t.Setenv("FINANCE_AGENT_LLM_API_KEY", "")
	t.Setenv("FINANCE_AGENT_LLM_MODEL", "")
	t.Setenv("FINANCE_AGENT_DEDUP_WINDOW_MINUTES", "")
	t.Setenv("FINANCE_AGENT_INGEST_TOKEN", "")
	t.Setenv("FINANCE_AGENT_DASH_TOKEN", "")
	// The dual-mode commands would otherwise reach for the developer's real
	// database or a real SQLite file instead of the file store.
	t.Setenv("FINANCE_AGENT_DATABASE_URL", "")
	t.Setenv("DATABASE_URL", "")
	t.Setenv("FINANCE_AGENT_DB_PATH", "")
}

// chdirFormats makes a temporary working directory holding a copy of the
// repository's shipped formats.json, which analyze requires, and returns it.
func chdirFormats(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "formats.json"))
	if err != nil {
		t.Fatalf("read shipped formats.json: %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "formats.json"), data, 0o600); err != nil {
		t.Fatalf("write %s/formats.json: %v", dir, err)
	}
	t.Chdir(dir)
	return dir
}

// fakeLLMServer serves an OpenAI-compatible chat-completions endpoint that
// always answers with content.
func fakeLLMServer(t *testing.T, calls *int32, content string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("request path = %q, want /chat/completions", r.URL.Path)
		}
		atomic.AddInt32(calls, 1)
		writeChatCompletion(t, w, content)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// fakeLLMServerReply serves an OpenAI-compatible chat-completions endpoint
// whose answer depends on the conversation it receives, so a single analyze
// run can mix transaction and not-a-transaction verdicts.
func fakeLLMServerReply(t *testing.T, calls *int32, reply func(prompt string) string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("request path = %q, want /chat/completions", r.URL.Path)
		}
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode fake request: %v", err)
		}
		atomic.AddInt32(calls, 1)
		var prompt strings.Builder
		for _, msg := range req.Messages {
			prompt.WriteString(msg.Content)
			prompt.WriteString("\n")
		}
		writeChatCompletion(t, w, reply(prompt.String()))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// writeChatCompletion answers one chat-completions request with content.
func writeChatCompletion(t *testing.T, w http.ResponseWriter, content string) {
	t.Helper()
	resp := map[string]any{
		"id":    "chatcmpl-1",
		"model": "test-model",
		"choices": []map[string]any{{
			"index":         0,
			"message":       map[string]string{"role": "assistant", "content": content},
			"finish_reason": "stop",
		}},
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		t.Errorf("encode fake response: %v", err)
	}
}

func financialMessages() []store.Message {
	return []store.Message{
		{
			ID:       "18f0a1",
			ThreadID: "18f0a1",
			From:     "notificaciones@yape.pe",
			Subject:  "Yape: pagaste S/ 25.00",
			Date:     time.Date(2024, 5, 1, 10, 30, 0, 0, time.UTC),
			BodyText: "Pagaste S/ 25.00 a Juan Perez.",
		},
		{
			ID:       "18f0b2",
			ThreadID: "18f0b2",
			From:     "alertas@bcp.com.pe",
			Subject:  "Abono de haberes",
			Date:     time.Date(2024, 5, 2, 8, 0, 0, 0, time.UTC),
			BodyText: "Se abono S/ 1500.00.",
		},
		{
			ID:       "18f0c3",
			ThreadID: "18f0c3",
			From:     "notifications@github.com",
			Subject:  "New issue assigned to you",
			Date:     time.Date(2024, 5, 3, 9, 0, 0, 0, time.UTC),
			BodyText: "You were assigned issue #12.",
		},
	}
}

func TestAnalyzeRequiresLLMEnv(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
		model   string
		wantErr string
	}{
		{
			name:    "missing base url",
			baseURL: "",
			model:   "gpt-4o-mini",
			wantErr: "FINANCE_AGENT_LLM_BASE_URL",
		},
		{
			name:    "missing model",
			baseURL: "https://llm.example.test/v1",
			model:   "",
			wantErr: "FINANCE_AGENT_LLM_MODEL",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dataDir := t.TempDir()
			setBaseEnv(t, dataDir)
			t.Setenv("FINANCE_AGENT_LLM_BASE_URL", tt.baseURL)
			t.Setenv("FINANCE_AGENT_LLM_MODEL", tt.model)
			if err := store.New(dataDir).SaveMessages(financialMessages()); err != nil {
				t.Fatalf("SaveMessages() error = %v", err)
			}

			var stdout, stderr bytes.Buffer
			err := run([]string{"analyze"}, &stdout, &stderr)
			if err == nil {
				t.Fatalf("run(analyze) error = nil, want an error naming %s", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %q, want it to name %s", err, tt.wantErr)
			}
			if _, statErr := os.Stat(filepath.Join(dataDir, "transactions.csv")); !os.IsNotExist(statErr) {
				t.Fatalf("transactions.csv written despite the missing config: %v", statErr)
			}
		})
	}
}

func TestAnalyzeWritesTransactionsCSV(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	chdirFormats(t)
	if err := store.New(dataDir).SaveMessages(financialMessages()); err != nil {
		t.Fatalf("SaveMessages() error = %v", err)
	}

	var calls int32
	srv := fakeLLMServer(t, &calls, `{"direction":"expense","amount_cents":2500,"currency":"PEN","counterparty":"Juan Perez","category":"transfer","source":"yape","confidence":0.9}`)
	t.Setenv("FINANCE_AGENT_LLM_BASE_URL", srv.URL)
	t.Setenv("FINANCE_AGENT_LLM_MODEL", "test-model")

	var stdout, stderr bytes.Buffer
	if err := run([]string{"analyze"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(analyze) error = %v, stderr = %q", err, stderr.String())
	}

	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("LLM calls = %d, want 2 (only the financial emails)", got)
	}

	out := stdout.String()
	for _, want := range []string{
		"analyzed 2 of 3 emails",
		"income: 0 transactions, sum 0 cents",
		"expense: 2 transactions, sum 5000 cents",
		"unknown: 0 transactions",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout = %q, want it to contain %q", out, want)
		}
	}

	path := filepath.Join(dataDir, "transactions.csv")
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	records, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	if len(records) != 3 {
		t.Fatalf("%s has %d records, want header + 2 rows", path, len(records))
	}
	if records[0][0] != "id" || records[0][5] != "amount_cents" {
		t.Fatalf("header = %v, want the dashboard header", records[0])
	}
	if records[1][4] != "expense" || records[1][5] != "2500" || records[1][6] != "PEN" {
		t.Fatalf("row = %v, want an expense of 2500 PEN cents", records[1])
	}
	if !strings.Contains(out, path) {
		t.Fatalf("stdout = %q, want it to name %s", out, path)
	}
}

// TestAnalyzeReportsNotTransactions covers the not-a-transaction verdict end
// to end: the row stays in the CSV for auditability, the summary names it, and
// the report keeps its amount out of the income and expense totals whatever its
// confidence.
func TestAnalyzeReportsNotTransactions(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	chdirFormats(t)

	messages := []store.Message{
		{
			ID:       "18f0a1",
			ThreadID: "18f0a1",
			From:     "notificaciones@yape.pe",
			Subject:  "Yapeaste S/ 120.00 a Maria Torres",
			Date:     time.Date(2024, 5, 1, 10, 30, 0, 0, time.UTC),
			BodyText: "Yapeaste S/ 120.00 a Maria Torres.",
		},
		{
			ID:       "18f0b2",
			ThreadID: "18f0b2",
			From:     "promos@yape.pe",
			Subject:  "Yape: Promos de la semana",
			Date:     time.Date(2024, 5, 2, 8, 0, 0, 0, time.UTC),
			BodyText: "Aprovecha descuentos en tus marcas favoritas.",
		},
	}
	if err := store.New(dataDir).SaveMessages(messages); err != nil {
		t.Fatalf("SaveMessages() error = %v", err)
	}

	var calls int32
	srv := fakeLLMServerReply(t, &calls, func(prompt string) string {
		if strings.Contains(prompt, "Promos de la semana") {
			return `{"direction":"none","amount_cents":990,"currency":"PEN","counterparty":"","category":"other","source":"other","confidence":0.95}`
		}
		return `{"direction":"expense","amount_cents":12000,"currency":"PEN","counterparty":"Maria Torres","category":"transfer","source":"yape","confidence":0.95}`
	})
	t.Setenv("FINANCE_AGENT_LLM_BASE_URL", srv.URL)
	t.Setenv("FINANCE_AGENT_LLM_MODEL", "test-model")

	var stdout, stderr bytes.Buffer
	if err := run([]string{"analyze"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(analyze) error = %v, stderr = %q", err, stderr.String())
	}
	// The Yapeaste body is read by formats.json before the model is asked, so
	// only the promotional email reaches the fake LLM server.
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("LLM calls = %d, want 1 (the Yapeaste email is deterministic)", got)
	}
	out := stdout.String()
	for _, want := range []string{
		"analyzed 2 of 2 emails",
		"expense: 1 transactions, sum 12000 cents",
		"unknown: 0 transactions",
		"not transactions: 1 emails",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout = %q, want it to contain %q", out, want)
		}
	}

	path := filepath.Join(dataDir, "transactions.csv")
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	records, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	if len(records) != 3 {
		t.Fatalf("%s has %d records, want header + 2 rows", path, len(records))
	}
	if records[2][0] != "tx-18f0b2" || records[2][4] != "none" || records[2][5] != "990" {
		t.Fatalf("promo row = %v, want the not-a-transaction row kept for auditability", records[2])
	}

	var reportOut, reportErr bytes.Buffer
	if err := run([]string{"report"}, &reportOut, &reportErr); err != nil {
		t.Fatalf("run(report) error = %v, stderr = %q", err, reportErr.String())
	}
	report := reportOut.String()
	for _, want := range []string{
		"| Ingresos | 0 |",
		"| Gastos | 1 |",
		"| Total gastos | S/ 120.00 |",
		"| Sin clasificar | 0 |",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("report =\n%s\nwant it to contain %q", report, want)
		}
	}
	summary := report[:strings.Index(report, "## 2024-05")]
	if strings.Contains(summary, "S/ 9.90") {
		t.Fatalf("report summary =\n%s\nwant the not-a-transaction amount kept out of the totals", summary)
	}
}

func TestAnalyzeLimit(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	chdirFormats(t)
	if err := store.New(dataDir).SaveMessages(financialMessages()); err != nil {
		t.Fatalf("SaveMessages() error = %v", err)
	}

	var calls int32
	srv := fakeLLMServer(t, &calls, `{"direction":"expense","amount_cents":2500,"currency":"PEN","category":"transfer","source":"yape","confidence":0.9}`)
	t.Setenv("FINANCE_AGENT_LLM_BASE_URL", srv.URL)
	t.Setenv("FINANCE_AGENT_LLM_MODEL", "test-model")

	var stdout, stderr bytes.Buffer
	if err := run([]string{"analyze", "-limit", "1"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(analyze -limit 1) error = %v, stderr = %q", err, stderr.String())
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("LLM calls = %d, want 1", got)
	}
	if !strings.Contains(stdout.String(), "analyzed 1 of 3 emails") {
		t.Fatalf("stdout = %q, want the limited count", stdout.String())
	}
}

func TestAnalyzeEmptyStore(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	chdirFormats(t)

	var calls int32
	srv := fakeLLMServer(t, &calls, `{}`)
	t.Setenv("FINANCE_AGENT_LLM_BASE_URL", srv.URL)
	t.Setenv("FINANCE_AGENT_LLM_MODEL", "test-model")

	var stdout, stderr bytes.Buffer
	if err := run([]string{"analyze"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(analyze) error = %v, stderr = %q", err, stderr.String())
	}
	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Fatalf("LLM calls = %d, want 0 for an empty store", got)
	}
	if !strings.Contains(stdout.String(), "analyzed 0 of 0 emails") {
		t.Fatalf("stdout = %q, want the zero summary", stdout.String())
	}
}
