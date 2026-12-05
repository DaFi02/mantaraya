package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// headerMux returns the serve mux with an unprotected dashboard, so the headers
// of the page, the webhook and the connect routes can be read in one place.
func headerMux(t *testing.T) http.Handler {
	t.Helper()
	dir := t.TempDir()
	writeTransactions(t, dir, testTransactions())
	return NewMux(
		Handler(Deps{DataDir: dir}),
		IngestHandler(IngestDeps{DataDir: dir, Token: "secret"}),
		ConnectHandler(ConnectDeps{
			CredentialsPath: filepath.Join(dir, "credentials.json"),
			TokenPath:       filepath.Join(dir, "token.json"),
		}),
		"",
	)
}

// cspNonce returns the nonce of a Content-Security-Policy header.
func cspNonce(t *testing.T, csp string) string {
	t.Helper()
	const marker = "'nonce-"
	i := strings.Index(csp, marker)
	if i < 0 {
		t.Fatalf("CSP %q has no nonce", csp)
	}
	rest := csp[i+len(marker):]
	end := strings.IndexByte(rest, '\'')
	if end < 0 {
		t.Fatalf("CSP %q has an unterminated nonce", csp)
	}
	return rest[:end]
}

// serveWithCancel runs one request of handler and returns its recorder. The
// request context is cancelled right away, so the event stream ends instead of
// waiting for the next data change.
func serveWithCancel(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(method, path, strings.NewReader(body)).WithContext(ctx)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		handler.ServeHTTP(rec, req)
	}()
	cancel()
	<-done
	return rec
}

// TestSecurityHeadersOnEveryRoute covers the hardening headers: the page, the
// event stream, the webhook and the connect routes all answer with the CSP,
// nosniff and frame denial.
func TestSecurityHeadersOnEveryRoute(t *testing.T) {
	mux := headerMux(t)

	cases := []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{name: "page", method: http.MethodGet, path: "/"},
		{name: "events", method: http.MethodGet, path: EventsPath},
		{name: "ingest", method: http.MethodPost, path: IngestPath, body: "{}"},
		{name: "connect", method: http.MethodGet, path: ConnectPath},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveWithCancel(mux, tc.method, tc.path, tc.body)

			csp := rec.Header().Get("Content-Security-Policy")
			for _, want := range []string{"default-src 'none'", "style-src 'unsafe-inline'", "script-src 'nonce-", "connect-src 'self'"} {
				if !strings.Contains(csp, want) {
					t.Fatalf("CSP = %q, want it to contain %q", csp, want)
				}
			}
			if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Fatalf("X-Content-Type-Options = %q, want %q", got, "nosniff")
			}
			if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
				t.Fatalf("X-Frame-Options = %q, want %q", got, "DENY")
			}
		})
	}
}

// TestPageScriptCarriesRequestNonce covers the nonce flow: the nonce of the CSP
// header is the one the inline script tag carries, and every response gets a
// fresh one.
func TestPageScriptCarriesRequestNonce(t *testing.T) {
	mux := headerMux(t)

	first := serveWithCancel(mux, http.MethodGet, "/", "")
	nonce := cspNonce(t, first.Header().Get("Content-Security-Policy"))
	if nonce == "" {
		t.Fatal("CSP nonce is empty")
	}
	if !strings.Contains(first.Body.String(), `<script nonce="`+nonce+`">`) {
		t.Fatalf("body =\n%s\nwant the inline script to carry the nonce %q", first.Body.String(), nonce)
	}

	second := serveWithCancel(mux, http.MethodGet, "/", "")
	if other := cspNonce(t, second.Header().Get("Content-Security-Policy")); other == nonce {
		t.Fatalf("second response reused the nonce %q, want a fresh one", nonce)
	}
}
