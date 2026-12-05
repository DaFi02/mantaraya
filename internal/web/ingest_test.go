package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"finance-agent/internal/store"
)

// ingestClock is the injectable time source of the ingest tests, so dedup TTL
// and rate-limit refill never depend on the wall clock.
type ingestClock struct{ now time.Time }

func (c *ingestClock) Now() time.Time          { return c.now }
func (c *ingestClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

func newIngestClock() *ingestClock {
	return &ingestClock{now: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)}
}

// postRaw sends one POST to the ingest path with an optional bearer token and
// returns the recorder.
func postRaw(t *testing.T, h http.Handler, bearer, remote, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, IngestPath, strings.NewReader(body))
	if remote != "" {
		req.RemoteAddr = remote
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// postNotification marshals payload and posts it from the default test IP.
func postNotification(t *testing.T, h http.Handler, bearer string, payload any) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return postRaw(t, h, bearer, "192.0.2.1:1234", string(body))
}

// ingestBody decodes a JSON response and checks its content type.
func ingestBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response %q: %v", rec.Body.String(), err)
	}
	return out
}

// storedNotifications reads the store of dir.
func storedNotifications(t *testing.T, dir string) []store.Message {
	t.Helper()
	messages, err := store.New(dir).LoadMessages()
	if err != nil {
		t.Fatalf("LoadMessages() error = %v", err)
	}
	return messages
}

// newNotification is one valid MacroDroid-style notification payload.
func newNotification(clock *ingestClock) map[string]any {
	return map[string]any{
		"app_package": "com.bcp.innovacxion.yapeapp",
		"title":       "Yape: pagaste S/ 25.00",
		"text":        "Pagaste S/ 25.00 a Juan Perez.",
		"posted_at":   clock.Now().UnixMilli(),
	}
}

func TestIngestAuth(t *testing.T) {
	t.Run("disabled without token", func(t *testing.T) {
		dir := t.TempDir()
		clock := newIngestClock()
		h := IngestHandler(IngestDeps{DataDir: dir, Token: "", Now: clock.Now})

		rec := postNotification(t, h, "anything", newNotification(clock))
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
		}
		body := ingestBody(t, rec)
		if body["ok"] != false {
			t.Fatalf("ok = %v, want false", body["ok"])
		}
		if got := body["error"]; got != "ingest disabled: FINANCE_AGENT_INGEST_TOKEN not set" {
			t.Fatalf("error = %v, want the fail-closed message", got)
		}
		if messages := storedNotifications(t, dir); len(messages) != 0 {
			t.Fatalf("store has %d messages, want none while ingestion is disabled", len(messages))
		}
	})

	for _, tc := range []struct {
		name   string
		bearer string
	}{
		{name: "missing header", bearer: ""},
		{name: "wrong token", bearer: "wrong"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			clock := newIngestClock()
			h := IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now})

			rec := postNotification(t, h, tc.bearer, newNotification(clock))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
			}
			body := ingestBody(t, rec)
			if body["ok"] != false || body["error"] == "" {
				t.Fatalf("body = %v, want ok:false with an error", body)
			}
			if messages := storedNotifications(t, dir); len(messages) != 0 {
				t.Fatalf("store has %d messages, want none for an unauthorized request", len(messages))
			}
		})
	}

	t.Run("valid token", func(t *testing.T) {
		dir := t.TempDir()
		clock := newIngestClock()
		h := IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now})

		rec := postNotification(t, h, "secret", newNotification(clock))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
		}
		body := ingestBody(t, rec)
		if body["ok"] != true || body["dup"] != false {
			t.Fatalf("body = %v, want ok:true and dup:false", body)
		}
		if messages := storedNotifications(t, dir); len(messages) != 1 {
			t.Fatalf("store has %d messages, want 1", len(messages))
		}
	})
}

