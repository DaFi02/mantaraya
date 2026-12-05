package gmail

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// desktopCredentialsJSON is Google's downloaded desktop client layout, the
// other credentials shape the connect flow accepts.
const desktopCredentialsJSON = `{"installed": {
	"client_id": "desktop-id",
	"client_secret": "desktop-secret",
	"auth_uri": "https://accounts.google.com/o/oauth2/auth",
	"token_uri": "https://oauth2.googleapis.com/token",
	"redirect_uris": ["http://localhost"]
}}`

// stateOf returns the state parameter of a consent URL.
func stateOf(t *testing.T, link string) string {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse consent URL: %v", err)
	}
	state := u.Query().Get("state")
	if state == "" {
		t.Fatalf("consent URL %q has no state parameter", link)
	}
	return state
}

// TestConnectURLBuildsGoogleConsent covers the consent URL of the deployed
// flat credentials file: the client id comes from the file, the redirect URI
// from the request host, the scopes are the read-only Gmail scope plus the
// account address, and the state is a 32-byte random value remembered for the
// callback.
func TestConnectURLBuildsGoogleConsent(t *testing.T) {
	path := writeCredentials(t, flatCredentialsJSON)
	req := httptest.NewRequest(http.MethodGet, "https://finanzas.example.com/connect", nil)

	link, err := ConnectURL(req, path)
	if err != nil {
		t.Fatalf("ConnectURL() error = %v, want nil", err)
	}

	u, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse consent URL: %v", err)
	}
	if u.Scheme != "https" || u.Host != "accounts.google.com" || u.Path != "/o/oauth2/auth" {
		t.Fatalf("consent URL = %q, want https://accounts.google.com/o/oauth2/auth", link)
	}

	q := u.Query()
	want := map[string]string{
		"response_type": "code",
		"client_id":     "id",
		"redirect_uri":  "https://finanzas.example.com/connect/callback",
		"scope":         Scope + " " + ScopeEmail,
		"access_type":   "offline",
		"prompt":        "consent",
	}
	for key, value := range want {
		if got := q.Get(key); got != value {
			t.Errorf("%s = %q, want %q", key, got, value)
		}
	}
	if q.Get("client_secret") != "" {
		t.Errorf("consent URL carries the client secret: %q", link)
	}

	// The link goes into an href of the connect page, where html/template
	// escapes a '+' to &#43;, so the separator of the two scopes must be the
	// percent-encoded space and never a literal '+'.
	rawScope := ""
	for _, param := range strings.Split(u.RawQuery, "&") {
		if value, ok := strings.CutPrefix(param, "scope="); ok {
			rawScope = value
		}
	}
	if rawScope == "" {
		t.Fatalf("consent URL %q has no scope parameter", link)
	}
	if strings.Contains(rawScope, "+") {
		t.Errorf("raw scope = %q, want no literal '+', which the connect page renders as &#43;", rawScope)
	}
	if want := url.QueryEscape(Scope) + "%20" + url.QueryEscape(ScopeEmail); rawScope != want {
		t.Errorf("raw scope = %q, want %q", rawScope, want)
	}

	state := q.Get("state")
	raw, err := hex.DecodeString(state)
	if err != nil {
		t.Fatalf("state = %q, want hex: %v", state, err)
	}
	if len(raw) != 32 {
		t.Fatalf("state decodes to %d bytes, want 32", len(raw))
	}

	pending, err := takePending(state)
	if err != nil {
		t.Fatalf("takePending() error = %v, want the state to be remembered", err)
	}
	if want := "https://finanzas.example.com/connect/callback"; pending.redirectURI != want {
		t.Fatalf("pending redirect URI = %q, want %q", pending.redirectURI, want)
	}
}

