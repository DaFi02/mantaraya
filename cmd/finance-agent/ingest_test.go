package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"finance-agent/internal/agent"
	"finance-agent/internal/config"
	"finance-agent/internal/store"
	"finance-agent/internal/web"
)

// writeIngestTransactions stores one transaction CSV row, so the combined
// serve handler has a page to render next to the webhook.
func writeIngestTransactions(t *testing.T, dataDir string) {
	t.Helper()
	path := filepath.Join(dataDir, "transactions.csv")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	defer f.Close()
	txs := []agent.Transaction{{
		ID:           "tx-1",
		EmailFrom:    "alertas@bcp.com.pe",
		EmailSubject: "Abono de haberes",
		EmailDate:    time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC),
		Direction:    agent.DirectionIncome,
		AmountCents:  150000,
		Currency:     "PEN",
		Confidence:   0.98,
	}}
	if err := agent.WriteCSV(f, txs); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// postIngest posts one notification payload to handler with a bearer token.
func postIngest(t *testing.T, handler http.Handler, bearer string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, web.IngestPath, bytes.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// TestServeHandlerServesWebAndIngest covers the single-process, single-port
// server built by serve: GET / renders the web view while POST
// /v1/notifications writes into the same store.
func TestServeHandlerServesWebAndIngest(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	t.Setenv("FINANCE_AGENT_INGEST_TOKEN", "secret-token")
	writeIngestTransactions(t, dataDir)

	cfg, err := config.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	handler := serveHandler(cfg)

	page := httptest.NewRecorder()
	handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("page status = %d, want %d", page.Code, http.StatusOK)
	}
	if !strings.Contains(page.Body.String(), "Abono de haberes") {
		t.Fatalf("page body =\n%s\nwant the transactions page", page.Body.String())
	}

	rec := postIngest(t, handler, "secret-token", map[string]any{
		"app_package": "com.bcp.innovacxion.yapeapp",
		"title":       "Yape: pagaste S/ 25.00",
		"text":        "Pagaste S/ 25.00 a Juan Perez.",
		"posted_at":   time.Now().UnixMilli(),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("ingest status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode ingest response: %v", err)
	}
	if body["ok"] != true || body["dup"] != false {
		t.Fatalf("body = %v, want ok:true and dup:false", body)
	}

	messages, err := store.New(dataDir).LoadMessages()
	if err != nil {
		t.Fatalf("LoadMessages() error = %v", err)
	}
	if len(messages) != 1 {
		t.Fatalf("store has %d messages, want 1", len(messages))
	}
	if messages[0].From != "android:com.bcp.innovacxion.yapeapp" {
		t.Fatalf("from = %q, want the android package sender", messages[0].From)
	}
	if !strings.HasPrefix(messages[0].ID, "notif-") {
		t.Fatalf("id = %q, want the notif- prefix", messages[0].ID)
	}
}

// TestServeHandlerIngestDisabledWithoutToken covers fail-closed ingestion: the
// webhook answers 503 without the env token while the web view keeps working.
func TestServeHandlerIngestDisabledWithoutToken(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	t.Setenv("FINANCE_AGENT_INGEST_TOKEN", "")
	writeIngestTransactions(t, dataDir)

	cfg, err := config.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	handler := serveHandler(cfg)

	rec := postIngest(t, handler, "anything", map[string]any{
		"app_package": "com.bcp.innovacxion.yapeapp",
		"title":       "Yape: pagaste S/ 25.00",
		"text":        "Pagaste S/ 25.00 a Juan Perez.",
	})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("ingest status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	if !strings.Contains(rec.Body.String(), "ingest disabled: FINANCE_AGENT_INGEST_TOKEN not set") {
		t.Fatalf("body = %q, want the fail-closed message", rec.Body.String())
	}
	if messages, err := store.New(dataDir).LoadMessages(); err != nil || len(messages) != 0 {
		t.Fatalf("store has %d messages (err = %v), want none", len(messages), err)
	}

	page := httptest.NewRecorder()
	handler.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("page status = %d, want %d while ingestion is disabled", page.Code, http.StatusOK)
	}
	if !strings.Contains(page.Body.String(), "Abono de haberes") {
		t.Fatalf("page body =\n%s\nwant the web view to keep working", page.Body.String())
	}
}

// TestUsageMentionsIngestEndpoint covers the help text: the serve entry names
// the notification endpoint, its env token and the default port.
func TestUsageMentionsIngestEndpoint(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)

	var stdout, stderr bytes.Buffer
	if err := run([]string{"help"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(help) error = %v", err)
	}
	for _, want := range []string{
		"serve",
		"/v1/notifications",
		"FINANCE_AGENT_INGEST_TOKEN",
		":8080",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("stdout =\n%s\nwant it to contain %q", stdout.String(), want)
		}
	}
}