func TestIngestDedup(t *testing.T) {
	t.Run("same event id", func(t *testing.T) {
		dir := t.TempDir()
		clock := newIngestClock()
		h := IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now})
		payload := newNotification(clock)
		payload["event_id"] = "evt-1"

		first := postNotification(t, h, "secret", payload)
		if first.Code != http.StatusOK {
			t.Fatalf("first status = %d, want %d", first.Code, http.StatusOK)
		}
		if body := ingestBody(t, first); body["dup"] != false {
			t.Fatalf("first dup = %v, want false", body["dup"])
		}

		second := postNotification(t, h, "secret", payload)
		if second.Code != http.StatusOK {
			t.Fatalf("second status = %d, want %d", second.Code, http.StatusOK)
		}
		body := ingestBody(t, second)
		if body["ok"] != true || body["dup"] != true {
			t.Fatalf("second body = %v, want ok:true and dup:true", body)
		}

		if messages := storedNotifications(t, dir); len(messages) != 1 {
			t.Fatalf("store has %d messages, want exactly 1 for a duplicate", len(messages))
		}
	})

	t.Run("derived key inside the same minute", func(t *testing.T) {
		dir := t.TempDir()
		clock := newIngestClock()
		h := IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now})

		first := newNotification(clock)
		first["posted_at"] = clock.Now().UnixMilli()
		if rec := postNotification(t, h, "secret", first); rec.Code != http.StatusOK {
			t.Fatalf("first status = %d, want %d", rec.Code, http.StatusOK)
		}

		// Same app/title/text and the same minute bucket: the derived event key
		// is identical even though posted_at moved a few seconds.
		second := newNotification(clock)
		second["posted_at"] = clock.Now().Add(30 * time.Second).UnixMilli()
		rec := postNotification(t, h, "secret", second)
		if rec.Code != http.StatusOK {
			t.Fatalf("second status = %d, want %d", rec.Code, http.StatusOK)
		}
		if body := ingestBody(t, rec); body["dup"] != true {
			t.Fatalf("second dup = %v, want true for the derived key", body["dup"])
		}
		if messages := storedNotifications(t, dir); len(messages) != 1 {
			t.Fatalf("store has %d messages, want 1", len(messages))
		}
	})

	t.Run("dedup entry expires after one hour", func(t *testing.T) {
		dir := t.TempDir()
		clock := newIngestClock()
		h := IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now})
		payload := newNotification(clock)
		payload["event_id"] = "evt-ttl"

		if rec := postNotification(t, h, "secret", payload); rec.Code != http.StatusOK {
			t.Fatalf("first status = %d, want %d", rec.Code, http.StatusOK)
		}

		clock.Advance(61 * time.Minute)
		payload["posted_at"] = clock.Now().UnixMilli()
		rec := postNotification(t, h, "secret", payload)
		if rec.Code != http.StatusOK {
			t.Fatalf("expired status = %d, want %d", rec.Code, http.StatusOK)
		}
		if body := ingestBody(t, rec); body["dup"] != false {
			t.Fatalf("expired dup = %v, want false after the 1h window", body["dup"])
		}
	})
}

func TestIngestTimestampDrift(t *testing.T) {
	for _, tc := range []struct {
		name       string
		offset     time.Duration
		wantStatus int
	}{
		{name: "too old", offset: -11 * time.Minute, wantStatus: http.StatusBadRequest},
		{name: "too new", offset: 11 * time.Minute, wantStatus: http.StatusBadRequest},
		{name: "ten minutes is the boundary", offset: -10 * time.Minute, wantStatus: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			clock := newIngestClock()
			h := IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now})
			payload := newNotification(clock)
			payload["posted_at"] = clock.Now().Add(tc.offset).UnixMilli()

			rec := postNotification(t, h, "secret", payload)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			body := ingestBody(t, rec)
			if tc.wantStatus != http.StatusOK {
				if body["ok"] != false {
					t.Fatalf("ok = %v, want false", body["ok"])
				}
				if message, _ := body["error"].(string); !strings.Contains(message, "posted_at") {
					t.Fatalf("error = %v, want it to name posted_at", body["error"])
				}
				if messages := storedNotifications(t, dir); len(messages) != 0 {
					t.Fatalf("store has %d messages, want none for a rejected timestamp", len(messages))
				}
			}
		})
	}
}

