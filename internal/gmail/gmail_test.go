package gmail

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	gmailapi "google.golang.org/api/gmail/v1"
	"google.golang.org/api/option"

	"finance-agent/internal/store"
)

// body encodes s the way the Gmail API delivers message bodies.
func body(s string) *gmailapi.MessagePartBody {
	return &gmailapi.MessagePartBody{Data: base64.URLEncoding.EncodeToString([]byte(s))}
}

func TestParseBody(t *testing.T) {
	tests := []struct {
		name string
		msg  *gmailapi.Message
		want string
	}{
		{
			name: "nil message",
			msg:  nil,
			want: "",
		},
		{
			name: "plain text single part",
			msg: &gmailapi.Message{Payload: &gmailapi.MessagePart{
				MimeType: "text/plain",
				Body:     body("Pago Yape S/ 25.00"),
			}},
			want: "Pago Yape S/ 25.00",
		},
		{
			name: "base64url padded body",
			msg: &gmailapi.Message{Payload: &gmailapi.MessagePart{
				MimeType: "text/plain",
				Body:     body("Plin recibido"),
			}},
			want: "Plin recibido",
		},
		{
			name: "base64url body without padding",
			msg: &gmailapi.Message{Payload: &gmailapi.MessagePart{
				MimeType: "text/plain",
				Body: &gmailapi.MessagePartBody{
					Data: base64.RawURLEncoding.EncodeToString([]byte("Hola")),
				},
			}},
			want: "Hola",
		},
		{
			name: "multipart/mixed with text/plain and attachment",
			msg: &gmailapi.Message{Payload: &gmailapi.MessagePart{
				MimeType: "multipart/mixed",
				Parts: []*gmailapi.MessagePart{
					{
						MimeType: "text/plain; charset=UTF-8",
						Body:     body("Constancia de pago"),
					},
					{
						MimeType: "application/pdf",
						Filename: "constancia.pdf",
						Body:     &gmailapi.MessagePartBody{AttachmentId: "att-1"},
					},
				},
			}},
			want: "Constancia de pago",
		},
		{
			name: "multipart/alternative prefers text/plain over html",
			msg: &gmailapi.Message{Payload: &gmailapi.MessagePart{
				MimeType: "multipart/alternative",
				Parts: []*gmailapi.MessagePart{
					{
						MimeType: "text/html",
						Body:     body("<p>HTML version</p>"),
					},
					{
						MimeType: "text/plain",
						Body:     body("plain version"),
					},
				},
			}},
			want: "plain version",
		},
		{
			name: "html fallback strips tags and unescapes entities",
			msg: &gmailapi.Message{Payload: &gmailapi.MessagePart{
				MimeType: "text/html",
				Body:     body("<html><body><p>Pago &amp; Yape &lt;ok&gt;</p></body></html>"),
			}},
			want: "Pago & Yape <ok>",
		},
		{
			name: "nested html fallback strips tags",
			msg: &gmailapi.Message{Payload: &gmailapi.MessagePart{
				MimeType: "multipart/mixed",
				Parts: []*gmailapi.MessagePart{{
					MimeType: "multipart/alternative",
					Parts: []*gmailapi.MessagePart{{
						MimeType: "text/html",
						Body:     body("<div>Yape te envi&#243; S/&nbsp;10</div>"),
					}},
				}},
			}},
			want: "Yape te envi\u00f3 S/\u00a010",
		},
		{
			name: "no matching part",
			msg: &gmailapi.Message{Payload: &gmailapi.MessagePart{
				MimeType: "application/pdf",
				Body:     &gmailapi.MessagePartBody{AttachmentId: "att-1"},
			}},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ParseBody(tt.msg); got != tt.want {
				t.Errorf("ParseBody() = %q, want %q", got, tt.want)
			}
		})
	}
}

// gmailMessage builds the JSON body the API returns for users.messages.get with
// format=full.
func gmailMessage(id, payload string) string {
	return fmt.Sprintf(`{
		"id": %q,
		"threadId": "thread-%s",
		"payload": %s,
		"internalDate": "1136214245000"
	}`, id, id, payload)
}

