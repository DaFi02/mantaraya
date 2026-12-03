package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"finance-agent/internal/agent"
)

func reportTransactions() []agent.Transaction {
	return []agent.Transaction{
		{
			ID:           "tx-1",
			EmailFrom:    "notificaciones@yape.pe",
			EmailSubject: "Yape: pagaste S/ 25.00",
			EmailDate:    time.Date(2024, 5, 1, 10, 30, 0, 0, time.UTC),
			Direction:    agent.DirectionExpense,
			AmountCents:  2500,
			Currency:     "PEN",
			Counterparty: "Juan Perez",
			Category:     "transfer",
			Source:       "yape",
			Confidence:   0.9,
		},
	}
}

func TestReportMissingData(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)

	var stdout, stderr bytes.Buffer
	err := run([]string{"report"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("run(report) error = nil, want a missing-data error")
	}
	for _, want := range []string{"no transactions data", "analyze"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want it to contain %q", err, want)
		}
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want no report on a missing CSV", stdout.String())
	}
	if _, statErr := os.Stat(filepath.Join(dataDir, "report.md")); !os.IsNotExist(statErr) {
		t.Fatalf("report.md written despite the missing CSV: %v", statErr)
	}
}

func TestReportWritesMarkdown(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	if err := saveTransactions(filepath.Join(dataDir, "transactions.csv"), reportTransactions()); err != nil {
		t.Fatalf("saveTransactions() error = %v", err)
	}

	var stdout, stderr bytes.Buffer
	if err := run([]string{"report"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(report) error = %v, stderr = %q", err, stderr.String())
	}

	out := stdout.String()
	for _, want := range []string{
		"# Informe de gastos e ingresos",
		"## 2024-05",
		"### transfer",
		"| 2024-05-01 | yape | expense | Juan Perez | S/ 25.00 | PEN |",
		"## Fuentes",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout =\n%s\nwant it to contain %q", out, want)
		}
	}

	reportPath := filepath.Join(dataDir, "report.md")
	data, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatalf("read %s: %v", reportPath, err)
	}
	if string(data) != out {
		t.Fatalf("report.md =\n%s\nwant the same content printed to stdout", data)
	}
}
