package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeDotEnv writes content as .env inside dir and makes dir the working
// directory for the test, so the loader finds it at the documented location.
func writeDotEnv(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(content), 0o600); err != nil {
		t.Fatalf("write .env: %v", err)
	}
	t.Chdir(dir)
}

// TestLoadDotEnvSetsUnsetVariables covers the base case: a key absent from the
// process environment is exported from .env in the working directory.
func TestLoadDotEnvSetsUnsetVariables(t *testing.T) {
	const key = "FINANCE_AGENT_TEST_DOTENV_ONLY"
	t.Cleanup(func() {
		if err := os.Unsetenv(key); err != nil {
			t.Errorf("Unsetenv(%s): %v", key, err)
		}
	})

	dir := t.TempDir()
	writeDotEnv(t, dir, key+"=from-file\n")

	if err := loadDotEnv(); err != nil {
		t.Fatalf("loadDotEnv() error = %v, want nil", err)
	}
	if got := os.Getenv(key); got != "from-file" {
		t.Fatalf("%s = %q after loadDotEnv(), want %q", key, got, "from-file")
	}
}

// TestLoadDotEnvKeepsExportedVariables covers the merge rule: a variable
// already exported in the process environment wins over the .env value.
func TestLoadDotEnvKeepsExportedVariables(t *testing.T) {
	const key = "FINANCE_AGENT_TEST_DOTENV_EXPORTED"
	t.Setenv(key, "from-process")

	dir := t.TempDir()
	writeDotEnv(t, dir, key+"=from-file\n")

	if err := loadDotEnv(); err != nil {
		t.Fatalf("loadDotEnv() error = %v, want nil", err)
	}
	if got := os.Getenv(key); got != "from-process" {
		t.Fatalf("%s = %q after loadDotEnv(), want the exported %q", key, got, "from-process")
	}
}

// TestLoadDotEnvMissingFile covers the silent path: with no .env in the
// working directory the loader succeeds and exports nothing.
func TestLoadDotEnvMissingFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	if err := loadDotEnv(); err != nil {
		t.Fatalf("loadDotEnv() with no .env error = %v, want nil", err)
	}
	if entries, err := os.ReadDir(dir); err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	} else if len(entries) != 0 {
		t.Fatalf("working dir %s has %d entries after loadDotEnv(), want none", dir, len(entries))
	}
}

// TestRunLoadsDotEnvBeforeDispatch proves the loading happens on the dispatch
// path itself: a .env value in the working directory reaches config before the
// subcommand runs.
func TestRunLoadsDotEnvBeforeDispatch(t *testing.T) {
	const key = "FINANCE_AGENT_MONTHS"
	previous, had := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("Unsetenv(%s): %v", key, err)
	}
	t.Cleanup(func() {
		if had {
			if err := os.Setenv(key, previous); err != nil {
				t.Errorf("restore %s: %v", key, err)
			}
			return
		}
		if err := os.Unsetenv(key); err != nil {
			t.Errorf("Unsetenv(%s): %v", key, err)
		}
	})

	dir := t.TempDir()
	writeDotEnv(t, dir, key+"=0\n")

	var stdout, stderr bytes.Buffer
	err := run([]string{"fetch"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("run(fetch) error = nil, want the .env months value to be rejected")
	}
	if !strings.Contains(err.Error(), "months lookback must be >= 1") {
		t.Fatalf("error = %q, want it to report the .env months lookback", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want no output", stdout.String())
	}
}
