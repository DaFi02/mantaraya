package main

import (
	"bytes"
	"encoding/csv"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"finance-agent/internal/store"
)

// TestAnalyzeExtractsKnownFormatWithoutLLM covers the regex-first flow end to
// end: the constancia is read by formats.json with no model call, only the
// unmatched email reaches the fake LLM server, and the CSV carries the new
// columns.
func TestAnalyzeExtractsKnownFormatWithoutLLM(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	chdirFormats(t)

	messages := []store.Message{
		{
			ID:       "constancia-1",
			ThreadID: "constancia-1",
			From:     "Interbank Servicio al Cliente <servicioalcliente@netinterbank.com.pe>",
			Subject:  "Constancia de Pago Plin",
			Date:     time.Date(2024, 5, 1, 10, 0, 0, 0, time.UTC),
			BodyText: "Destinatario\nMARIA TORRES\nDestino\nPlin\nMonto y moneda\nS/ 50.00",
		},
		{
			ID:       "bcp-alert",
			ThreadID: "bcp-alert",
			From:     "alertas@bcp.com.pe",
			Subject:  "Aviso de tu cuenta",
			Date:     time.Date(2024, 5, 2, 10, 0, 0, 0, time.UTC),
			BodyText: "Se abono S/ 1500.00 a tu cuenta.",
		},
	}
	if err := store.New(dataDir).SaveMessages(messages); err != nil {
		t.Fatalf("SaveMessages() error = %v", err)
	}

	var calls int32
	srv := fakeLLMServer(t, &calls, `{"direction":"income","amount_cents":150000,"currency":"PEN","counterparty":"ACME SAC","category":"salary","source":"bank","confidence":0.9}`)
	t.Setenv("FINANCE_AGENT_LLM_BASE_URL", srv.URL)
	t.Setenv("FINANCE_AGENT_LLM_MODEL", "test-model")

	var stdout, stderr bytes.Buffer
	if err := run([]string{"analyze"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(analyze) error = %v, stderr = %q", err, stderr.String())
	}

	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("LLM calls = %d, want 1 (the constancia is extracted deterministically)", got)
	}
	out := stdout.String()
	for _, want := range []string{
		"analyzed 2 of 2 emails",
		"internal transfers: 0 transactions",
		"duplicates: 0 transactions",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout = %q, want it to contain %q", out, want)
		}
	}

	records := readCSVRecords(t, filepath.Join(dataDir, "transactions.csv"))
	if len(records) != 3 {
		t.Fatalf("transactions.csv has %d records, want header + 2 rows", len(records))
	}
	constancia := records[1] // messages are analyzed in store order
	if constancia[0] != "tx-constancia-1" {
		t.Fatalf("row = %v, want the deterministic constancia first", constancia)
	}
	for column, want := range map[int]string{
		4:  "expense",
		5:  "5000",
		6:  "PEN",
		7:  "MARIA TORRES",
		10: "0.98",
		11: "false",
		12: "",
		13: "interbank-constancia",
	} {
		if constancia[column] != want {
			t.Fatalf("row = %v, column %d = %q, want %q", constancia, column, constancia[column], want)
		}
	}

	unmatched := records[2]
	if unmatched[0] != "tx-bcp-alert" || unmatched[5] != "150000" || unmatched[13] != "" {
		t.Fatalf("row = %v, want the LLM fallback row with no format", unmatched)
	}
}

