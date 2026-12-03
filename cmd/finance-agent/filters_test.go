package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	gmailapi "google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"

	"finance-agent/internal/store"
)

// writeFilters writes a filters.json into dir and returns its path.
func writeFilters(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "filters.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

// TestSendersListsStoredSenders covers the senders command end to end: per
// sender counts, the filter decision, ordering by count and the header hint.
func TestSendersListsStoredSenders(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	dir := t.TempDir()
	t.Chdir(dir)
	writeFilters(t, dir, `{"exclude_senders":["bcp.com.pe"],"include_senders":["bank.example"]}`)

	messages := []store.Message{
		{ID: "1", From: "Yape <notificaciones@yape.pe>", Subject: "Yape: pagaste S/ 25.00"},
		{ID: "2", From: "Yape <notificaciones@yape.pe>", Subject: "Constancia de operacion"},
		{ID: "3", From: "BCP <alertas@bcp.com.pe>", Subject: "Consumo con tu tarjeta"},
		{ID: "4", From: "GitHub <notifications@github.com>", Subject: "New issue assigned to you"},
		{ID: "5", From: "Bank <avisos@bank.example>", Subject: "Monthly digest"},
	}
	if err := store.New(dataDir).SaveMessages(messages); err != nil {
		t.Fatalf("SaveMessages() error = %v", err)
	}

	var stdout, stderr bytes.Buffer
	if err := run([]string{"senders"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(senders) error = %v, stderr = %q", err, stderr.String())
	}

	out := stdout.String()
	for _, want := range []string{
		"filters.json",
		"COUNT",
		"DECISION",
		"SENDER",
		"notificaciones@yape.pe",
		"heuristic",
		"alertas@bcp.com.pe",
		"excluded",
		"avisos@bank.example",
		"included",
		"notifications@github.com",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout =\n%s\nwant it to contain %q", out, want)
		}
	}

	// Sorted by count desc: the two-message sender comes first, then the
	// one-message senders by address.
	order := []string{"notificaciones@yape.pe", "alertas@bcp.com.pe", "avisos@bank.example", "notifications@github.com"}
	previous := -1
	for _, sender := range order {
		i := strings.Index(out, sender)
		if i <= previous {
			t.Fatalf("stdout =\n%s\nwant %q after the previous sender", out, sender)
		}
		previous = i
	}
}

// TestSendersMissingStore covers the missing-store path: a clear error instead
// of an empty table.
func TestSendersMissingStore(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	t.Chdir(t.TempDir())

	var stdout, stderr bytes.Buffer
	err := run([]string{"senders"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("run(senders) error = nil, want a missing-store error")
	}
	for _, want := range []string{"senders:", "messages.json", "fetch"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want it to contain %q", err, want)
		}
	}
	if stdout.Len() != 0 {
		t.Fatalf("stdout = %q, want no table without a store", stdout.String())
	}
}

// capturingLLMServer serves an OpenAI-compatible chat-completions endpoint and
// records the user prompts it receives.
func capturingLLMServer(t *testing.T, content string) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var prompts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		mu.Lock()
		for _, msg := range req.Messages {
			if msg.Role == "user" {
				prompts = append(prompts, msg.Content)
			}
		}
		mu.Unlock()

		resp := map[string]any{
			"id":    "chatcmpl-1",
			"model": "test-model",
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]string{"role": "assistant", "content": content},
				"finish_reason": "stop",
			}},
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(resp); err != nil {
			t.Errorf("encode fake response: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), prompts...)
	}
}

