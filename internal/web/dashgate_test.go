package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

// dashTestToken is the dashboard token of the gate tests.
const dashTestToken = "s3cret-dashboard-token"

// gatedMux returns the serve mux with the dashboard token set, so the page and
// the event stream sit behind the gate.
func gatedMux(t *testing.T, token string) http.Handler {
	t.Helper()
	dir := t.TempDir()
	writeTransactions(t, dir, testTransactions())
	return NewMux(
		Handler(Deps{DataDir: dir, DashToken: token}),
		IngestHandler(IngestDeps{DataDir: dir, Token: "secret"}),
		ConnectHandler(ConnectDeps{
			CredentialsPath: filepath.Join(dir, "credentials.json"),
			TokenPath:       filepath.Join(dir, "token.json"),
		}),
		token,
	)
}

// postToken submits the access-token form of the gate.
func postToken(t *testing.T, handler http.Handler, path, token string) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{dashTokenField: {token}}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

// sessionCookie returns the dashboard session cookie of a response.
func sessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == "dash_sid" {
			return cookie
		}
	}
	t.Fatalf("response %d has no dash_sid cookie: %v", rec.Code, rec.Header().Get("Set-Cookie"))
	return nil
}

// TestDashGateAsksForToken covers the closed gate: without a session the page
// and the event stream answer 401 with the access-token form and no cookie.
func TestDashGateAsksForToken(t *testing.T) {
	mux := gatedMux(t, dashTestToken)

	for _, path := range []string{"/", EventsPath} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s status = %d, want %d", path, rec.Code, http.StatusUnauthorized)
		}
		for _, want := range []string{`<form method="post"`, `name="token"`, DashEnvToken} {
			if !strings.Contains(rec.Body.String(), want) {
				t.Fatalf("GET %s body =\n%s\nwant it to contain %q", path, rec.Body.String(), want)
			}
		}
		if got := rec.Header().Get("Set-Cookie"); got != "" {
			t.Fatalf("GET %s Set-Cookie = %q, want none", path, got)
		}
	}
}

// TestDashGateRejectsWrongToken covers the refused token: 401 with the form
// again and no session cookie.
func TestDashGateRejectsWrongToken(t *testing.T) {
	mux := gatedMux(t, dashTestToken)

	rec := postToken(t, mux, "/", "wrong-token")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusUnauthorized)
	}
	if got := rec.Header().Get("Set-Cookie"); got != "" {
		t.Fatalf("Set-Cookie = %q, want none for a wrong token", got)
	}
	for _, want := range []string{`<form method="post"`, "Wrong token"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("body =\n%s\nwant it to contain %q", rec.Body.String(), want)
		}
	}
}

// TestDashGateAcceptsToken covers the accepted token: a redirect to the page
// and the signed HttpOnly session cookie.
func TestDashGateAcceptsToken(t *testing.T) {
	mux := gatedMux(t, dashTestToken)

	rec := postToken(t, mux, "/", dashTestToken)
	if rec.Code != http.StatusFound {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusFound, rec.Body.String())
	}
	if got := rec.Header().Get("Location"); got != "/" {
		t.Fatalf("Location = %q, want %q", got, "/")
	}

	cookie := sessionCookie(t, rec)
	if !cookie.HttpOnly {
		t.Fatalf("cookie %+v is not HttpOnly", cookie)
	}
	if cookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("SameSite = %v, want Lax", cookie.SameSite)
	}
	if cookie.MaxAge != int(dashCookieTTL.Seconds()) {
		t.Fatalf("MaxAge = %d, want %d (7 days)", cookie.MaxAge, int(dashCookieTTL.Seconds()))
	}
	if cookie.Secure {
		t.Fatalf("cookie %+v is Secure on a plain HTTP request", cookie)
	}
	if cookie.Value == "" || cookie.Value == dashTestToken {
		t.Fatalf("cookie value = %q, want a signed value that is not the token", cookie.Value)
	}
}

// TestDashGateSessionCookiePasses covers the whole flow: the cookie of an
// accepted token unlocks the page on the next request.
func TestDashGateSessionCookiePasses(t *testing.T) {
	mux := gatedMux(t, dashTestToken)
	cookie := sessionCookie(t, postToken(t, mux, "/", dashTestToken))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Abono de haberes") {
		t.Fatalf("body =\n%s\nwant the transactions page", rec.Body.String())
	}
}

// TestDashGateSessionCookieUnlocksEvents covers the gated event stream: a valid
// session reaches the SSE handler.
func TestDashGateSessionCookieUnlocksEvents(t *testing.T) {
	clearSignals(t)
	mux := gatedMux(t, dashTestToken)
	cookie := sessionCookie(t, postToken(t, mux, "/", dashTestToken))

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodGet, EventsPath, nil).WithContext(ctx)
	req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		defer close(done)
		mux.ServeHTTP(rec, req)
	}()
	cancel()
	<-done

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "event: version") {
		t.Fatalf("body = %q, want the event stream", rec.Body.String())
	}
}

// TestDashGateRejectsForgedCookie covers the signature: a cookie that was not
// signed with the configured token is refused like no cookie at all.
func TestDashGateRejectsForgedCookie(t *testing.T) {
	mux := gatedMux(t, dashTestToken)

	for name, value := range map[string]string{
		"another token": dashCookieValue("another-token"),
		"garbage":       "not-a-signature",
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.AddCookie(&http.Cookie{Name: "dash_sid", Value: value})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s status = %d, want %d", name, rec.Code, http.StatusUnauthorized)
		}
		if !strings.Contains(rec.Body.String(), `name="token"`) {
			t.Fatalf("%s body =\n%s\nwant the access-token form", name, rec.Body.String())
		}
	}
}

// TestDashGateCookieSecureOnlyOverHTTPS covers the Secure flag: it is set only
// when the request itself is TLS or an HTTPS proxy says so.
func TestDashGateCookieSecureOnlyOverHTTPS(t *testing.T) {
	mux := gatedMux(t, dashTestToken)

	plain := postToken(t, mux, "/", dashTestToken)
	if strings.Contains(plain.Header().Get("Set-Cookie"), "Secure") {
		t.Fatalf("Set-Cookie = %q, want no Secure over plain HTTP", plain.Header().Get("Set-Cookie"))
	}

	proxied := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(dashTokenField+"="+dashTestToken))
	proxied.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	proxied.Header.Set("X-Forwarded-Proto", "https")
	proxiedRec := httptest.NewRecorder()
	mux.ServeHTTP(proxiedRec, proxied)
	if !strings.Contains(proxiedRec.Header().Get("Set-Cookie"), "Secure") {
		t.Fatalf("Set-Cookie = %q, want Secure behind an HTTPS proxy", proxiedRec.Header().Get("Set-Cookie"))
	}

	direct := httptest.NewRequest(http.MethodPost, "https://finanzas.example.com/", strings.NewReader(dashTokenField+"="+dashTestToken))
	direct.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	directRec := httptest.NewRecorder()
	mux.ServeHTTP(directRec, direct)
	if !strings.Contains(directRec.Header().Get("Set-Cookie"), "Secure") {
		t.Fatalf("Set-Cookie = %q, want Secure on a TLS request", directRec.Header().Get("Set-Cookie"))
	}
}

// TestDashGateUnprotectedWithoutToken covers local development: an unset token
// leaves the page open and warns about it.
func TestDashGateUnprotectedWithoutToken(t *testing.T) {
	mux := gatedMux(t, "")

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	for _, want := range []string{"Abono de haberes", `class="warning"`, DashEnvToken} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("body =\n%s\nwant it to contain %q", rec.Body.String(), want)
		}
	}
}
