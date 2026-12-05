package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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

// newConnectHandler builds the connect handler over a fresh temporary volume
// holding credentials.json, and returns it with the token path of that volume.
func newConnectHandler(t *testing.T) (http.Handler, string) {
	t.Helper()
	dir := t.TempDir()
	credentialsPath := filepath.Join(dir, "credentials.json")
	if err := os.WriteFile(credentialsPath, []byte(connectCredentials), 0o600); err != nil {
		t.Fatalf("write credentials: %v", err)
	}
	tokenPath := filepath.Join(dir, "token.json")
	return ConnectHandler(ConnectDeps{CredentialsPath: credentialsPath, TokenPath: tokenPath}), tokenPath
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

// TestConnectCallbackRejectsBadState covers the CSRF check of the callback: a
// state that was never issued answers 400 with the session error and stores
// nothing.
func TestConnectCallbackRejectsBadState(t *testing.T) {
	handler, tokenPath := newConnectHandler(t)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"https://finanzas.example.com/connect/callback?state=forged&code=code", nil))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusBadRequest, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "invalid or expired connect session") {
		t.Fatalf("body =\n%s\nwant the invalid-session message", rec.Body.String())
	}
	if _, err := os.Stat(tokenPath); !os.IsNotExist(err) {
		t.Fatalf("token file written for a rejected callback: %v", err)
	}
}

// TestConnectCallbackReportsRedirectURIMismatch covers the missing redirect
// URI registration: the error page names Google's code and repeats the exact
// URI to add in the Cloud Console.
func TestConnectCallbackReportsRedirectURIMismatch(t *testing.T) {
	handler, tokenPath := newConnectHandler(t)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"https://finanzas.example.com/connect/callback?error=redirect_uri_mismatch&error_description=Bad+Request&state=x", nil))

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
	if _, err := os.Stat(tokenPath); !os.IsNotExist(err) {
		t.Fatalf("token file written for a failed callback: %v", err)
	}
}

// TestConnectCallbackStoresToken covers the happy path with the code exchange
// stubbed, so no test reaches the network: the token is stored at the
// configured path and the page links back to the dashboard.
func TestConnectCallbackStoresToken(t *testing.T) {
	handler, tokenPath := newConnectHandler(t)

	ExchangeFunc = func(context.Context, *http.Request, string) (*oauth2.Token, error) {
		return (&oauth2.Token{AccessToken: "new-at", RefreshToken: "new-refresh"}).
			WithExtra(map[string]any{"scope": gmail.Scope}), nil
	}
	t.Cleanup(func() { ExchangeFunc = gmail.Exchange })

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"https://finanzas.example.com/connect/callback?state=state&code=code", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusOK, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"Gmail connected", `href="/"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("body =\n%s\nwant it to contain %q", body, want)
		}
	}

	info, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("token mode = %o, want 600", perm)
	}
	if got := storedRefreshToken(t, tokenPath); got != "new-refresh" {
		t.Fatalf("stored refresh token = %q, want %q", got, "new-refresh")
	}
}

// TestConnectCallbackReportsExchangeFailure covers a failed exchange behind a
// valid callback: the page answers 400 with the reason and stores nothing.
func TestConnectCallbackReportsExchangeFailure(t *testing.T) {
	handler, tokenPath := newConnectHandler(t)

	ExchangeFunc = func(context.Context, *http.Request, string) (*oauth2.Token, error) {
		return nil, errors.New("gmail: exchange authorization code: invalid_grant")
	}
	t.Cleanup(func() { ExchangeFunc = gmail.Exchange })

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		"https://finanzas.example.com/connect/callback?state=state&code=code", nil))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d (body %q)", rec.Code, http.StatusBadRequest, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "invalid_grant") {
		t.Fatalf("body =\n%s\nwant the exchange failure", rec.Body.String())
	}
	if _, err := os.Stat(tokenPath); !os.IsNotExist(err) {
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
	if callback.Code != http.StatusBadRequest {
		t.Fatalf("callback status = %d, want %d (body %q)", callback.Code, http.StatusBadRequest, callback.Body.String())
	}
}
