package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"finance-agent/internal/store"
)

// TestDispatchNoCommand covers the empty argv path of the dispatch table: the
// usage text goes to stderr and the error names the missing command.
func TestDispatchNoCommand(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)

	var stdout, stderr bytes.Buffer
	err := run(nil, &stdout, &stderr)
	if err == nil {
		t.Fatal("run(nil) error = nil, want a missing-command error")
	}
	if !strings.Contains(err.Error(), "no command given") {
		t.Fatalf("error = %q, want it to name the missing command", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want the usage text on stderr only", stdout.String())
	}
	for _, want := range []string{"Usage:", "auth", "fetch", "analyze", "report", "FINANCE_AGENT_MONTHS"} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("stderr =\n%s\nwant it to contain %q", stderr.String(), want)
		}
	}
}

// TestDispatchHelp covers the help entry points: they print the usage text to
// stdout and succeed without touching config or the network.
func TestDispatchHelp(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)

	for _, arg := range []string{"help", "-h", "--help"} {
		t.Run(arg, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if err := run([]string{arg}, &stdout, &stderr); err != nil {
				t.Fatalf("run(%q) error = %v", arg, err)
			}
			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q, want empty", stderr.String())
			}
			for _, want := range []string{"Usage:", "Commands:", "Environment:"} {
				if !strings.Contains(stdout.String(), want) {
					t.Fatalf("stdout =\n%s\nwant it to contain %q", stdout.String(), want)
				}
			}
		})
	}
}

// TestDispatchUnknownCommand covers the unknown-command path: usage on stderr,
// an error naming the command and no side effects in the data dir.
func TestDispatchUnknownCommand(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)

	var stdout, stderr bytes.Buffer
	err := run([]string{"explode"}, &stdout, &stderr)
	if err == nil {
		t.Fatal(`run("explode") error = nil, want an unknown-command error`)
	}
	if !strings.Contains(err.Error(), `unknown command "explode"`) {
		t.Fatalf("error = %q, want it to name the unknown command", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want the usage text on stderr only", stdout.String())
	}
	if !strings.Contains(stderr.String(), "Usage:") {
		t.Fatalf("stderr =\n%s\nwant the usage text", stderr.String())
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dataDir, err)
	}
	if len(entries) != 0 {
		t.Fatalf("data dir %s has %d entries after an unknown command, want none", dataDir, len(entries))
	}
}

// TestAuthMissingCredentials covers the dry-run auth path: with no credentials
// file the command fails before any network call and names the missing path.
func TestAuthMissingCredentials(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	credentialsPath := filepath.Join(dataDir, "credentials.json")
	tokenPath := filepath.Join(dataDir, "token.json")

	var stdout, stderr bytes.Buffer
	err := run([]string{"auth"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("run(auth) error = nil, want a missing-credentials error")
	}
	if !strings.Contains(err.Error(), "auth:") {
		t.Fatalf("error = %q, want it prefixed with the subcommand", err)
	}
	if !strings.Contains(err.Error(), credentialsPath) {
		t.Fatalf("error = %q, want it to name %s", err, credentialsPath)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want no success message", stdout.String())
	}
	if _, statErr := os.Stat(tokenPath); !os.IsNotExist(statErr) {
		t.Fatalf("token file written despite the missing credentials: %v", statErr)
	}
}

// TestAuthFlatCredentials covers the pre-authorized credentials path: the
// command only validates the file and prints the success line, with no browser
// or network call and without writing a token file.
func TestAuthFlatCredentials(t *testing.T) {
	dir := t.TempDir()
	setBaseEnv(t, dir)
	// Keep the repository's .env out of the command's working directory.
	t.Chdir(dir)

	credentialsPath := filepath.Join(dir, "credentials.json")
	tokenPath := filepath.Join(dir, "token.json")
	flat := `{"client_id": "id", "client_secret": "secret", "refresh_token": "rt"}`
	if err := os.WriteFile(credentialsPath, []byte(flat), 0o600); err != nil {
		t.Fatalf("write credentials: %v", err)
	}

	var stdout, stderr bytes.Buffer
	if err := run([]string{"auth"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(auth) error = %v, stderr = %q", err, stderr.String())
	}
	if got, want := stdout.String(), "authenticated ok\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want no consent URL", stderr.String())
	}
	if data, err := os.ReadFile(credentialsPath); err != nil || string(data) != flat {
		t.Fatalf("credentials.json = %q (err = %v), want it left untouched", data, err)
	}
	if _, err := os.Stat(tokenPath); !os.IsNotExist(err) {
		t.Fatalf("token file written for flat credentials: %v", err)
	}
}

// TestEndToEndAnalyzeThenReport runs the golden path that needs no Gmail
// access: stored financial emails -> analyze against a fake OpenAI-compatible
// server -> transactions.csv -> report.md.
func TestEndToEndAnalyzeThenReport(t *testing.T) {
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

	var analyzeOut, analyzeErr bytes.Buffer
	if err := run([]string{"analyze"}, &analyzeOut, &analyzeErr); err != nil {
		t.Fatalf("run(analyze) error = %v, stderr = %q", err, analyzeErr.String())
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("LLM calls = %d, want 2", got)
	}
	if !strings.Contains(analyzeOut.String(), "analyzed 2 of 3 emails") {
		t.Fatalf("analyze stdout = %q, want the analyzed count", analyzeOut.String())
	}

	csvPath := filepath.Join(dataDir, "transactions.csv")
	if _, err := os.Stat(csvPath); err != nil {
		t.Fatalf("transactions.csv missing after analyze: %v", err)
	}

	var reportOut, reportErr bytes.Buffer
	if err := run([]string{"report"}, &reportOut, &reportErr); err != nil {
		t.Fatalf("run(report) error = %v, stderr = %q", err, reportErr.String())
	}

	wantRows := []string{
		"# Informe de gastos e ingresos",
		"| Transacciones analizadas | 2 |",
		"| Gastos | 2 |",
		"| Total gastos | S/ 50.00 |",
		"## 2024-05",
		"### transfer",
		"| 2024-05-01 | yape | expense | Juan Perez | S/ 25.00 | PEN |",
		"| 2024-05-02 | yape | expense | Juan Perez | S/ 25.00 | PEN |",
		"| yape | 2 |",
		"## Fuentes",
	}
	for _, want := range wantRows {
		if !strings.Contains(reportOut.String(), want) {
			t.Fatalf("report stdout =\n%s\nwant it to contain %q", reportOut.String(), want)
		}
	}

	reportPath := filepath.Join(dataDir, "report.md")
	data, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatalf("read %s: %v", reportPath, err)
	}
	if string(data) != reportOut.String() {
		t.Fatalf("report.md =\n%s\nwant the same content printed to stdout", data)
	}
}
