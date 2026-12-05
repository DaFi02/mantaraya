package scheduler

import (
	"context"
	"encoding/base64"
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gmailapi "google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"

	"finance-agent/internal/store"
)

// tickNow is the fixed clock of every test tick, so the fetch window is
// observable.
var tickNow = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

// recorder collects what a tick logged, published and bumped, so a test can
// assert on the reporting instead of the process output.
type recorder struct {
	mu       sync.Mutex
	logs     []string
	warns    []string
	versions []int64
}

func (r *recorder) logf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

func (r *recorder) warnf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.warns = append(r.warns, fmt.Sprintf(format, args...))
}

func (r *recorder) onVersion(version int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.versions = append(r.versions, version)
}

func (r *recorder) warnLines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.warns...)
}

func (r *recorder) logLines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.logs...)
}

func (r *recorder) versionValues() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int64(nil), r.versions...)
}

// flatCredentials is a pre-authorized credentials file: it already carries the
// refresh token, so a tick needs no token file.
const flatCredentials = `{"client_id":"client","client_secret":"secret","refresh_token":"refresh"}`

// newTestDeps builds the Deps of a tick that reads the shipped formats.json,
// keeps every path in temporary directories and records its logs.
func newTestDeps(t *testing.T) (Deps, *recorder) {
	t.Helper()

	dataDir := t.TempDir()
	credentialsPath := filepath.Join(dataDir, "credentials.json")
	if err := os.WriteFile(credentialsPath, []byte(flatCredentials), 0o600); err != nil {
		t.Fatalf("write %s: %v", credentialsPath, err)
	}

	rec := &recorder{}
	deps := Deps{
		DataDir:          dataDir,
		GmailCredentials: credentialsPath,
		GmailToken:       filepath.Join(dataDir, "token.json"),
		Months:           2,
		MaxResults:       50,
		DedupWindow:      10 * time.Minute,
		FiltersPath:      filepath.Join(dataDir, "filters.json"),
		FormatsPath:      filepath.Join("..", "..", "formats.json"),
		Now:              func() time.Time { return tickNow },
		Sleep:            func(time.Duration) {},
		Logf:             rec.logf,
		Warnf:            rec.warnf,
		OnVersion:        rec.onVersion,
	}
	return deps, rec
}

// newFakeService returns a Gmail service whose requests are answered by handler,
// without any network access.
func newFakeService(t *testing.T, handler http.HandlerFunc) *gmailapi.Service {
	t.Helper()

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	svc, err := gmailapi.NewService(context.Background(),
		option.WithEndpoint(srv.URL+"/"),
		option.WithoutAuthentication(),
	)
	if err != nil {
		t.Fatalf("gmailapi.NewService() error = %v", err)
	}
	return svc
}

// openService returns the Deps hook that always hands back svc.
func openService(svc *gmailapi.Service) func(context.Context) (*gmailapi.Service, error) {
	return func(context.Context) (*gmailapi.Service, error) { return svc, nil }
}

// isListRequest reports whether r asks for the messages list rather than get.
func isListRequest(r *http.Request) bool {
	return strings.HasSuffix(r.URL.Path, "/users/me/messages")
}

// messageID returns the message ID of a users.messages.get request.
func messageID(r *http.Request) string {
	return r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
}

// listPage writes a users.messages.list response carrying ids.
func listPage(w http.ResponseWriter, ids ...string) {
	refs := make([]string, 0, len(ids))
	for _, id := range ids {
		refs = append(refs, fmt.Sprintf(`{"id": %q, "threadId": "thread-%s"}`, id, id))
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"messages": [%s]}`, strings.Join(refs, ","))
}

// messageResponse writes a users.messages.get response with one text/plain
// body and the given headers.
func messageResponse(w http.ResponseWriter, id, from, subject, body string) {
	payload := fmt.Sprintf(`{"mimeType": "text/plain", "headers": [
		{"name": "From", "value": %q},
		{"name": "Subject", "value": %q},
		{"name": "Date", "value": "Mon, 02 Jan 2006 15:04:05 -0700"}
	], "body": {"data": %q}}`, from, subject, base64.URLEncoding.EncodeToString([]byte(body)))

	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"id": %q, "threadId": "thread-%s", "payload": %s}`, id, id, payload)
}