// TestConnectURLDerivesRedirectURI covers the redirect URI derivation: the
// proxy headers of a deployment win over the request host, and the scheme
// falls back to https unless the proxy says http.
func TestConnectURLDerivesRedirectURI(t *testing.T) {
	path := writeCredentials(t, flatCredentialsJSON)
	tests := []struct {
		name    string
		target  string
		headers map[string]string
		want    string
	}{
		{
			name:   "request host",
			target: "https://finanzas.example.com/connect",
			want:   "https://finanzas.example.com/connect/callback",
		},
		{
			name:   "forwarded scheme and host",
			target: "http://127.0.0.1:8080/connect",
			headers: map[string]string{
				"X-Forwarded-Proto": "https",
				"X-Forwarded-Host":  "gastos.example.com",
			},
			want: "https://gastos.example.com/connect/callback",
		},
		{
			name:    "forwarded plain http",
			target:  "http://finanzas.example.com/connect",
			headers: map[string]string{"X-Forwarded-Proto": "http"},
			want:    "http://finanzas.example.com/connect/callback",
		},
		{
			name:    "forwarded scheme list takes the first value",
			target:  "http://127.0.0.1:8080/connect",
			headers: map[string]string{"X-Forwarded-Proto": "https, http", "X-Forwarded-Host": "gastos.example.com:8443"},
			want:    "https://gastos.example.com:8443/connect/callback",
		},
		{
			name:    "unknown scheme falls back to https",
			target:  "http://finanzas.example.com/connect",
			headers: map[string]string{"X-Forwarded-Proto": "ftp"},
			want:    "https://finanzas.example.com/connect/callback",
		},
		{
			name:    "cloudflare forwarded ssl",
			target:  "http://127.0.0.1:8080/connect",
			headers: map[string]string{"X-Forwarded-Ssl": "on", "X-Forwarded-Host": "gastos.example.com"},
			want:    "https://gastos.example.com/connect/callback",
		},
		{
			name:    "forwarded ssl is case insensitive",
			target:  "http://127.0.0.1:8080/connect",
			headers: map[string]string{"X-Forwarded-Ssl": "ON", "X-Forwarded-Host": "gastos.example.com"},
			want:    "https://gastos.example.com/connect/callback",
		},
		{
			name:    "front end https header",
			target:  "http://127.0.0.1:8080/connect",
			headers: map[string]string{"Front-End-Https": "on", "X-Forwarded-Host": "gastos.example.com"},
			want:    "https://gastos.example.com/connect/callback",
		},
		{
			name:    "cloudflare visitor scheme",
			target:  "http://127.0.0.1:8080/connect",
			headers: map[string]string{"Cf-Visitor": `{"scheme":"https"}`, "X-Forwarded-Host": "gastos.example.com"},
			want:    "https://gastos.example.com/connect/callback",
		},
		{
			name:   "tls terminator affirmation wins over forwarded proto",
			target: "http://127.0.0.1:8080/connect",
			headers: map[string]string{
				"X-Forwarded-Proto": "http",
				"X-Forwarded-Ssl":   "on",
				"Cf-Visitor":        `{"scheme":"https"}`,
				"X-Forwarded-Host":  "gastos.example.com",
			},
			want: "https://gastos.example.com/connect/callback",
		},
		{
			name:   "cf visitor https beats xfp http",
			target: "http://127.0.0.1:8080/connect",
			headers: map[string]string{
				"X-Forwarded-Proto": "http",
				"Cf-Visitor":        `{"scheme":"https"}`,
				"X-Forwarded-Host":  "gastos.example.com",
			},
			want: "https://gastos.example.com/connect/callback",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tt.target, nil)
			for key, value := range tt.headers {
				req.Header.Set(key, value)
			}

			link, err := ConnectURL(req, path)
			if err != nil {
				t.Fatalf("ConnectURL() error = %v, want nil", err)
			}
			u, err := url.Parse(link)
			if err != nil {
				t.Fatalf("parse consent URL: %v", err)
			}
			if got := u.Query().Get("redirect_uri"); got != tt.want {
				t.Fatalf("redirect_uri = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestConnectURLRejectsUnusableInput covers the inputs that cannot produce a
// redirect URI or a client: a missing credentials file, an empty client field
// and a request without a host.
func TestConnectURLRejectsUnusableInput(t *testing.T) {
	t.Run("missing credentials", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "credentials.json")
		_, err := ConnectURL(httptest.NewRequest(http.MethodGet, "https://finanzas.example.com/connect", nil), path)
		if err == nil {
			t.Fatal("ConnectURL() error = nil, want a missing-credentials error")
		}
		if !strings.Contains(err.Error(), path) {
			t.Fatalf("error = %q, want it to name %s", err, path)
		}
	})

	t.Run("incomplete flat credentials", func(t *testing.T) {
		path := writeCredentials(t, `{"client_id": "id", "client_secret": "secret"}`)
		_, err := ConnectURL(httptest.NewRequest(http.MethodGet, "https://finanzas.example.com/connect", nil), path)
		if err == nil || !strings.Contains(err.Error(), "refresh_token") {
			t.Fatalf("error = %v, want it to name the missing refresh_token", err)
		}
	})

	t.Run("request without host", func(t *testing.T) {
		path := writeCredentials(t, flatCredentialsJSON)
		req := &http.Request{URL: &url.URL{Path: "/connect"}, Header: http.Header{}}
		if _, err := ConnectURL(req, path); err == nil {
			t.Fatal("ConnectURL() error = nil, want an error about the missing host")
		}
	})

	t.Run("forwarded host with a path", func(t *testing.T) {
		path := writeCredentials(t, flatCredentialsJSON)
		req := httptest.NewRequest(http.MethodGet, "https://finanzas.example.com/connect", nil)
		req.Header.Set("X-Forwarded-Host", "gastos.example.com/evil?x=1")
		if _, err := ConnectURL(req, path); err == nil {
			t.Fatal("ConnectURL() error = nil, want an invalid-host error")
		}
	})
}

// TestConnectURLAcceptsGoogleCredentials covers the other credentials layout:
// the desktop client JSON is read as well, so a user who downloaded the file
// from the Cloud Console needs no conversion.
func TestConnectURLAcceptsGoogleCredentials(t *testing.T) {
	path := writeCredentials(t, desktopCredentialsJSON)

	link, err := ConnectURL(httptest.NewRequest(http.MethodGet, "https://finanzas.example.com/connect", nil), path)
	if err != nil {
		t.Fatalf("ConnectURL() error = %v, want nil", err)
	}
	u, err := url.Parse(link)
	if err != nil {
		t.Fatalf("parse consent URL: %v", err)
	}
	if got := u.Query().Get("client_id"); got != "desktop-id" {
		t.Fatalf("client_id = %q, want %q", got, "desktop-id")
	}
	if got := u.Query().Get("scope"); got != Scope+" "+ScopeEmail {
		t.Fatalf("scope = %q, want %q", got, Scope+" "+ScopeEmail)
	}
}

// TestConsumeStateClaimsIssuedState covers the gate the deployed callback route
// runs before the code exchange: the state ConnectURL remembered is reported
// with the redirect URI of its consent URL, the second callback carrying it is
// refused, and the claimed request stays available for Exchange, which validates
// the state again and removes it.
func TestConsumeStateClaimsIssuedState(t *testing.T) {
	path := writeCredentials(t, flatCredentialsJSON)
	link, err := ConnectURL(httptest.NewRequest(http.MethodGet, "https://finanzas.example.com/connect", nil), path)
	if err != nil {
		t.Fatalf("ConnectURL() error = %v, want nil", err)
	}
	state := stateOf(t, link)

	redirectURI, ok := ConsumeState(state)
	if !ok {
		t.Fatal("ConsumeState() ok = false, want the state ConnectURL remembered")
	}
	if want := "https://finanzas.example.com/connect/callback"; redirectURI != want {
		t.Fatalf("ConsumeState() redirect URI = %q, want %q", redirectURI, want)
	}

	if _, ok := ConsumeState(state); ok {
		t.Fatal("ConsumeState() ok = true for an already consumed state, want it refused")
	}

	pending, err := takePending(state)
	if err != nil {
		t.Fatalf("takePending() error = %v, want the claimed request for the exchange", err)
	}
	if pending.redirectURI != redirectURI {
		t.Fatalf("pending redirect URI = %q, want %q", pending.redirectURI, redirectURI)
	}
	if _, err := takePending(state); err == nil {
		t.Fatal("takePending() error = nil, want the state removed after the exchange")
	}
}

// TestConsumeStateRejectsUnknownAndExpiredStates covers the other states the
// callback gate refuses: one this server never issued, the empty state of a
// callback without the parameter, and one that outlived connectStateTTL.
func TestConsumeStateRejectsUnknownAndExpiredStates(t *testing.T) {
	for _, state := range []string{"forged", ""} {
		if _, ok := ConsumeState(state); ok {
			t.Fatalf("ConsumeState(%q) ok = true, want a state that was never issued refused", state)
		}
	}

	path := writeCredentials(t, flatCredentialsJSON)
	issued := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	connectNow = func() time.Time { return issued }
	defer func() { connectNow = time.Now }()

	link, err := ConnectURL(httptest.NewRequest(http.MethodGet, "https://finanzas.example.com/connect", nil), path)
	if err != nil {
		t.Fatalf("ConnectURL() error = %v, want nil", err)
	}
	state := stateOf(t, link)

	connectNow = func() time.Time { return issued.Add(connectStateTTL + time.Second) }
	if _, ok := ConsumeState(state); ok {
		t.Fatal("ConsumeState() ok = true for an expired state, want it refused")
	}
}

// TestExchangeRejectsBadState covers the CSRF check: a callback carrying a
// state that was never issued is refused before any code exchange.
func TestExchangeRejectsBadState(t *testing.T) {
	path := writeCredentials(t, flatCredentialsJSON)
	req := httptest.NewRequest(http.MethodGet, "https://finanzas.example.com/connect/callback?state=forged&code=code", nil)

	if _, err := Exchange(context.Background(), req, path); err == nil {
		t.Fatal("Exchange() error = nil, want the invalid-session error")
	} else if !strings.Contains(err.Error(), "invalid or expired connect session") {
		t.Fatalf("error = %q, want it to say invalid or expired connect session", err)
	}
}

// TestExchangeRejectsExpiredState covers the ten-minute lifetime of a consent
// request: a state issued earlier is refused once the clock passed it.
func TestExchangeRejectsExpiredState(t *testing.T) {
	path := writeCredentials(t, flatCredentialsJSON)
	issued := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	connectNow = func() time.Time { return issued }
	defer func() { connectNow = time.Now }()

	link, err := ConnectURL(httptest.NewRequest(http.MethodGet, "https://finanzas.example.com/connect", nil), path)
	if err != nil {
		t.Fatalf("ConnectURL() error = %v, want nil", err)
	}
	state := stateOf(t, link)

	connectNow = func() time.Time { return issued.Add(connectStateTTL + time.Second) }
	req := httptest.NewRequest(http.MethodGet,
		"https://finanzas.example.com/connect/callback?state="+url.QueryEscape(state)+"&code=code", nil)

	if _, err := Exchange(context.Background(), req, path); err == nil {
		t.Fatal("Exchange() error = nil, want the expired-session error")
	} else if !strings.Contains(err.Error(), "invalid or expired connect session") {
		t.Fatalf("error = %q, want it to say invalid or expired connect session", err)
	}
}

// TestExchangeRequiresCode covers a callback that reached the server with a
// valid state but no authorization code.
func TestExchangeRequiresCode(t *testing.T) {
	path := writeCredentials(t, flatCredentialsJSON)
	link, err := ConnectURL(httptest.NewRequest(http.MethodGet, "https://finanzas.example.com/connect", nil), path)
	if err != nil {
		t.Fatalf("ConnectURL() error = %v, want nil", err)
	}
	req := httptest.NewRequest(http.MethodGet,
		"https://finanzas.example.com/connect/callback?state="+url.QueryEscape(stateOf(t, link)), nil)

	if _, err := Exchange(context.Background(), req, path); err == nil {
		t.Fatal("Exchange() error = nil, want the missing-code error")
	} else if !strings.Contains(err.Error(), "authorization code") {
		t.Fatalf("error = %q, want it to name the missing authorization code", err)
	}
}

// TestExchangeReportsRedirectURIMismatch covers the case the user has not
// added the callback URI to the OAuth client yet: the error names Google's
// code and the exact URI to register, without any network call.
func TestExchangeReportsRedirectURIMismatch(t *testing.T) {
	path := writeCredentials(t, flatCredentialsJSON)
	req := httptest.NewRequest(http.MethodGet,
		"https://finanzas.example.com/connect/callback?error=redirect_uri_mismatch&error_description=Bad+Request&state=x", nil)

	_, err := Exchange(context.Background(), req, path)
	if err == nil {
		t.Fatal("Exchange() error = nil, want the redirect-uri-mismatch error")
	}
	for _, want := range []string{"redirect_uri_mismatch", "Bad Request", "https://finanzas.example.com/connect/callback"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want it to contain %q", err, want)
		}
	}
}

// TestPersistWritesPrivateTokenFile covers the stored token: the JSON carries
// access token, refresh token, expiry and the granted scope, the file is
// private, the write leaves no temporary file behind and the gmail token cache
// reads the result back.
func TestPersistWritesPrivateTokenFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "volume")
	tokenPath := filepath.Join(dir, "token.json")
	expiry := time.Date(2026, 12, 5, 11, 0, 0, 0, time.UTC)
	tok := (&oauth2.Token{
		AccessToken:  "access",
		TokenType:    "Bearer",
		RefreshToken: "refresh",
		Expiry:       expiry,
	}).WithExtra(map[string]any{"scope": Scope + " " + ScopeEmail})

	if err := Persist(tok, tokenPath); err != nil {
		t.Fatalf("Persist() error = %v, want nil", err)
	}

	info, err := os.Stat(tokenPath)
	if err != nil {
		t.Fatalf("stat token: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("token mode = %o, want 600", perm)
	}

	data, err := os.ReadFile(tokenPath)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}
	var stored struct {
		AccessToken  string    `json:"access_token"`
		RefreshToken string    `json:"refresh_token"`
		Expiry       time.Time `json:"expiry"`
		Scope        string    `json:"scope"`
	}
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatalf("decode token: %v", err)
	}
	if stored.AccessToken != "access" || stored.RefreshToken != "refresh" {
		t.Fatalf("stored token = %+v, want access/refresh", stored)
	}
	if !stored.Expiry.Equal(expiry) {
		t.Fatalf("stored expiry = %v, want %v", stored.Expiry, expiry)
	}
	if want := Scope + " " + ScopeEmail; stored.Scope != want {
		t.Fatalf("stored scope = %q, want %q", stored.Scope, want)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read token dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "token.json" {
		t.Fatalf("token dir entries = %v, want only token.json", entries)
	}

	loaded, err := loadToken(tokenPath)
	if err != nil {
		t.Fatalf("loadToken() error = %v, want the stored token to be readable", err)
	}
	if loaded == nil || loaded.RefreshToken != "refresh" || loaded.AccessToken != "access" {
		t.Fatalf("loadToken() = %+v, want the stored access and refresh tokens", loaded)
	}
}

