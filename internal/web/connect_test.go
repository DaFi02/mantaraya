package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	"finance-agent/internal/gmail"
)

// connectCredentials is a flat pre-authorized credentials file with a secret
// that is easy to look for in a response body.
const connectCredentials = `{"client_id": "id", "client_secret": "shh-connect-secret", "refresh_token": "rt"}`

// connectFixture is the connect handler over a fresh temporary volume holding
// credentials.json, with the token path of that volume.
type connectFixture struct {
	handler         http.Handler
	credentialsPath string
	tokenPath       string
}

// newConnectFixture builds the handler with token as the bearer the connect page
// requires, like a deployment that sets the ingest token; "" is local
// development.
func newConnectFixture(t *testing.T, token string) *connectFixture {
	t.Helper()
	dir := t.TempDir()
	credentialsPath := filepath.Join(dir, "credentials.json")
	if err := os.WriteFile(credentialsPath, []byte(connectCredentials), 0o600); err != nil {
		t.Fatalf("write credentials: %v", err)
	}
	tokenPath := filepath.Join(dir, "token.json")
	return &connectFixture{
		handler: ConnectHandler(ConnectDeps{
			CredentialsPath: credentialsPath,
			TokenPath:       tokenPath,
			Token:           token,
		}),
		credentialsPath: credentialsPath,
		tokenPath:       tokenPath,
	}
}

// startConsentSession seeds a pending connect state the way the consent page
// does, through gmail.ConnectURL, and returns the state Google echoes back on
// the callback.
func (f *connectFixture) startConsentSession(t *testing.T) string {
	t.Helper()
	link, err := gmail.ConnectURL(
		httptest.NewRequest(http.MethodGet, "https://finanzas.example.com"+ConnectPath, nil), f.credentialsPath)
	if err != nil {
		t.Fatalf("start consent session: %v", err)
	}
	u, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse consent URL: %v", err)
	}
	state := u.Query().Get("state")
	if state == "" {
		t.Fatalf("consent URL %q carries no state parameter", link)
	}
	return state
}

// newConnectHandler builds the connect handler over a fresh temporary volume
// holding credentials.json, and returns it with the token path of that volume.
func newConnectHandler(t *testing.T) (http.Handler, string) {
	t.Helper()
	f := newConnectFixture(t, "")
	return f.handler, f.tokenPath
}

// writeStoredToken stores a token the connect page reads as the current grant.
func writeStoredToken(t *testing.T, tokenPath, refreshToken string) {
	t.Helper()
	tok := (&oauth2.Token{AccessToken: "at", RefreshToken: refreshToken}).
		WithExtra(map[string]any{"scope": gmail.Scope})
	if err := gmail.Persist(tok, tokenPath); err != nil {
		t.Fatalf("Persist() error = %v", err)
	}
}

// connectToken is the deployment's bearer token, like IngestEnvToken.
const connectToken = "connect-bearer-token"

// TestConnectPageRequiresBearerToken covers the auth of the connect page: a
// missing or wrong token and a query-string token answer an HTML 401 and store
// nothing, while the bearer shows the consent link.
func TestConnectPageRequiresBearerToken(t *testing.T) {
	for _, tc := range []struct {
		name, path, token, want string
		status                  int
	}{
		{"missing token", ConnectPath, "", "Unauthorized", http.StatusUnauthorized},
		{"wrong token", ConnectPath, "wrong-token", "Unauthorized", http.StatusUnauthorized},
		{"query token", ConnectPath + "?token=" + connectToken, "", "Unauthorized", http.StatusUnauthorized},
		{"page with bearer", ConnectPath, connectToken, "accounts.google.com/o/oauth2/auth", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newConnectFixture(t, connectToken)
			req := httptest.NewRequest(http.MethodGet, "https://finanzas.example.com"+tc.path, nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)
			if body := rec.Body.String(); rec.Code != tc.status || !strings.Contains(body, tc.want) {
				t.Fatalf("status = %d body =\n%s\nwant %d with %q", rec.Code, body, tc.status, tc.want)
			}
			if _, err := os.Stat(f.tokenPath); err == nil {
				t.Fatal("grant stored for a request that must not store one")
			}
		})
	}
}