// TestAnalyzeFlagsInternalAndDuplicates covers the post-extraction rules end to
// end: a yapeo to the user's own name is internal, the repeated one is a
// duplicate, the summary counts both, and the report keeps them out of the net
// totals.
func TestAnalyzeFlagsInternalAndDuplicates(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	chdirFormats(t)

	const body = "Yapeaste S/ 50.00 a Diego Paolo Andia F"
	messages := []store.Message{
		{
			ID:       "y1",
			ThreadID: "y1",
			From:     "YAPE Notificaciones <notificaciones@yape.pe>",
			Subject:  "Yapeaste S/ 50.00 a Diego Paolo Andia F",
			Date:     time.Date(2024, 5, 1, 22, 5, 0, 0, time.UTC),
			BodyText: body,
		},
		{
			ID:       "y2",
			ThreadID: "y2",
			From:     "YAPE Notificaciones <notificaciones@yape.pe>",
			Subject:  "Yapeaste S/ 50.00 a Diego Paolo Andia F",
			Date:     time.Date(2024, 5, 1, 22, 6, 0, 0, time.UTC),
			BodyText: body,
		},
	}
	if err := store.New(dataDir).SaveMessages(messages); err != nil {
		t.Fatalf("SaveMessages() error = %v", err)
	}

	var calls int32
	srv := fakeLLMServer(t, &calls, `{"direction":"expense","amount_cents":1,"currency":"PEN","category":"other","source":"other","confidence":0.5}`)
	t.Setenv("FINANCE_AGENT_LLM_BASE_URL", srv.URL)
	t.Setenv("FINANCE_AGENT_LLM_MODEL", "test-model")

	var stdout, stderr bytes.Buffer
	if err := run([]string{"analyze"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(analyze) error = %v, stderr = %q", err, stderr.String())
	}
	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Fatalf("LLM calls = %d, want 0 (both emails match the registry)", got)
	}
	out := stdout.String()
	for _, want := range []string{
		"internal transfers: 2 transactions",
		"duplicates: 1 transactions",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout = %q, want it to contain %q", out, want)
		}
	}

	records := readCSVRecords(t, filepath.Join(dataDir, "transactions.csv"))
	if len(records) != 3 {
		t.Fatalf("transactions.csv has %d records, want header + 2 rows", len(records))
	}
	if records[1][11] != "true" || records[1][12] != "" {
		t.Fatalf("first row = %v, want an internal transfer that is not a duplicate", records[1])
	}
	if records[2][11] != "true" || records[2][12] != "tx-y1" {
		t.Fatalf("second row = %v, want a duplicate of tx-y1", records[2])
	}

	var reportOut, reportErr bytes.Buffer
	if err := run([]string{"report"}, &reportOut, &reportErr); err != nil {
		t.Fatalf("run(report) error = %v, stderr = %q", err, reportErr.String())
	}
	report := reportOut.String()
	for _, want := range []string{
		"| Gastos | 0 |",
		"| Total gastos | 0.00 |",
		"Transferencias internas: 2 (S/ 100.00) — no cuentan",
		"Duplicados: 1 (S/ 50.00)",
		"| expense (interna) |",
		"| expense (interna) (dup) |",
	} {
		if !strings.Contains(report, want) {
			t.Fatalf("report =\n%s\nwant it to contain %q", report, want)
		}
	}
}

// TestAnalyzeRejectsInvalidDedupWindow covers the environment validation: a
// non-positive or non-numeric window stops analyze before any LLM call.
func TestAnalyzeRejectsInvalidDedupWindow(t *testing.T) {
	for _, value := range []string{"0", "-5", "soon"} {
		t.Run(value, func(t *testing.T) {
			dataDir := t.TempDir()
			setBaseEnv(t, dataDir)
			chdirFormats(t)

			var calls int32
			srv := fakeLLMServer(t, &calls, `{}`)
			t.Setenv("FINANCE_AGENT_LLM_BASE_URL", srv.URL)
			t.Setenv("FINANCE_AGENT_LLM_MODEL", "test-model")
			t.Setenv("FINANCE_AGENT_DEDUP_WINDOW_MINUTES", value)

			var stdout, stderr bytes.Buffer
			err := run([]string{"analyze"}, &stdout, &stderr)
			if err == nil {
				t.Fatal("run(analyze) error = nil, want an invalid window error")
			}
			if !strings.Contains(err.Error(), "FINANCE_AGENT_DEDUP_WINDOW_MINUTES") {
				t.Fatalf("error = %q, want it to name the window variable", err)
			}
			if got := atomic.LoadInt32(&calls); got != 0 {
				t.Fatalf("LLM calls = %d, want 0 when the window is invalid", got)
			}
			if _, statErr := os.Stat(filepath.Join(dataDir, "transactions.csv")); !os.IsNotExist(statErr) {
				t.Fatalf("transactions.csv written despite the invalid window: %v", statErr)
			}
		})
	}
}

// readCSVRecords parses a transactions CSV into its raw records.
func readCSVRecords(t *testing.T, path string) [][]string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer f.Close()
	records, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return records
}
