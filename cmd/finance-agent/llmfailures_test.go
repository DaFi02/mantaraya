package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"finance-agent/internal/store"
)

// TestAnalyzeReportsLLMFailures covers the summary line: a model call that
// fails leaves its message without a transaction, so the run names the count
// instead of looking like a quiet batch.
func TestAnalyzeReportsLLMFailures(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	chdirFormats(t)

	messages := []store.Message{
		{
			ID:       "18f0a1",
			ThreadID: "18f0a1",
			From:     "alertas@bcp.com.pe",
			Subject:  "Aviso de tu cuenta",
			Date:     time.Date(2024, 5, 1, 10, 30, 0, 0, time.UTC),
			BodyText: "Tu cuenta tiene un nuevo movimiento.",
		},
		{
			ID:       "18f0b2",
			ThreadID: "18f0b2",
			From:     "alertas@bcp.com.pe",
			Subject:  "Consumo con tu tarjeta",
			Date:     time.Date(2024, 5, 2, 8, 0, 0, 0, time.UTC),
			BodyText: "Se realizo un consumo.",
		},
	}
	if err := store.New(dataDir).SaveMessages(messages); err != nil {
		t.Fatalf("SaveMessages() error = %v", err)
	}

	var calls int32
	srv := fakeLLMServerReply(t, &calls, func(prompt string) string {
		if strings.Contains(prompt, "Consumo con tu tarjeta") {
			// An answer the decoder cannot read counts as a failed call.
			return "no soy json"
		}
		return `{"direction":"expense","amount_cents":4200,"currency":"PEN","counterparty":"Bodega","category":"other","source":"bank","confidence":0.9}`
	})
	t.Setenv("FINANCE_AGENT_LLM_BASE_URL", srv.URL)
	t.Setenv("FINANCE_AGENT_LLM_MODEL", "test-model")

	var stdout, stderr bytes.Buffer
	if err := run([]string{"analyze"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(analyze) error = %v, stderr = %q", err, stderr.String())
	}

	out := stdout.String()
	if !strings.Contains(out, "LLM failures: 1 messages") {
		t.Fatalf("stdout = %q, want the LLM failure count", out)
	}
	if !strings.Contains(out, "analyzed 2 of 2 emails") {
		t.Fatalf("stdout = %q, want the analyzed count", out)
	}
}