// TestConnectCallbackNeedsNoBearerToken covers the deployed flow end to end:
// Google's browser redirect carries no Authorization header, so the callback is
// gated on the state of a consent session the bearer-gated page started. The
// first callback stores the grant without any bearer; a replay of the same state
// never reaches the exchange again.
func TestConnectCallbackNeedsNoBearerToken(t *testing.T) {
	f := newConnectFixture(t, connectToken)
	state := f.startConsentSession(t)

	exchanges := 0
	ExchangeFunc = func(context.Context, *http.Request, string) (*oauth2.Token, error) {
		exchanges++
		return (&oauth2.Token{AccessToken: "new-at", RefreshToken: "new-refresh"}).
			WithExtra(map[string]any{"scope": gmail.Scope}), nil
	}
	t.Cleanup(func() { ExchangeFunc = gmail.Exchange })

	callback := ConnectCallbackPath + "?state=" + url.QueryEscape(state) + "&code=code"
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://finanzas.example.com"+callback, nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	for _, want := range []string{"Gmail connected", `href="/"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("body =\n%s\nwant it to contain %q", rec.Body.String(), want)
		}
	}
	if got := storedRefreshToken(t, f.tokenPath); got != "new-refresh" {
		t.Fatalf("stored refresh token = %q, want %q", got, "new-refresh")
	}

	replay := httptest.NewRecorder()
	f.handler.ServeHTTP(replay, httptest.NewRequest(http.MethodGet, "https://finanzas.example.com"+callback, nil))

	if replay.Code != http.StatusUnauthorized {
		t.Fatalf("replay status = %d, want %d (body %q)", replay.Code, http.StatusUnauthorized, replay.Body.String())
	}
	body := replay.Body.String()
	for _, want := range []string{"invalid or expired", `href="/connect"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("replay body =\n%s\nwant it to contain %q", body, want)
		}
	}
	if exchanges != 1 {
		t.Fatalf("exchanges = %d, want the replayed callback to stop at the state gate", exchanges)
	}
	if got := storedRefreshToken(t, f.tokenPath); got != "new-refresh" {
		t.Fatalf("stored refresh token = %q, want the accepted grant untouched", got)
	}
}

// TestConnectPageOffersConsentLink covers the page a user without a token
// gets: the Google consent link, the exact redirect URI to register and the
// explanation, without any secret of the credentials file.
func TestConnectPageOffersConsentLink(t *testing.T) {
	handler, _ := newConnectHandler(t)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://finanzas.example.com/connect", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/html") {
		t.Fatalf("Content-Type = %q, want text/html", got)
	}

	body := rec.Body.String()
	for _, want := range []string{
		"accounts.google.com/o/oauth2/auth",
		"https://finanzas.example.com/connect/callback",
		"gmail.readonly",
		"Authorized redirect URIs",
		// Without the token the page stays usable for local development and
		// warns that it is unprotected.
		"Unprotected", IngestEnvToken,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("body =\n%s\nwant it to contain %q", body, want)
		}
	}
	for _, secret := range []string{"shh-connect-secret", "client_secret"} {
		if strings.Contains(body, secret) {
			t.Fatalf("body echoes %q: %s", secret, body)
		}
	}
}

// TestConnectPageAlreadyConnected covers the second visit: a stored token with
// a refresh token makes the page report the connection and offer the
// reconnect link instead of a new consent link.
func TestConnectPageAlreadyConnected(t *testing.T) {
	handler, tokenPath := newConnectHandler(t)
	writeStoredToken(t, tokenPath, "stored-refresh")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://finanzas.example.com/connect", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"already connected", ConnectPath + "?reconnect=1"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body =\n%s\nwant it to contain %q", body, want)
		}
	}
	if strings.Contains(body, "accounts.google.com/o/oauth2/auth") {
		t.Fatalf("connected page still offers a consent link: %s", body)
	}
}

// TestConnectPageReconnectRegeneratesAuthorization covers the reconnect link:
// it starts a fresh consent request even though a token is already stored.
func TestConnectPageReconnectRegeneratesAuthorization(t *testing.T) {
	handler, tokenPath := newConnectHandler(t)
	writeStoredToken(t, tokenPath, "stored-refresh")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://finanzas.example.com/connect?reconnect=1", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "accounts.google.com/o/oauth2/auth") {
		t.Fatalf("body =\n%s\nwant a consent link for the reconnect", body)
	}
	if strings.Contains(body, "already connected") {
		t.Fatalf("reconnect page still reports the stored token: %s", body)
	}
	if got := storedRefreshToken(t, tokenPath); got != "stored-refresh" {
		t.Fatalf("stored refresh token = %q, want the existing one untouched", got)
	}
}

// storedRefreshToken reads the refresh token of a stored token file.
func storedRefreshToken(t *testing.T, tokenPath string) string {
	t.Helper()
	data, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	var stored struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatalf("decode token: %v", err)
	}
	return stored.RefreshToken
}

// TestConnectCallbackRejectsBadState covers the state gate of the callback: a
// state that was never issued, and a callback without one, answer 401 with the
// session page and store nothing, bearer token configured or not.
func TestConnectCallbackRejectsBadState(t *testing.T) {
	for _, tc := range []struct{ name, query string }{
		{"forged state", ConnectCallbackPath + "?state=forged&code=code"},
		{"forged state with the bearer in the query", ConnectCallbackPath + "?state=forged&code=code&token=" + connectToken},
		{"no state", ConnectCallbackPath + "?code=code"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newConnectFixture(t, connectToken)

			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "https://finanzas.example.com"+tc.query, nil))

			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusUnauthorized, rec.Body.String())
			}
			body := rec.Body.String()
			for _, want := range []string{"invalid or expired", `href="/connect"`} {
				if !strings.Contains(body, want) {
					t.Fatalf("body =\n%s\nwant it to contain %q", body, want)
				}
			}
			if _, err := os.Stat(f.tokenPath); !os.IsNotExist(err) {
				t.Fatalf("token file written for a rejected callback: %v", err)
			}
		})
	}
}

// TestConnectCallbackReportsRedirectURIMismatch covers the missing redirect
// URI registration: the callback of a valid session that Google answered with
// an error still reports Google's code and repeats the exact URI to add in the
// Cloud Console.
func TestConnectCallbackReportsRedirectURIMismatch(t *testing.T) {
	f := newConnectFixture(t, connectToken)
	state := f.startConsentSession(t)

	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"https://finanzas.example.com/connect/callback?error=redirect_uri_mismatch&error_description=Bad+Request&state="+url.QueryEscape(state), nil))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusBadRequest, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"redirect_uri_mismatch",
		"https://finanzas.example.com/connect/callback",
		"Authorized redirect URIs",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("body =\n%s\nwant it to contain %q", body, want)
		}
	}
	if _, err := os.Stat(f.tokenPath); !os.IsNotExist(err) {
		t.Fatalf("token file written for a failed callback: %v", err)
	}
}

// TestConnectCallbackStoresToken covers the happy path with the code exchange
// stubbed, so no test reaches the network: the token is stored at the
// configured path and the page links back to the dashboard.
func TestConnectCallbackStoresToken(t *testing.T) {
	f := newConnectFixture(t, "")
	state := f.startConsentSession(t)

	ExchangeFunc = func(context.Context, *http.Request, string) (*oauth2.Token, error) {
		return (&oauth2.Token{AccessToken: "new-at", RefreshToken: "new-refresh"}).
			WithExtra(map[string]any{"scope": gmail.Scope}), nil
	}
	t.Cleanup(func() { ExchangeFunc = gmail.Exchange })

	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"https://finanzas.example.com/connect/callback?state="+url.QueryEscape(state)+"&code=code", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"Gmail connected", `href="/"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("body =\n%s\nwant it to contain %q", body, want)
		}
	}

	info, err := os.Stat(f.tokenPath)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("token mode = %o, want 600", perm)
	}
	if got := storedRefreshToken(t, f.tokenPath); got != "new-refresh" {
		t.Fatalf("stored refresh token = %q, want %q", got, "new-refresh")
	}
}