func plainPayload(text string) string {
	return fmt.Sprintf(`{"mimeType": "text/plain", "headers": [
		{"name": "From", "value": "Yape <notificaciones@yape.pe>"},
		{"name": "Subject", "value": "Pago recibido"},
		{"name": "Date", "value": "Mon, 02 Jan 2006 15:04:05 -0700"}
	], "body": {"data": %q}}`, base64.URLEncoding.EncodeToString([]byte(text)))
}

// newGmailService returns a Gmail service whose requests are answered by
// handler, without any network access.
func newGmailService(t *testing.T, handler http.HandlerFunc) *gmailapi.Service {
	t.Helper()

	srv := httptest.NewServer(handler)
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

// newFakeGmail serves two list pages and one message per id without any
// network access, and records every request URL it received.
func newFakeGmail(t *testing.T) (*gmailapi.Service, *[]string) {
	t.Helper()

	var requests []string
	svc := newGmailService(t, func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.URL.String())

		if strings.HasSuffix(r.URL.Path, "/users/me/messages") {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("pageToken") == "" {
				fmt.Fprint(w, `{"messages": [{"id": "m1", "threadId": "t1"}, {"id": "m2", "threadId": "t2"}], "nextPageToken": "p2"}`)
				return
			}
			fmt.Fprint(w, `{"messages": [{"id": "m3", "threadId": "t3"}]}`)
			return
		}

		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		var payload string
		switch id {
		case "m1":
			payload = plainPayload("Pago Yape S/ 25.00")
		case "m2":
			payload = fmt.Sprintf(`{"mimeType": "text/html", "headers": [
				{"name": "From", "value": "BCP <notificaciones@viabcp.com>"},
				{"name": "Subject", "value": "Consumo con tu tarjeta"},
				{"name": "Date", "value": "Tue, 03 Jan 2006 10:00:00 -0500"}
			], "body": {"data": %q}}`,
				base64.URLEncoding.EncodeToString([]byte("<p>Consumo &amp; cargo</p>")))
		default:
			payload = plainPayload("third")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, gmailMessage(id, payload))
	})
	return svc, &requests
}

func TestFetchPaginatesAndBuildsMessages(t *testing.T) {
	svc, requests := newFakeGmail(t)
	since := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)

	messages, _, err := fetchWithRecordedSleeps(t, svc, since, FetchOptions{})
	if err != nil {
		t.Fatalf("Fetch() error = %v, want nil", err)
	}
	if len(messages) != 3 {
		t.Fatalf("Fetch() returned %d messages, want 3", len(messages))
	}

	// Both list pages carry the same AFTER query; the second page uses the token.
	var listURLs []*url.URL
	for _, raw := range *requests {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse recorded request %q: %v", raw, err)
		}
		if strings.HasSuffix(u.Path, "/users/me/messages") {
			listURLs = append(listURLs, u)
		}
	}
	if len(listURLs) != 2 {
		t.Fatalf("list requests = %d, want 2 (NextPageToken page)", len(listURLs))
	}
	wantQ := fmt.Sprintf("after:%d", since.Unix())
	for i, u := range listURLs {
		if got := u.Query().Get("q"); got != wantQ {
			t.Errorf("list request %d q = %q, want %q", i, got, wantQ)
		}
	}
	if got := listURLs[1].Query().Get("pageToken"); got != "p2" {
		t.Errorf("second page pageToken = %q, want %q", got, "p2")
	}

	wantDate := time.Date(2006, 1, 2, 15, 4, 5, 0, time.FixedZone("", -7*60*60))
	first := messages[0]
	if first.ID != "m1" || first.ThreadID != "thread-m1" {
		t.Errorf("first message ids = (%q, %q), want (%q, %q)", first.ID, first.ThreadID, "m1", "thread-m1")
	}
	if first.From != "Yape <notificaciones@yape.pe>" {
		t.Errorf("first From = %q, want %q", first.From, "Yape <notificaciones@yape.pe>")
	}
	if first.Subject != "Pago recibido" {
		t.Errorf("first Subject = %q, want %q", first.Subject, "Pago recibido")
	}
	if !first.Date.Equal(wantDate) {
		t.Errorf("first Date = %v, want %v", first.Date, wantDate)
	}
	if first.BodyText != "Pago Yape S/ 25.00" {
		t.Errorf("first BodyText = %q, want %q", first.BodyText, "Pago Yape S/ 25.00")
	}

	if got := messages[1].BodyText; got != "Consumo & cargo" {
		t.Errorf("second BodyText = %q, want %q", got, "Consumo & cargo")
	}
}

