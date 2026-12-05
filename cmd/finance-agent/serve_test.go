package main

import (
	"bufio"
	"bytes"
	"context"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"finance-agent/internal/config"
	"finance-agent/internal/web"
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

// sseEvent is one parsed server-sent event of the serve event stream.
type sseEvent struct {
	name string
	data string
}

// readSSEEvents parses an event stream into a channel, so a test can wait for
// one event with a timeout.
func readSSEEvents(r io.Reader) <-chan sseEvent {
	events := make(chan sseEvent, 8)
	go func() {
		defer close(events)
		scanner := bufio.NewScanner(r)
		var current sseEvent
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				current.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				current.data = strings.TrimPrefix(line, "data: ")
			case line == "" && current.name != "":
				events <- current
				current = sseEvent{}
			}
		}
	}()
	return events
}

// nextSSEEvent waits for the next event of the stream.
func nextSSEEvent(t *testing.T, events <-chan sseEvent) sseEvent {
	t.Helper()
	select {
	case event, ok := <-events:
		if !ok {
			t.Fatal("event stream closed before the expected event")
		}
		return event
	case <-time.After(10 * time.Second):
		t.Fatal("no event arrived within the timeout")
	}
	return sseEvent{}
}

// connectEvents opens the event stream of the serve handler.
func connectEvents(t *testing.T, url string) <-chan sseEvent {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+web.EventsPath, nil)
	if err != nil {
		t.Fatalf("build event request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url+web.EventsPath, err)
	}
	t.Cleanup(func() { resp.Body.Close() })

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("event status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", got)
	}
	return readSSEEvents(resp.Body)
}

// TestServeEventsRefreshOnIngest covers the realtime path end to end: the page
// holds an open event stream, an accepted notification bumps the data version
// and the stream answers the refresh event that makes the page reload.
func TestServeEventsRefreshOnIngest(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	t.Setenv("FINANCE_AGENT_INGEST_TOKEN", "secret-token")
	writeIngestTransactions(t, dataDir)

	cfg, err := config.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	handler := serveHandler(cfg)
	srv := httptest.NewServer(handler)
	defer srv.Close()

	events := connectEvents(t, srv.URL)
	first := nextSSEEvent(t, events)
	if first.name != "version" {
		t.Fatalf("first event = %+v, want the current version on connect", first)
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

	second := nextSSEEvent(t, events)
	if second.name != "refresh" {
		t.Fatalf("second event = %+v, want the refresh after the notification", second)
	}
}

// TestServeEventsAfterIngest covers a notification accepted before the page
// opened: the pending version bump still makes the stream report the refresh.
func TestServeEventsAfterIngest(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	t.Setenv("FINANCE_AGENT_INGEST_TOKEN", "secret-token")
	writeIngestTransactions(t, dataDir)

	cfg, err := config.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	handler := serveHandler(cfg)

	rec := postIngest(t, handler, "secret-token", map[string]any{
		"app_package": "com.bcp.innovacxion.yapeapp",
		"title":       "Yape: pagaste S/ 30.00",
		"text":        "Pagaste S/ 30.00 a Maria Torres.",
		"posted_at":   time.Now().UnixMilli(),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("ingest status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}

	srv := httptest.NewServer(handler)
	defer srv.Close()

	events := connectEvents(t, srv.URL)
	if first := nextSSEEvent(t, events); first.name != "version" {
		t.Fatalf("first event = %+v, want the current version on connect", first)
	}
	if second := nextSSEEvent(t, events); second.name != "refresh" {
		t.Fatalf("second event = %+v, want the refresh of the pending bump", second)
	}
}

// TestServeConnectRoutes covers the wiring of the dashboard connect flow: the
// consent page builds its link from the configured credentials file, and the
// callback refuses a forged state without storing anything.
func TestServeConnectRoutes(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	credentialsPath := filepath.Join(dataDir, "credentials.json")
	if err := os.WriteFile(credentialsPath,
		[]byte(`{"client_id": "id", "client_secret": "shh-secret", "refresh_token": "rt"}`), 0o600); err != nil {
		t.Fatalf("write credentials: %v", err)
	}

	cfg, err := config.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}
	srv := httptest.NewServer(serveHandler(cfg))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/connect")
	if err != nil {
		t.Fatalf("GET /connect: %v", err)
	}
	defer resp.Body.Close()
	page, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read /connect: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("connect status = %d, want %d (body %q)", resp.StatusCode, http.StatusOK, page)
	}
	// The redirect URI keeps the default https scheme and the request host.
	for _, want := range []string{"accounts.google.com/o/oauth2/auth", "https://" + srv.Listener.Addr().String() + "/connect/callback"} {
		if !strings.Contains(string(page), want) {
			t.Fatalf("connect body =\n%s\nwant it to contain %q", page, want)
		}
	}
	if strings.Contains(string(page), "shh-secret") {
		t.Fatalf("connect body echoes the client secret: %s", page)
	}
	t.Setenv("FINANCE_AGENT_INGEST_TOKEN", "deployed-token")
	rec := httptest.NewRecorder()
	serveHandler(cfg).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/connect", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("connect without bearer status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}

	callback, err := http.Get(srv.URL + web.ConnectCallbackPath + "?state=forged")
	if err != nil {
		t.Fatalf("GET %s: %v", web.ConnectCallbackPath, err)
	}
	defer callback.Body.Close()
	if callback.StatusCode != http.StatusUnauthorized {
		t.Fatalf("callback status = %d, want %d", callback.StatusCode, http.StatusUnauthorized)
	}
	if _, err := os.Stat(cfg.GmailToken); !os.IsNotExist(err) {
		t.Fatalf("token file written for a rejected callback: %v", err)
	}
}

// TestUsageMentionsSchedulerAndEvents covers the help text: serve documents the
// Gmail scheduler variables and the event stream.
func TestUsageMentionsSchedulerAndEvents(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)

	var stdout, stderr bytes.Buffer
	if err := run([]string{"help"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(help) error = %v", err)
	}
	for _, want := range []string{
		"FINANCE_AGENT_CRON_HOURS",
		"FINANCE_AGENT_CRON_MAX_RESULTS",
		"/connect/callback",
		"/events",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Fatalf("stdout =\n%s\nwant it to contain %q", stdout.String(), want)
		}
	}
}