// TestConnectCallbackReportsExchangeFailure covers a failed exchange behind a
// valid callback: the page answers 400 with the reason and stores nothing.
func TestConnectCallbackReportsExchangeFailure(t *testing.T) {
	f := newConnectFixture(t, "")
	state := f.startConsentSession(t)

	ExchangeFunc = func(context.Context, *http.Request, string) (*oauth2.Token, error) {
		return nil, errors.New("gmail: exchange authorization code: invalid_grant")
	}
	t.Cleanup(func() { ExchangeFunc = gmail.Exchange })

	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"https://finanzas.example.com/connect/callback?state="+url.QueryEscape(state)+"&code=code", nil))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusBadRequest, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "invalid_grant") {
		t.Fatalf("body =\n%s\nwant the exchange failure", rec.Body.String())
	}
	if _, err := os.Stat(f.tokenPath); !os.IsNotExist(err) {
		t.Fatalf("token file written for a failed exchange: %v", err)
	}
}

// TestNewMuxServesConnectRoutes covers the wiring: the mux of serve answers
// both connect routes next to the page.
func TestNewMuxServesConnectRoutes(t *testing.T) {
	dir := t.TempDir()
	credentialsPath := filepath.Join(dir, "credentials.json")
	if err := os.WriteFile(credentialsPath, []byte(connectCredentials), 0o600); err != nil {
		t.Fatalf("write credentials: %v", err)
	}
	mux := NewMux(
		Handler(Deps{DataDir: dir}),
		IngestHandler(IngestDeps{DataDir: dir, Token: "secret"}),
		ConnectHandler(ConnectDeps{CredentialsPath: credentialsPath, TokenPath: filepath.Join(dir, "token.json")}),
		"",
	)

	page := httptest.NewRecorder()
	mux.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "https://finanzas.example.com/connect", nil))
	if page.Code != http.StatusOK {
		t.Fatalf("connect status = %d, want %d (body %q)", page.Code, http.StatusOK, page.Body.String())
	}
	if !strings.Contains(page.Body.String(), "accounts.google.com/o/oauth2/auth") {
		t.Fatalf("connect body =\n%s\nwant the consent link", page.Body.String())
	}

	callback := httptest.NewRecorder()
	mux.ServeHTTP(callback, httptest.NewRequest(http.MethodGet,
		"https://finanzas.example.com"+ConnectCallbackPath+"?state=forged", nil))
	if callback.Code != http.StatusUnauthorized {
		t.Fatalf("callback status = %d, want %d (body %q)", callback.Code, http.StatusUnauthorized, callback.Body.String())
	}
}