// readCSV loads the transactions CSV a tick wrote.
func readCSV(t *testing.T, dataDir string) [][]string {
	t.Helper()

	path := filepath.Join(dataDir, "transactions.csv")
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

// containsLine reports whether any line contains want.
func containsLine(lines []string, want string) bool {
	for _, line := range lines {
		if strings.Contains(line, want) {
			return true
		}
	}
	return false
}

// TestTickFetchesAnalyzesAndWritesCSV covers one complete tick: the new Gmail
// messages land in the store, the deterministic format registry extracts the
// Yape payment without any LLM, transactions.csv is written and the version is
// bumped once.
func TestTickFetchesAnalyzesAndWritesCSV(t *testing.T) {
	deps, rec := newTestDeps(t)
	svc := newFakeService(t, func(w http.ResponseWriter, r *http.Request) {
		if isListRequest(r) {
			listPage(w, "m1", "m2")
			return
		}
		switch messageID(r) {
		case "m1":
			messageResponse(w, "m1", "Yape <notificaciones@yape.pe>", "Pago Yape",
				"Yapeaste S/ 120.00 a Maria Torres")
		default:
			messageResponse(w, "m2", "newsletter@example.test", "Weekly digest",
				"Nothing financial here.")
		}
	})
	deps.OpenService = openService(svc)

	if err := New(deps).Tick(context.Background()); err != nil {
		t.Fatalf("Tick() error = %v, want nil", err)
	}

	messages, err := store.New(deps.DataDir).LoadMessages()
	if err != nil {
		t.Fatalf("LoadMessages() error = %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("store has %d messages, want 2", len(messages))
	}

	records := readCSV(t, deps.DataDir)
	if len(records) != 2 {
		t.Fatalf("transactions.csv has %d records, want header + 1 row: %v", len(records), records)
	}
	row := records[1]
	if row[0] != "tx-m1" || row[4] != "expense" || row[5] != "12000" || row[6] != "PEN" {
		t.Fatalf("row = %v, want the Yape expense of 12000 PEN cents", row)
	}
	if row[13] != "yape-yapeaste" {
		t.Fatalf("format_id = %q, want the deterministic Yape format", row[13])
	}

	if got := rec.versionValues(); len(got) != 1 || got[0] != 1 {
		t.Fatalf("versions = %v, want exactly [1]", got)
	}
	if !containsLine(rec.logLines(), "saved 1 transactions") {
		t.Fatalf("logs = %v, want the tick summary", rec.logLines())
	}
	wantOutcome := "tick: fetched 2 new (0 skipped mbox, 0 errs), analyzed 1, saved 1 txs (0 LLM failures), 0 internal, 0 dups"
	if !containsLine(rec.logLines(), wantOutcome) {
		t.Fatalf("logs = %v, want the tick outcome line %q", rec.logLines(), wantOutcome)
	}
	if !containsLine(rec.warnLines(), "LLM") {
		t.Fatalf("warnings = %v, want the missing-LLM warning of a deterministic-only run", rec.warnLines())
	}
}

// TestTickSkipsKnownMessages covers the incremental resume: a second tick asks
// Gmail for no message it already stored, yet rewrites the CSV and bumps the
// version again.
func TestTickSkipsKnownMessages(t *testing.T) {
	deps, rec := newTestDeps(t)
	gets := 0
	svc := newFakeService(t, func(w http.ResponseWriter, r *http.Request) {
		if isListRequest(r) {
			listPage(w, "m1")
			return
		}
		gets++
		messageResponse(w, messageID(r), "Yape <notificaciones@yape.pe>", "Pago Yape",
			"Yapeaste S/ 120.00 a Maria Torres")
	})
	deps.OpenService = openService(svc)

	s := New(deps)
	if err := s.Tick(context.Background()); err != nil {
		t.Fatalf("first Tick() error = %v, want nil", err)
	}
	if err := s.Tick(context.Background()); err != nil {
		t.Fatalf("second Tick() error = %v, want nil", err)
	}

	if gets != 1 {
		t.Fatalf("message gets = %d, want 1 (the stored message is skipped)", gets)
	}
	if got := rec.versionValues(); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("versions = %v, want [1 2]", got)
	}
	if records := readCSV(t, deps.DataDir); len(records) != 2 {
		t.Fatalf("transactions.csv has %d records, want the single transaction again", len(records))
	}
}

// TestTickWithoutLLMSettingsKeepsDeterministicRun covers a deployment without
// the LLM environment: the formats.json emails are still extracted, the emails
// only the model could read stay unknown, and the tick writes its CSV instead
// of failing.
func TestTickWithoutLLMSettingsKeepsDeterministicRun(t *testing.T) {
	deps, rec := newTestDeps(t)
	svc := newFakeService(t, func(w http.ResponseWriter, r *http.Request) {
		if isListRequest(r) {
			listPage(w, "m1", "m2")
			return
		}
		switch messageID(r) {
		case "m1":
			messageResponse(w, "m1", "Yape <notificaciones@yape.pe>", "Pago Yape",
				"Yapeaste S/ 120.00 a Maria Torres")
		default:
			// A financial sender whose wording no formats.json entry reads: only
			// the LLM could classify it.
			messageResponse(w, "m2", "alertas@bcp.com.pe", "Consumo con tu tarjeta",
				"Gracias por tu compra.")
		}
	})
	deps.OpenService = openService(svc)

	if err := New(deps).Tick(context.Background()); err != nil {
		t.Fatalf("Tick() error = %v, want nil", err)
	}

	records := readCSV(t, deps.DataDir)
	if len(records) != 3 {
		t.Fatalf("transactions.csv has %d records, want header + 2 rows", len(records))
	}
	if got := records[1][4]; got != "expense" {
		t.Fatalf("first row direction = %q, want the deterministic expense", got)
	}
	if got := records[2][4]; got != "unknown" {
		t.Fatalf("second row direction = %q, want unknown without an LLM", got)
	}
	if !containsLine(rec.warnLines(), "LLM") {
		t.Fatalf("warnings = %v, want the deterministic-only warning", rec.warnLines())
	}
}

// TestTickRejectsOverlappingRun covers the concurrency guard: a tick that is
// still fetching makes the next Tick return ErrBusy instead of writing the
// store twice.
func TestTickRejectsOverlappingRun(t *testing.T) {
	deps, rec := newTestDeps(t)
	started := make(chan struct{}, 1)
	gate := make(chan struct{})
	svc := newFakeService(t, func(w http.ResponseWriter, r *http.Request) {
		if isListRequest(r) {
			select {
			case started <- struct{}{}:
			default:
			}
			<-gate
			listPage(w, "m1")
			return
		}
		messageResponse(w, messageID(r), "Yape <notificaciones@yape.pe>", "Pago Yape",
			"Yapeaste S/ 120.00 a Maria Torres")
	})
	deps.OpenService = openService(svc)

	s := New(deps)
	first := make(chan error, 1)
	go func() { first <- s.Tick(context.Background()) }()
	<-started

	if err := s.Tick(context.Background()); !errors.Is(err, ErrBusy) {
		t.Fatalf("concurrent Tick() error = %v, want ErrBusy", err)
	}
	if !containsLine(rec.warnLines(), "already running") {
		t.Fatalf("warnings = %v, want the skipped-overlap warning", rec.warnLines())
	}

	close(gate)
	if err := <-first; err != nil {
		t.Fatalf("first Tick() error = %v, want nil", err)
	}
	if got := rec.versionValues(); len(got) != 1 {
		t.Fatalf("versions = %v, want exactly one bump (the skipped tick wrote nothing)", got)
	}
}

// TestTickFetchFailureKeepsTheOutcomeVisible covers the failed-fetch path: the
// warning and the outcome line both name the stage (phase=fetch) and the error,
// so a tick that dies before the analysis stays visible when only the outcome
// stream reaches the log.
func TestTickFetchFailureKeepsTheOutcomeVisible(t *testing.T) {
	deps, rec := newTestDeps(t)
	svc := newFakeService(t, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	})
	deps.OpenService = openService(svc)

	err := New(deps).Tick(context.Background())
	if err == nil {
		t.Fatal("Tick() error = nil, want the fetch failure")
	}
	if !strings.Contains(err.Error(), "fetch messages") {
		t.Fatalf("Tick() error = %v, want the failing step named", err)
	}
	if !containsLine(rec.warnLines(), "tick failed (phase=fetch): ") {
		t.Fatalf("warnings = %v, want the phase=fetch warning", rec.warnLines())
	}
	if !containsLine(rec.logLines(), "tick: failed (phase=fetch): ") {
		t.Fatalf("logs = %v, want the outcome line naming phase=fetch", rec.logLines())
	}
	if !containsLine(rec.logLines(), "fetch messages") {
		t.Fatalf("logs = %v, want the outcome line carrying the error", rec.logLines())
	}
	if _, err := os.Stat(filepath.Join(deps.DataDir, "transactions.csv")); !os.IsNotExist(err) {
		t.Fatalf("transactions.csv written despite the failed tick: %v", err)
	}
}

