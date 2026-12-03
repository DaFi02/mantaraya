package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gmailapi "google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"

	"finance-agent/internal/store"
)

// fakeGmailService returns a Gmail service backed by a server that lists and
// delivers m1 and m2 on a single page, and counts the messages.get requests it
// serves in gets.
func fakeGmailService(t *testing.T, gets *int) *gmailapi.Service {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/users/me/messages") {
			fmt.Fprint(w, `{"messages": [{"id": "m1", "threadId": "t1"}, {"id": "m2", "threadId": "t2"}]}`)
			return
		}
		*gets++
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		fmt.Fprintf(w, `{
			"id": %q,
			"threadId": "thread-%s",
			"payload": {"mimeType": "text/plain", "headers": [
				{"name": "From", "value": "Yape <notificaciones@yape.pe>"},
				{"name": "Subject", "value": "Pago recibido"},
				{"name": "Date", "value": "Mon, 02 Jan 2006 15:04:05 -0700"}
			]}
		}`, id, id)
	}))
	t.Cleanup(srv.Close)

	svc, err := gmailapi.NewService(context.Background(),
		option.WithEndpoint(srv.URL+"/"),
		option.WithoutAuthentication(),
	)
	if err != nil {
		t.Fatalf("gmailapi.NewService() error = %v, want nil", err)
	}
	return svc
}

// stubFetchSeams points the fetch command at svc and removes the real pacing
// sleeps, restoring both seams when the test ends.
func stubFetchSeams(t *testing.T, svc *gmailapi.Service) {
	t.Helper()

	previousService, previousSleep := gmailService, fetchSleep
	t.Cleanup(func() {
		gmailService, fetchSleep = previousService, previousSleep
	})
	gmailService = func(context.Context, string, string) (*gmailapi.Service, error) { return svc, nil }
	fetchSleep = func(time.Duration) {}
}

// TestFetchIsResumable covers the resume path end to end: the first run stores
// the fetched messages next to the existing ones, and the second run skips them
// all without a single messages.get request.
func TestFetchIsResumable(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)

	// A message outside the fake server's page proves the store is merged, not
	// replaced.
	existing := store.Message{ID: "m0", Subject: "older message"}
	if err := store.New(dataDir).SaveMessages([]store.Message{existing}); err != nil {
		t.Fatalf("SaveMessages() error = %v", err)
	}

	var gets int
	stubFetchSeams(t, fakeGmailService(t, &gets))

	var firstOut, firstErr bytes.Buffer
	if err := run([]string{"fetch", "-max-results", "2"}, &firstOut, &firstErr); err != nil {
		t.Fatalf("run(fetch) error = %v, stderr = %q", err, firstErr.String())
	}
	if got, want := firstOut.String(), "fetched 2 new messages (0 skipped, 0 errors)\n"; got != want {
		t.Fatalf("first run stdout = %q, want %q", got, want)
	}
	if gets != 2 {
		t.Fatalf("first run messages.get requests = %d, want 2", gets)
	}
	stored, err := store.New(dataDir).LoadMessages()
	if err != nil {
		t.Fatalf("LoadMessages() error = %v", err)
	}
	if len(stored) != 3 || stored[0].ID != "m0" {
		t.Fatalf("stored messages = %#v, want m0 kept and m1, m2 appended", stored)
	}

	var secondOut, secondErr bytes.Buffer
	if err := run([]string{"fetch", "-max-results", "2"}, &secondOut, &secondErr); err != nil {
		t.Fatalf("second run(fetch) error = %v, stderr = %q", err, secondErr.String())
	}
	if got, want := secondOut.String(), "fetched 0 new messages (2 skipped, 0 errors)\n"; got != want {
		t.Fatalf("second run stdout = %q, want %q", got, want)
	}
	if gets != 2 {
		t.Fatalf("messages.get requests after the second run = %d, want 2 (nothing re-fetched)", gets)
	}
	stored, err = store.New(dataDir).LoadMessages()
	if err != nil {
		t.Fatalf("LoadMessages() error = %v", err)
	}
	if len(stored) != 3 {
		t.Fatalf("stored messages after the second run = %d, want 3", len(stored))
	}
}