func TestFetchRespectsMaxResults(t *testing.T) {
	svc, requests := newFakeGmail(t)

	messages, _, err := fetchWithRecordedSleeps(t, svc, time.Now().AddDate(0, -2, 0), FetchOptions{MaxResults: 2})
	if err != nil {
		t.Fatalf("Fetch() error = %v, want nil", err)
	}
	if len(messages) != 2 {
		t.Fatalf("Fetch() returned %d messages, want 2 (maxResults)", len(messages))
	}
	if got, want := messages[0].ID, "m1"; got != want {
		t.Errorf("first message ID = %q, want %q", got, want)
	}

	for _, raw := range *requests {
		if strings.Contains(raw, "pageToken=") {
			t.Errorf("Fetch() requested another page despite maxResults: %s", raw)
		}
	}
}

// sleepRecorder records the durations handed to the injected sleep.
type sleepRecorder struct {
	durations []time.Duration
}

func (r *sleepRecorder) sleep(d time.Duration) {
	r.durations = append(r.durations, d)
}

// fetchWithRecordedSleeps runs FetchWithOptions with a recording sleep, so the
// test observes the pacing and backoff waits without waiting for them.
func fetchWithRecordedSleeps(t *testing.T, svc *gmailapi.Service, since time.Time, opts FetchOptions) ([]store.Message, []time.Duration, error) {
	t.Helper()

	rec := &sleepRecorder{}
	opts.Sleep = rec.sleep
	messages, err := FetchWithOptions(context.Background(), svc, since, opts)
	return messages, rec.durations, err
}

