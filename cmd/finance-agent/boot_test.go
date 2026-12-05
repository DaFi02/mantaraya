package main

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// bootSecretMarker is embedded in the credentials content of the tests so an
// error message that leaks the value fails the test.
const bootSecretMarker = "SECRET-MARKER-DO-NOT-LOG"

// TestRunMaterializesCredentialsBeforeDispatch covers the boot step: run()
// writes the base64 credentials before dispatching even a command that does not
// need them.
func TestRunMaterializesCredentialsBeforeDispatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "data", "credentials.json")
	content := `{"client_secret":"` + bootSecretMarker + `"}`
	t.Setenv("FINANCE_AGENT_GMAIL_CREDENTIALS", path)
	t.Setenv("FINANCE_AGENT_GMAIL_CREDENTIALS_B64", base64.StdEncoding.EncodeToString([]byte(content)))

	var stdout, stderr bytes.Buffer
	if err := run([]string{"help"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(help) error = %v, want nil", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	if string(got) != content {
		t.Fatalf("credentials content = %q, want %q", got, content)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(%s): %v", path, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("credentials mode = %o, want 600", perm)
	}
}

// TestRunBootFailureStopsDispatch covers the error path: a boot failure is
// returned as "boot: ..." and the command is not dispatched.
func TestRunBootFailureStopsDispatch(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FINANCE_AGENT_GMAIL_CREDENTIALS", filepath.Join(dir, "credentials.json"))
	t.Setenv("FINANCE_AGENT_GMAIL_CREDENTIALS_B64", bootSecretMarker+"!!!")

	var stdout, stderr bytes.Buffer
	err := run([]string{"help"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("run(help) error = nil, want a boot error")
	}
	if !strings.HasPrefix(err.Error(), "boot: ") {
		t.Fatalf("error = %q, want the boot prefix", err)
	}
	if strings.Contains(err.Error(), bootSecretMarker) {
		t.Fatalf("error = %q, want it to hide the credentials value", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want the command not dispatched", stdout.String())
	}
}