func TestIngestSizeCaps(t *testing.T) {
	t.Run("body over 32KB", func(t *testing.T) {
		dir := t.TempDir()
		clock := newIngestClock()
		h := IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now})
		body := `{"app_package":"p","title":"t","text":"` + strings.Repeat("x", 33*1024) + `"}`

		rec := postRaw(t, h, "secret", "192.0.2.1:1234", body)
		if rec.Code != http.StatusRequestEntityTooLarge && rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 413 or 400", rec.Code)
		}
		resp := ingestBody(t, rec)
		if resp["ok"] != false || resp["error"] == "" {
			t.Fatalf("body = %v, want ok:false with an error", resp)
		}
		if messages := storedNotifications(t, dir); len(messages) != 0 {
			t.Fatalf("store has %d messages, want none for an oversized body", len(messages))
		}
	})

	t.Run("title truncated on a rune boundary", func(t *testing.T) {
		dir := t.TempDir()
		clock := newIngestClock()
		h := IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now})
		title := strings.Repeat("é", 5000) // 10 KB of two-byte runes
		payload := newNotification(clock)
		payload["title"] = title

		rec := postNotification(t, h, "secret", payload)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
		}
		messages := storedNotifications(t, dir)
		if len(messages) != 1 {
			t.Fatalf("store has %d messages, want 1", len(messages))
		}
		subject := messages[0].Subject
		if len(subject) > maxIngestFieldBytes {
			t.Fatalf("subject has %d bytes, want at most %d", len(subject), maxIngestFieldBytes)
		}
		if !utf8.ValidString(subject) {
			t.Fatal("subject is not valid UTF-8 after truncation")
		}
		if subject == "" || !strings.HasPrefix(title, subject) {
			t.Fatalf("subject = %q, want a non-empty prefix of the title", subject)
		}
	})

	t.Run("text truncated", func(t *testing.T) {
		dir := t.TempDir()
		clock := newIngestClock()
		h := IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now})
		payload := newNotification(clock)
		payload["text"] = strings.Repeat("a", 9000)

		rec := postNotification(t, h, "secret", payload)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
		}
		messages := storedNotifications(t, dir)
		if len(messages) != 1 {
			t.Fatalf("store has %d messages, want 1", len(messages))
		}
		if len(messages[0].BodyText) > maxIngestFieldBytes {
			t.Fatalf("body has %d bytes, want at most %d", len(messages[0].BodyText), maxIngestFieldBytes)
		}
	})
}