// TestTickFailureOutsideTheNamedStagesKeepsThePlainWarning covers the previous
// behaviour of a tick that dies in a step without a cause code: the warning is
// still "tick failed: ..." (now emitted by Tick itself, which used to be the
// run loop's job) and the outcome line repeats it.
func TestTickFailureOutsideTheNamedStagesKeepsThePlainWarning(t *testing.T) {
	deps, rec := newTestDeps(t)
	deps.FormatsPath = filepath.Join(deps.DataDir, "missing-formats.json")

	if err := New(deps).Tick(context.Background()); err == nil {
		t.Fatal("Tick() error = nil, want the formats failure")
	}
	if !containsLine(rec.warnLines(), "tick failed: load formats: ") {
		t.Fatalf("warnings = %v, want the plain tick-failed warning", rec.warnLines())
	}
	if containsLine(rec.warnLines(), "phase=") {
		t.Fatalf("warnings = %v, want no cause code for a step outside fetch and analyze", rec.warnLines())
	}
	if !containsLine(rec.logLines(), "tick: failed: load formats: ") {
		t.Fatalf("logs = %v, want the outcome line of the failed tick", rec.logLines())
	}
}

// TestTickSkipsWithoutReadableCredentials covers the deployment safety: with
// missing Gmail files the tick logs a warning and returns instead of failing
// the serve process or opening an interactive login.
func TestTickSkipsWithoutReadableCredentials(t *testing.T) {
	t.Run("missing credentials", func(t *testing.T) {
		deps, rec := newTestDeps(t)
		if err := os.Remove(deps.GmailCredentials); err != nil {
			t.Fatalf("remove credentials: %v", err)
		}

		if err := New(deps).Tick(context.Background()); err != nil {
			t.Fatalf("Tick() error = %v, want a silent skip", err)
		}
		if !containsLine(rec.warnLines(), "tick skipped (phase=credentials): ") {
			t.Fatalf("warnings = %v, want the unreadable-credentials warning with its cause code", rec.warnLines())
		}
		if !containsLine(rec.logLines(), "tick: skipped (phase=credentials): ") {
			t.Fatalf("logs = %v, want the skipped-tick outcome line", rec.logLines())
		}
		if _, err := os.Stat(filepath.Join(deps.DataDir, "transactions.csv")); !os.IsNotExist(err) {
			t.Fatalf("transactions.csv written despite the skipped tick: %v", err)
		}
	})

	t.Run("desktop credentials without token", func(t *testing.T) {
		deps, rec := newTestDeps(t)
		desktop := `{"installed":{"client_id":"client","project_id":"p","auth_uri":"https://accounts.google.com/o/oauth2/auth","token_uri":"https://oauth2.googleapis.com/token","client_secret":"secret"}}`
		if err := os.WriteFile(deps.GmailCredentials, []byte(desktop), 0o600); err != nil {
			t.Fatalf("write credentials: %v", err)
		}

		if err := New(deps).Tick(context.Background()); err != nil {
			t.Fatalf("Tick() error = %v, want a silent skip", err)
		}
		if !containsLine(rec.warnLines(), "tick skipped (phase=credentials): ") ||
			!containsLine(rec.warnLines(), "token") {
			t.Fatalf("warnings = %v, want the missing-token warning with its cause code", rec.warnLines())
		}
		if _, err := os.Stat(filepath.Join(deps.DataDir, "transactions.csv")); !os.IsNotExist(err) {
			t.Fatalf("transactions.csv written despite the skipped tick: %v", err)
		}
	})
}