// gmailListPage writes a users.messages.list response carrying ids and no next
// page token.
func gmailListPage(w http.ResponseWriter, ids ...string) {
	refs := make([]string, 0, len(ids))
	for _, id := range ids {
		refs = append(refs, fmt.Sprintf(`{"id": %q, "threadId": "thread-%s"}`, id, id))
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"messages": [%s]}`, strings.Join(refs, ","))
}

// plainMessageResponse writes a users.messages.get response for id.
func plainMessageResponse(w http.ResponseWriter, id, text string) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, gmailMessage(id, plainPayload(text)))
}

// isListRequest reports whether r asks for the messages list rather than get.
func isListRequest(r *http.Request) bool {
	return strings.HasSuffix(r.URL.Path, "/users/me/messages")
}

// TestFetchPacesGets covers the quota pacing: every users.messages.get is
// followed by the pause, which defaults to defaultPause.
func TestFetchPacesGets(t *testing.T) {
	svc, requests := newFakeGmail(t)

	messages, sleeps, err := fetchWithRecordedSleeps(t, svc, time.Now().AddDate(0, -2, 0), FetchOptions{})
	if err != nil {
		t.Fatalf("FetchWithOptions() error = %v, want nil", err)
	}
	if len(messages) != 3 {
		t.Fatalf("FetchWithOptions() returned %d messages, want 3", len(messages))
	}

	var gets int
	for _, raw := range *requests {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse recorded request %q: %v", raw, err)
		}
		if !strings.HasSuffix(u.Path, "/users/me/messages") {
			gets++
		}
	}
	if gets != 3 {
		t.Fatalf("get requests = %d, want 3", gets)
	}
	if len(sleeps) != gets {
		t.Fatalf("sleep calls = %v, want one %v pause per get (%d)", sleeps, defaultPause, gets)
	}
	for i, d := range sleeps {
		if d != defaultPause {
			t.Errorf("sleep %d = %v, want the default pause %v", i, d, defaultPause)
		}
	}
}

// TestFetchUsesConfiguredPause covers the configurable pacing interval.
func TestFetchUsesConfiguredPause(t *testing.T) {
	svc, _ := newFakeGmail(t)
	const pause = 25 * time.Millisecond

	messages, sleeps, err := fetchWithRecordedSleeps(t, svc, time.Now(), FetchOptions{MaxResults: 1, Pause: pause})
	if err != nil {
		t.Fatalf("FetchWithOptions() error = %v, want nil", err)
	}
	if len(messages) != 1 {
		t.Fatalf("FetchWithOptions() returned %d messages, want 1", len(messages))
	}
	if len(sleeps) != 1 || sleeps[0] != pause {
		t.Fatalf("sleep calls = %v, want exactly [%v]", sleeps, pause)
	}
}

// TestFetchRetriesRateLimit covers the retry backoff: a rate-limit rejection is
// awaited and retried, and the message is still fetched.
func TestFetchRetriesRateLimit(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{
			name:   "403 rateLimitExceeded",
			status: http.StatusForbidden,
			body:   `{"error": {"code": 403, "message": "Quota exceeded for quota metric totalQueryCostPerMinutePerUser", "errors": [{"domain": "usageLimits", "reason": "rateLimitExceeded", "message": "Rate Limit Exceeded"}]}}`,
		},
		{
			name:   "429 too many requests",
			status: http.StatusTooManyRequests,
			body:   `{"error": {"code": 429, "message": "Too Many Requests"}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gets int
			svc := newGmailService(t, func(w http.ResponseWriter, r *http.Request) {
				if isListRequest(r) {
					gmailListPage(w, "m1")
					return
				}
				gets++
				if gets == 1 {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tt.status)
					fmt.Fprint(w, tt.body)
					return
				}
				plainMessageResponse(w, "m1", "Pago Yape S/ 25.00")
			})

			messages, sleeps, err := fetchWithRecordedSleeps(t, svc, time.Now(), FetchOptions{})
			if err != nil {
				t.Fatalf("FetchWithOptions() error = %v, want nil", err)
			}
			if gets != 2 {
				t.Fatalf("get requests = %d, want 2 (one retry)", gets)
			}
			if len(messages) != 1 || messages[0].ID != "m1" {
				t.Fatalf("FetchWithOptions() = %#v, want the retried message m1", messages)
			}
			want := []time.Duration{5 * time.Second, defaultPause}
			if len(sleeps) != len(want) || sleeps[0] != want[0] || sleeps[1] != want[1] {
				t.Fatalf("sleep calls = %v, want %v (backoff then pause)", sleeps, want)
			}
		})
	}
}

