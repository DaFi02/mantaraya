package web

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// sseEvent is one parsed server-sent event.
type sseEvent struct {
	name string
	data string
}

// clearSignals drops the version bumps a previous test left undelivered, so a
// test only observes the bumps it makes itself.
func clearSignals(t *testing.T) {
	t.Helper()
	for {
		select {
		case <-versionSignals:
		default:
			return
		}
	}
}

// readEvents parses an event stream into a channel, so a test can wait for one
// event with a timeout instead of blocking on a read.
func readEvents(r io.Reader) <-chan sseEvent {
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

// nextEvent waits for the next event of the stream.
func nextEvent(t *testing.T, events <-chan sseEvent) sseEvent {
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

// connectEvents opens the event stream of url and returns the parsed events.
func connectEvents(t *testing.T, url string) (<-chan sseEvent, *http.Response) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+EventsPath, nil)
	if err != nil {
		t.Fatalf("build event request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url+EventsPath, err)
	}
	t.Cleanup(func() { resp.Body.Close() })

	if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", got)
	}
	return readEvents(resp.Body), resp
}

// TestEventsSendsVersionThenRefresh covers the stream of an open page: the
// current version arrives on connect, and a later version bump wakes the
// listener with one refresh event.
func TestEventsSendsVersionThenRefresh(t *testing.T) {
	clearSignals(t)
	SetVersion(41)
	// The bump of SetVersion is a pending signal of its own; this test drives
	// the change after the page connected.
	clearSignals(t)

	srv := httptest.NewServer(EventsHandler())
	defer srv.Close()

	events, _ := connectEvents(t, srv.URL)

	first := nextEvent(t, events)
	if first.name != "version" || first.data != "41" {
		t.Fatalf("first event = %+v, want version 41", first)
	}

	SetVersion(42)

	second := nextEvent(t, events)
	if second.name != "refresh" || second.data != "42" {
		t.Fatalf("second event = %+v, want refresh 42", second)
	}
}

// TestEventsDeliversPendingBump covers a bump that happened before the page
// connected, the case of a webhook write that lands between two page loads: the
// listener still reports the change instead of waiting for the next one.
func TestEventsDeliversPendingBump(t *testing.T) {
	clearSignals(t)
	SetVersion(7)

	srv := httptest.NewServer(EventsHandler())
	defer srv.Close()

	events, _ := connectEvents(t, srv.URL)

	if first := nextEvent(t, events); first.name != "version" || first.data != "7" {
		t.Fatalf("first event = %+v, want version 7", first)
	}
	if second := nextEvent(t, events); second.name != "refresh" || second.data != "7" {
		t.Fatalf("second event = %+v, want refresh 7", second)
	}
}

// TestBumpVersionNotifies covers the incrementing bump used by the in-process
// writers: every call stores and announces the next version.
func TestBumpVersionNotifies(t *testing.T) {
	clearSignals(t)
	SetVersion(10)
	clearSignals(t)

	if got := BumpVersion(); got != 11 {
		t.Fatalf("BumpVersion() = %d, want 11", got)
	}
	if got := currentVersion.Load(); got != 11 {
		t.Fatalf("currentVersion = %d, want 11", got)
	}
	if got := <-versionSignals; got != 11 {
		t.Fatalf("pending signal = %d, want 11", got)
	}
}

// TestNewMuxRoutesEvents covers the single port of serve: the SSE endpoint is
// reachable next to the page and the webhook.
func TestNewMuxRoutesEvents(t *testing.T) {
	clearSignals(t)
	SetVersion(3)

	dir := t.TempDir()
	mux := NewMux(
		Handler(Deps{DataDir: dir}),
		IngestHandler(IngestDeps{DataDir: dir, Token: "token"}),
		ConnectHandler(ConnectDeps{
			CredentialsPath: filepath.Join(dir, "credentials.json"),
			TokenPath:       filepath.Join(dir, "token.json"),
		}),
		"",
	)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	events, _ := connectEvents(t, srv.URL)
	if event := nextEvent(t, events); event.name != "version" || event.data != "3" {
		t.Fatalf("event = %+v, want version 3", event)
	}
}