// TestAnalyzeAppliesFilters covers the analyze filter path: excluded senders
// never reach the LLM, included senders bypass the heuristic, and the summary
// reports how many emails the filters skipped.
func TestAnalyzeAppliesFilters(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	dir := t.TempDir()
	t.Chdir(dir)
	writeFilters(t, dir, `{"exclude_senders":["bcp.com.pe"],"include_senders":["github.com"]}`)
	if err := store.New(dataDir).SaveMessages(financialMessages()); err != nil {
		t.Fatalf("SaveMessages() error = %v", err)
	}

	srv, prompts := capturingLLMServer(t, `{"direction":"expense","amount_cents":2500,"currency":"PEN","category":"transfer","source":"yape","confidence":0.9}`)
	t.Setenv("FINANCE_AGENT_LLM_BASE_URL", srv.URL)
	t.Setenv("FINANCE_AGENT_LLM_MODEL", "test-model")

	var stdout, stderr bytes.Buffer
	if err := run([]string{"analyze"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(analyze) error = %v, stderr = %q", err, stderr.String())
	}

	out := stdout.String()
	if !strings.Contains(out, "analyzed 2 of 3 emails (1 skipped by filters)") {
		t.Fatalf("stdout = %q, want the filtered summary", out)
	}

	got := prompts()
	if len(got) != 2 {
		t.Fatalf("LLM user prompts = %d, want 2 (yape included, bcp excluded, github included)", len(got))
	}
	joined := strings.Join(got, "\n---\n")
	for _, want := range []string{"notificaciones@yape.pe", "notifications@github.com"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("LLM prompts =\n%s\nwant them to contain %q", joined, want)
		}
	}
	if strings.Contains(joined, "alertas@bcp.com.pe") {
		t.Fatalf("LLM prompts =\n%s\nwant the excluded sender dropped", joined)
	}
}

// fakeGmailSenderService returns a Gmail service whose single page lists two
// messages from different senders and counts the messages.get requests.
func fakeGmailSenderService(t *testing.T, gets *int) *gmailapi.Service {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/users/me/messages") {
			fmt.Fprint(w, `{"messages": [{"id": "m1", "threadId": "t1"}, {"id": "m2", "threadId": "t2"}]}`)
			return
		}
		*gets++
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		from := "Yape <notificaciones@yape.pe>"
		if id == "m2" {
			from = "GitHub <notifications@github.com>"
		}
		fmt.Fprintf(w, `{
			"id": %q,
			"threadId": "thread-%s",
			"payload": {"mimeType": "text/plain", "headers": [
				{"name": "From", "value": %q},
				{"name": "Subject", "value": "Notification"},
				{"name": "Date", "value": "Mon, 02 Jan 2006 15:04:05 -0700"}
			]}
		}`, id, id, from)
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

// TestFetchSkipsExcludedAtMerge covers the fetch filter path: the excluded
// message is downloaded (the pagination logic is untouched) but never saved,
// and the summary reports it.
func TestFetchSkipsExcludedAtMerge(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	dir := t.TempDir()
	t.Chdir(dir)
	writeFilters(t, dir, `{"exclude_senders":["github.com"]}`)

	var gets int
	stubFetchSeams(t, fakeGmailSenderService(t, &gets))

	var stdout, stderr bytes.Buffer
	if err := run([]string{"fetch", "-max-results", "2"}, &stdout, &stderr); err != nil {
		t.Fatalf("run(fetch) error = %v, stderr = %q", err, stderr.String())
	}

	want := "fetched 1 new messages (0 skipped, 0 errors, 1 skipped by filters)\n"
	if got := stdout.String(); got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if gets != 2 {
		t.Fatalf("messages.get requests = %d, want 2 (both downloaded, filtered at merge)", gets)
	}

	stored, err := store.New(dataDir).LoadMessages()
	if err != nil {
		t.Fatalf("LoadMessages() error = %v", err)
	}
	if len(stored) != 1 || stored[0].ID != "m1" {
		t.Fatalf("stored messages = %#v, want only m1", stored)
	}
}

// TestFetchMalformedFilters keeps the fetch failure clear when filters.json is
// broken: the error names the command and the file, and nothing is stored.
func TestFetchMalformedFilters(t *testing.T) {
	dataDir := t.TempDir()
	setBaseEnv(t, dataDir)
	dir := t.TempDir()
	t.Chdir(dir)
	writeFilters(t, dir, "{not json")

	var gets int
	stubFetchSeams(t, fakeGmailSenderService(t, &gets))

	var stdout, stderr bytes.Buffer
	err := run([]string{"fetch"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("run(fetch) error = nil, want a filters decode error")
	}
	if !strings.Contains(err.Error(), "fetch:") || !strings.Contains(err.Error(), "filters.json") {
		t.Fatalf("error = %q, want it to name fetch and filters.json", err)
	}
	if entries, readErr := os.ReadDir(dataDir); readErr == nil && len(entries) != 0 {
		t.Fatalf("data dir has %d entries after a filters failure, want none", len(entries))
	}
}