// TestTickReopensGmailServiceEachTick covers the reconnect path of a running
// server: every tick opens the Gmail service again, so a token stored by the
// dashboard connect flow is picked up without a restart and a failed open is
// never cached.
func TestTickReopensGmailServiceEachTick(t *testing.T) {
	deps, rec := newTestDeps(t)
	svc := newFakeService(t, func(w http.ResponseWriter, r *http.Request) {
		if isListRequest(r) {
			listPage(w, "m1")
			return
		}
		messageResponse(w, messageID(r), "Yape <notificaciones@yape.pe>", "Pago Yape",
			"Yapeaste S/ 80.00 a Luis Ramos")
	})

	var mu sync.Mutex
	opens := 0
	deps.OpenService = func(context.Context) (*gmailapi.Service, error) {
		mu.Lock()
		defer mu.Unlock()
		opens++
		if opens == 1 {
			return nil, errors.New("no token stored yet")
		}
		return svc, nil
	}

	s := New(deps)
	if err := s.Tick(context.Background()); err != nil {
		t.Fatalf("first Tick() error = %v, want a silent skip", err)
	}
	if !containsLine(rec.warnLines(), "tick skipped (phase=credentials): open Gmail service") {
		t.Fatalf("warnings = %v, want the service-open warning with its cause code", rec.warnLines())
	}

	if err := s.Tick(context.Background()); err != nil {
		t.Fatalf("second Tick() error = %v, want nil once the service opens", err)
	}
	mu.Lock()
	got := opens
	mu.Unlock()
	if got != 2 {
		t.Fatalf("service opens = %d, want one per tick", got)
	}
	if records := readCSV(t, deps.DataDir); len(records) != 2 {
		t.Fatalf("transactions.csv has %d records, want header + 1 row: %v", len(records), records)
	}
}

// TestRunTicksOnIntervalUntilContextIsCancelled covers Run: it wraps Tick on a
// ticker and stops when the context ends.
func TestRunTicksOnIntervalUntilContextIsCancelled(t *testing.T) {
	deps, _ := newTestDeps(t)
	deps.Interval = 5 * time.Millisecond
	svc := newFakeService(t, func(w http.ResponseWriter, r *http.Request) {
		if isListRequest(r) {
			listPage(w, "m1")
			return
		}
		messageResponse(w, messageID(r), "Yape <notificaciones@yape.pe>", "Pago Yape",
			"Yapeaste S/ 120.00 a Maria Torres")
	})
	deps.OpenService = openService(svc)

	ticked := make(chan int64, 1)
	deps.OnVersion = func(version int64) {
		select {
		case ticked <- version:
		default:
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, deps) }()

	select {
	case <-ticked:
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatal("Run() ran no tick within the timeout")
	}
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Run() error = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run() did not stop after the context was cancelled")
	}
}
