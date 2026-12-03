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
	t.Setenv("FINANCE_AGENT_GMAIL_TOKEN", filepath.Join(dataDir, "token.json"))
	t.Setenv("FINANCE_AGENT_MONTHS", "2")
	t.Setenv("FINANCE_AGENT_LLM_BASE_URL", "")
	t.Setenv("FINANCE_AGENT_LLM_API_KEY", "")
	t.Setenv("FINANCE_AGENT_LLM_MODEL", "")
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
	}))
	t.Cleanup(srv.Close)
	return srv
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

func TestAnalyzeLimit(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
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
