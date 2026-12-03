package main

import (
	"bytes"
	"net"
	"strings"
	"testing"
)

// TestServeHelp covers the serve flags: -addr is documented and its default
// comes from FINANCE_AGENT_WEB_ADDR.
func TestServeHelp(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	t.Setenv("FINANCE_AGENT_WEB_ADDR", ":9999")

	var stdout, stderr bytes.Buffer
	if err := run([]string{"serve", "-h"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(serve -h) error = %v", err)
	}
	for _, want := range []string{"-addr", `":9999"`} {
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("stderr =\n%s\nwant it to contain %q", stderr.String(), want)
		}
	}
}

// TestServeBusyPort covers the bind failure: serve returns a plain error naming
// the command and the address instead of panicking.
func TestServeBusyPort(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)

	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen on a free port: %v", err)
	}
	defer busy.Close()
	addr := busy.Addr().String()

	var stdout, stderr bytes.Buffer
	err = run([]string{"serve", "-addr", addr}, &stdout, &stderr)
	if err == nil {
		t.Fatal("run(serve) error = nil, want the bind error of a busy port")
	}
	for _, want := range []string{"serve:", addr} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want it to contain %q", err, want)
		}
	}
	if !strings.Contains(stdout.String(), "serving http://localhost") {
		t.Fatalf("stdout = %q, want the serving line", stdout.String())
	}
}