// TestFetchSkipsMessageWhenRateLimitPersists covers the exhausted backoff: the
// offending message is dropped with a warning and the rest of the page is still
// fetched.
func TestFetchSkipsMessageWhenRateLimitPersists(t *testing.T) {
	attempts := map[string]int{}
	svc := newGmailService(t, func(w http.ResponseWriter, r *http.Request) {
		if isListRequest(r) {
			gmailListPage(w, "m1", "m2", "m3")
			return
		}
		id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		attempts[id]++
		if id == "m2" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"error": {"code": 403, "message": "Rate Limit Exceeded", "errors": [{"reason": "rateLimitExceeded"}]}}`)
			return
		}
		plainMessageResponse(w, id, "message "+id)
	})

	var stats FetchStats
	var warnings []string
	messages, sleeps, err := fetchWithRecordedSleeps(t, svc, time.Now(), FetchOptions{
		Stats: &stats,
		Warnf: func(format string, args ...any) {
			warnings = append(warnings, fmt.Sprintf(format, args...))
		},
	})
	if err != nil {
		t.Fatalf("FetchWithOptions() error = %v, want nil (partial progress)", err)
	}

	var ids []string
	for _, msg := range messages {
		ids = append(ids, msg.ID)
	}
	if want := []string{"m1", "m3"}; strings.Join(ids, ",") != strings.Join(want, ",") {
		t.Fatalf("fetched ids = %v, want %v", ids, want)
	}
	if attempts["m2"] != 4 {
		t.Fatalf("get attempts on m2 = %d, want 4 (initial + 3 retries)", attempts["m2"])
	}
	if stats.Errors != 1 {
		t.Fatalf("stats.Errors = %d, want 1", stats.Errors)
	}
	if stats.Skipped != 0 {
		t.Fatalf("stats.Skipped = %d, want 0", stats.Skipped)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "m2") {
		t.Fatalf("warnings = %v, want one warning naming m2", warnings)
	}

	want := []time.Duration{defaultPause, 5 * time.Second, 10 * time.Second, 20 * time.Second, defaultPause}
	if len(sleeps) != len(want) {
		t.Fatalf("sleep calls = %v, want %v", sleeps, want)
	}
	for i := range want {
		if sleeps[i] != want[i] {
			t.Fatalf("sleep calls = %v, want %v", sleeps, want)
		}
	}
}

// TestFetchSkipsKnownIDs covers resume: messages already in the store are never
// fetched again.
func TestFetchSkipsKnownIDs(t *testing.T) {
	svc, requests := newFakeGmail(t)
	var stats FetchStats

	messages, sleeps, err := fetchWithRecordedSleeps(t, svc, time.Now(), FetchOptions{
		KnownIDs: map[string]bool{"m1": true, "m3": true},
		Stats:    &stats,
	})
	if err != nil {
		t.Fatalf("FetchWithOptions() error = %v, want nil", err)
	}
	if len(messages) != 1 || messages[0].ID != "m2" {
		t.Fatalf("FetchWithOptions() = %#v, want only m2", messages)
	}
	if stats.Skipped != 2 {
		t.Fatalf("stats.Skipped = %d, want 2", stats.Skipped)
	}
	if len(sleeps) != 1 {
		t.Fatalf("sleep calls = %v, want one pause for the single get", sleeps)
	}
	for _, raw := range *requests {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse recorded request %q: %v", raw, err)
		}
		for _, known := range []string{"m1", "m3"} {
			if strings.HasSuffix(u.Path, "/messages/"+known) {
				t.Errorf("known message %s was fetched again: %s", known, raw)
			}
		}
	}
}

// TestFetchAbortsOnNonRateLimitError covers the unchanged failure path: a
// non-rate-limit error still aborts the fetch without retries.
func TestFetchAbortsOnNonRateLimitError(t *testing.T) {
	svc := newGmailService(t, func(w http.ResponseWriter, r *http.Request) {
		if isListRequest(r) {
			gmailListPage(w, "m1", "m2")
			return
		}
		if strings.HasSuffix(r.URL.Path, "/messages/m1") {
			plainMessageResponse(w, "m1", "first")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error": {"code": 401, "message": "Invalid Credentials"}}`)
	})

	messages, sleeps, err := fetchWithRecordedSleeps(t, svc, time.Now(), FetchOptions{})
	if err == nil {
		t.Fatalf("FetchWithOptions() error = nil, want the unauthorized error")
	}
	if !strings.Contains(err.Error(), "m2") {
		t.Fatalf("error = %q, want it to name m2", err)
	}
	if messages != nil {
		t.Fatalf("FetchWithOptions() messages = %#v, want nil on a hard error", messages)
	}
	if len(sleeps) != 1 || sleeps[0] != defaultPause {
		t.Fatalf("sleep calls = %v, want only the pause after m1 (no backoff)", sleeps)
	}
}

// TestFetchKeepsDefaultSignatureAndPacing covers the original Fetch entry
// point: it still works and applies the default pause with a real sleep.
func TestFetchKeepsDefaultSignatureAndPacing(t *testing.T) {
	svc, _ := newFakeGmail(t)

	start := time.Now()
	messages, err := Fetch(context.Background(), svc, time.Now(), 1)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("Fetch() error = %v, want nil", err)
	}
	if len(messages) != 1 || messages[0].ID != "m1" {
		t.Fatalf("Fetch() = %#v, want only m1", messages)
	}
	if elapsed < defaultPause {
		t.Fatalf("Fetch() took %v, want at least the default pause %v", elapsed, defaultPause)
	}
}