func TestIngestBadJSON(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "truncated", body: `{"app_package":`},
		{name: "wrong posted_at type", body: `{"app_package":"p","posted_at":"soon"}`},
		{name: "wrong app_package type", body: `{"app_package":123}`},
		{name: "top-level array", body: `[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			clock := newIngestClock()
			h := IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now})

			rec := postRaw(t, h, "secret", "192.0.2.1:1234", tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
			}
			body := ingestBody(t, rec)
			if body["ok"] != false || body["error"] == "" {
				t.Fatalf("body = %v, want ok:false with an error", body)
			}
			if messages := storedNotifications(t, dir); len(messages) != 0 {
				t.Fatalf("store has %d messages, want none for bad JSON", len(messages))
			}
		})
	}

	t.Run("unknown fields are ignored", func(t *testing.T) {
		dir := t.TempDir()
		clock := newIngestClock()
		h := IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now})
		payload := newNotification(clock)
		payload["extra"] = map[string]any{"nested": true}
		payload["future_field"] = "ignored"

		rec := postNotification(t, h, "secret", payload)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
		}
		if messages := storedNotifications(t, dir); len(messages) != 1 {
			t.Fatalf("store has %d messages, want 1", len(messages))
		}
	})
}

func TestIngestStoreReceipt(t *testing.T) {
	dir := t.TempDir()
	existing := store.Message{
		ID:       "existing-1",
		ThreadID: "existing-1",
		From:     "notificaciones@yape.pe",
		Subject:  "already stored",
		Date:     time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
		BodyText: "kept",
	}
	if err := store.New(dir).SaveMessages([]store.Message{existing}); err != nil {
		t.Fatalf("SaveMessages() error = %v", err)
	}

	clock := newIngestClock()
	h := IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now})
	// posted_at omitted: the server defaults it to its own clock.
	payload := map[string]any{
		"app_package": "com.bcp.innovacxion.yapeapp",
		"title":       "Yape: pagaste S/ 25.00",
		"text":        "Pagaste S/ 25.00 a Juan Perez.",
	}
	rec := postNotification(t, h, "secret", payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	if body := ingestBody(t, rec); body["ok"] != true || body["dup"] != false {
		t.Fatalf("body = %v, want ok:true and dup:false", body)
	}

	messages := storedNotifications(t, dir)
	if len(messages) != 2 {
		t.Fatalf("store has %d messages, want the existing one plus the notification", len(messages))
	}

	var got *store.Message
	for i := range messages {
		if messages[i].ID != existing.ID {
			got = &messages[i]
		}
	}
	if got == nil {
		t.Fatal("the notification was not appended to the store")
	}
	if !strings.HasPrefix(got.ID, "notif-") || len(got.ID) != len("notif-")+16 {
		t.Fatalf("id = %q, want notif- plus a 16-char event key prefix", got.ID)
	}
	if got.From != "android:com.bcp.innovacxion.yapeapp" {
		t.Fatalf("from = %q, want the android package sender", got.From)
	}
	if got.Subject != "Yape: pagaste S/ 25.00" {
		t.Fatalf("subject = %q, want the notification title", got.Subject)
	}
	if got.BodyText != "Pagaste S/ 25.00 a Juan Perez." {
		t.Fatalf("body = %q, want the notification text", got.BodyText)
	}
	if !got.Date.Equal(clock.Now()) {
		t.Fatalf("date = %v, want the server clock %v", got.Date, clock.Now())
	}
}

func TestIngestRateLimit(t *testing.T) {
	dir := t.TempDir()
	clock := newIngestClock()
	h := IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now, RateLimit: 2})

	for i := 0; i < 2; i++ {
		payload := newNotification(clock)
		payload["event_id"] = "evt-" + string(rune('a'+i))
		payload["posted_at"] = clock.Now().UnixMilli()
		if rec := postNotification(t, h, "secret", payload); rec.Code != http.StatusOK {
			t.Fatalf("request %d status = %d, want %d (body %q)", i+1, rec.Code, http.StatusOK, rec.Body.String())
		}
	}

	third := newNotification(clock)
	third["event_id"] = "evt-c"
	rec := postNotification(t, h, "secret", third)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("burst status = %d, want %d", rec.Code, http.StatusTooManyRequests)
	}
	if body := ingestBody(t, rec); body["ok"] != false || body["error"] == "" {
		t.Fatalf("body = %v, want ok:false with an error", body)
	}
	if messages := storedNotifications(t, dir); len(messages) != 2 {
		t.Fatalf("store has %d messages, want only the 2 accepted ones", len(messages))
	}

	// The bucket is per IP: another client still gets through.
	other := newNotification(clock)
	other["event_id"] = "evt-other"
	rec = postRaw(t, h, "secret", "198.51.100.7:9999", mustMarshal(t, other))
	if rec.Code != http.StatusOK {
		t.Fatalf("other IP status = %d, want %d", rec.Code, http.StatusOK)
	}

	// A full window refills the bucket of the first IP.
	clock.Advance(time.Minute)
	refilled := newNotification(clock)
	refilled["event_id"] = "evt-refilled"
	refilled["posted_at"] = clock.Now().UnixMilli()
	if rec := postNotification(t, h, "secret", refilled); rec.Code != http.StatusOK {
		t.Fatalf("refilled status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
}

// mustMarshal marshals v or fails the test.
func mustMarshal(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	return string(data)
}

// TestNewMuxServesPageAndIngest covers the combined server: the web view and
// the notification webhook answer on the same handler and share the data dir.
func TestNewMuxServesPageAndIngest(t *testing.T) {
	dir := t.TempDir()
	writeTransactions(t, dir, testTransactions())
	clock := newIngestClock()
	mux := NewMux(
		Handler(Deps{DataDir: dir}),
		IngestHandler(IngestDeps{DataDir: dir, Token: "secret", Now: clock.Now}),
		ConnectHandler(ConnectDeps{
			CredentialsPath: filepath.Join(dir, "credentials.json"),
			TokenPath:       filepath.Join(dir, "token.json"),
		}),
		"",
	)

	page := httptest.NewRecorder()
	mux.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("page status = %d, want %d", page.Code, http.StatusOK)
	}
	if !strings.Contains(page.Body.String(), "Abono de haberes") {
		t.Fatalf("page body =\n%s\nwant the transactions page", page.Body.String())
	}

	rec := postNotification(t, mux, "secret", newNotification(clock))
	if rec.Code != http.StatusOK {
		t.Fatalf("ingest status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	if messages := storedNotifications(t, dir); len(messages) != 1 {
		t.Fatalf("store has %d messages, want 1 from the webhook", len(messages))
	}
}