// TestServeServerTimeouts covers the HTTP server of serve: header reads are
// bounded and idle connections are dropped, while ReadTimeout stays unset so the
// event stream can keep its connection open.
func TestServeServerTimeouts(t *testing.T) {
	var handler http.Handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	srv := serveServer(":0", handler)

	if srv.Addr != ":0" {
		t.Fatalf("Addr = %q, want %q", srv.Addr, ":0")
	}
	if srv.ReadHeaderTimeout != 10*time.Second {
		t.Fatalf("ReadHeaderTimeout = %v, want 10s", srv.ReadHeaderTimeout)
	}
	if srv.IdleTimeout != 60*time.Second {
		t.Fatalf("IdleTimeout = %v, want 60s", srv.IdleTimeout)
	}
	if srv.ReadTimeout != 0 {
		t.Fatalf("ReadTimeout = %v, want 0 (the event stream needs the connection open)", srv.ReadTimeout)
	}
	if srv.Handler == nil {
		t.Fatal("Handler = nil, want the serve handler")
	}
}

// TestServeRendersDashboardInTimezone covers the wiring of the display location:
// the page of serve renders its dates in FINANCE_AGENT_TZ, America/Lima by
// default, and follows an override.
func TestServeRendersDashboardInTimezone(t *testing.T) {
	render := func(t *testing.T, tz string) string {
		t.Helper()
		dataDir := t.TempDir()
		setBaseEnv(t, dataDir)
		t.Setenv("FINANCE_AGENT_TZ", tz)
		writeIngestTransactions(t, dataDir)

		cfg, err := config.LoadConfig()
		if err != nil {
			t.Fatalf("LoadConfig() error = %v", err)
		}
		rec := httptest.NewRecorder()
		serveHandler(cfg).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("page status = %d, want %d", rec.Code, http.StatusOK)
		}
		// The template escapes the "+" of a positive offset.
		return html.UnescapeString(rec.Body.String())
	}

	t.Run("default America/Lima", func(t *testing.T) {
		body := render(t, "")
		if !strings.Contains(body, "Rendered at ") || !strings.Contains(body, " -05:00</p>") {
			t.Fatalf("page =\n%s\nwant the America/Lima rendered-at line", body)
		}
	})

	t.Run("override UTC", func(t *testing.T) {
		body := render(t, "UTC")
		if !strings.Contains(body, " +00:00</p>") {
			t.Fatalf("page =\n%s\nwant the UTC rendered-at line", body)
		}
	})
}