// TestPersistReplacesExistingToken covers reconnection: a second Persist
// replaces the previous token in place.
func TestPersistReplacesExistingToken(t *testing.T) {
	tokenPath := filepath.Join(t.TempDir(), "token.json")
	if err := Persist(&oauth2.Token{AccessToken: "old", RefreshToken: "old-refresh"}, tokenPath); err != nil {
		t.Fatalf("Persist() error = %v, want nil", err)
	}
	if err := Persist(&oauth2.Token{AccessToken: "new", RefreshToken: "new-refresh"}, tokenPath); err != nil {
		t.Fatalf("Persist() error = %v, want nil", err)
	}

	loaded, err := loadToken(tokenPath)
	if err != nil {
		t.Fatalf("loadToken() error = %v", err)
	}
	if loaded.RefreshToken != "new-refresh" {
		t.Fatalf("token refresh = %q, want the new one", loaded.RefreshToken)
	}
}

// tokenCapture answers the OAuth2 token request and the API call of an
// authorized client without a network, recording what it saw.
type tokenCapture struct {
	mu   sync.Mutex
	form url.Values
	auth string
}

// roundTrip is the fake transport behind a captured client.
func (c *tokenCapture) roundTrip(r *http.Request) (*http.Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if r.URL.String() == google.Endpoint.TokenURL {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return nil, err
		}
		c.form = form
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"access_token": "at", "token_type": "Bearer", "expires_in": 3600}`)),
			Request:    r,
		}, nil
	}

	c.auth = r.Header.Get("Authorization")
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(`{}`)),
		Request:    r,
	}, nil
}

// useRefreshToken performs one authorized API call with client and returns the
// refresh token that call sent to Google.
func useRefreshToken(t *testing.T, client *http.Client, capture *tokenCapture) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "https://gmail.googleapis.com/gmail/v1/users/me/profile", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("client.Do() error = %v, want nil", err)
	}
	defer resp.Body.Close()

	capture.mu.Lock()
	defer capture.mu.Unlock()
	return capture.form.Get("refresh_token")
}

// TestAuthUsesStoredTokenOverFlatCredentials covers the reconnect path of a
// deployment that ships the flat pre-authorized file: once the browser connect
// flow stored a token, the authorized client refreshes from that token instead
// of the refresh token embedded in credentials.json, so the next scheduler
// tick picks up the new grant.
func TestAuthUsesStoredTokenOverFlatCredentials(t *testing.T) {
	path := writeCredentials(t, flatCredentialsJSON)
	tokenPath := filepath.Join(t.TempDir(), "token.json")
	if err := Persist(&oauth2.Token{
		AccessToken:  "stored-at",
		RefreshToken: "stored-refresh",
		Expiry:       time.Now().Add(-time.Hour),
	}, tokenPath); err != nil {
		t.Fatalf("Persist() error = %v, want nil", err)
	}

	capture := &tokenCapture{}
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, &http.Client{Transport: roundTripFunc(capture.roundTrip)})

	client, err := Auth(ctx, path, tokenPath)
	if err != nil {
		t.Fatalf("Auth() error = %v, want nil", err)
	}
	if got := useRefreshToken(t, client, capture); got != "stored-refresh" {
		t.Fatalf("refresh_token = %q, want the token stored by the connect flow", got)
	}

	refreshed, err := loadToken(tokenPath)
	if err != nil {
		t.Fatalf("loadToken() error = %v", err)
	}
	if refreshed.RefreshToken != "stored-refresh" {
		t.Fatalf("stored refresh token = %q, want it kept after the refresh", refreshed.RefreshToken)
	}
}

// TestAuthFlatWithoutStoredTokenKeepsFlatRefresh covers the unchanged
// deployment: with no token file the flat credentials file still authorizes
// the client on its own.
func TestAuthFlatWithoutStoredTokenKeepsFlatRefresh(t *testing.T) {
	path := writeCredentials(t, flatCredentialsJSON)

	capture := &tokenCapture{}
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, &http.Client{Transport: roundTripFunc(capture.roundTrip)})

	client, err := Auth(ctx, path, filepath.Join(t.TempDir(), "token.json"))
	if err != nil {
		t.Fatalf("Auth() error = %v, want nil", err)
	}
	if got := useRefreshToken(t, client, capture); got != "rt" {
		t.Fatalf("refresh_token = %q, want the flat credentials refresh token %q", got, "rt")
	}
}

// TestAuthWithStoredTokenWithoutRefreshFallsBackToFlat covers the partial
// token: a token file without a refresh token cannot refresh, so the flat
// credentials file keeps authorizing the client.
func TestAuthWithStoredTokenWithoutRefreshFallsBackToFlat(t *testing.T) {
	path := writeCredentials(t, flatCredentialsJSON)
	tokenPath := filepath.Join(t.TempDir(), "token.json")
	if err := Persist(&oauth2.Token{AccessToken: "stored-at"}, tokenPath); err != nil {
		t.Fatalf("Persist() error = %v, want nil", err)
	}

	capture := &tokenCapture{}
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, &http.Client{Transport: roundTripFunc(capture.roundTrip)})

	client, err := Auth(ctx, path, tokenPath)
	if err != nil {
		t.Fatalf("Auth() error = %v, want nil", err)
	}
	if got := useRefreshToken(t, client, capture); got != "rt" {
		t.Fatalf("refresh_token = %q, want the flat credentials refresh token %q", got, "rt")
	}
}
