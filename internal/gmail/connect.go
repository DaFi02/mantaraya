package gmail

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// "finance-agent auth" runs the OAuth2 desktop loopback flow on the machine of
// the user, which needs a terminal. A deployed "finance-agent serve" has none:
// the dashboard offers GET /connect, which sends the browser to Google's
// consent screen, and GET /connect/callback, which stores the token the next
// scheduler tick refreshes from.
//
// Google only redirects to a URI registered on the OAuth client, and the
// deployed credentials file carries no redirect_uris at all, so the flow
// derives the redirect URI from the host the browser used to reach the server:
// scheme from the headers the HTTPS proxy adds (X-Forwarded-Proto,
// X-Forwarded-Ssl, Front-End-Https or Cf-Visitor, https when none is present)
// plus X-Forwarded-Host or the request host, path /connect/callback. The connect
// page shows that exact URI so the user can add it to the OAuth client in the
// Google Cloud Console.

// ScopeEmail is the second scope of the browser flow: the account address, so
// the dashboard can show which account is connected.
const ScopeEmail = "https://www.googleapis.com/auth/userinfo.email"

// ConnectScopes are the scopes the browser connect flow requests: read-only
// Gmail access, the same scope as the desktop flow, plus the account address.
var ConnectScopes = []string{Scope, ScopeEmail}

// ConnectCallbackPath is the path of the redirect URI Google calls back on.
const ConnectCallbackPath = "/connect/callback"

const (
	// connectStateBytes is the entropy of the anti-CSRF state value.
	connectStateBytes = 32
	// connectStateTTL is how long a consent link stays usable.
	connectStateTTL = 10 * time.Minute
)

// errInvalidConnectSession is returned for a state the server never issued or
// one that outlived connectStateTTL.
var errInvalidConnectSession = errors.New("gmail: invalid or expired connect session")

// pendingConnect is one consent request waiting for its callback: the redirect
// URI the consent URL was built with, which the code exchange must repeat
// exactly.
type pendingConnect struct {
	redirectURI string
	expires     time.Time
	// claimed is set by ConsumeState: the callback route took this request, so a
	// second callback carrying the same state is refused before the exchange. The
	// claim keeps the redirect URI for Exchange, which validates the state again
	// and removes the entry.
	claimed bool
}

var (
	connectPendingMu sync.Mutex
	connectPending   = map[string]pendingConnect{}
	// connectNow is the clock of the state lifetime. Tests replace it.
	connectNow = time.Now
)

// ConnectURL builds the Google consent URL of a connect flow started at req and
// remembers its state for the callback.
func ConnectURL(req *http.Request, credentialsPath string) (string, error) {
	redirectURI, err := ConnectRedirectURI(req)
	if err != nil {
		return "", err
	}
	cfg, err := connectConfig(credentialsPath)
	if err != nil {
		return "", err
	}
	cfg.RedirectURL = redirectURI

	state, err := newConnectState()
	if err != nil {
		return "", err
	}
	rememberState(state, redirectURI)

	// AccessTypeOffline makes Google return a refresh token and prompt=consent
	// makes it return one again on a reconnect, so a stored token keeps the
	// scheduler refreshing without asking the user a second time.
	link := cfg.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.SetAuthURLParam("prompt", "consent"))

	// url.Values.Encode writes the scope separator as '+'. The connect page
	// renders this link in an href, where html/template escapes a '+' to
	// &#43;, so rewrite the scope as a percent-encoded space that the attribute
	// escaping leaves untouched. Every other parameter stays as AuthCodeURL
	// encoded it, state included.
	u, err := url.Parse(link)
	if err != nil {
		return "", fmt.Errorf("gmail: parse consent URL: %w", err)
	}
	q := u.Query()
	q.Del("scope")
	u.RawQuery = q.Encode() + "&" + strings.ReplaceAll(
		url.Values{"scope": {strings.Join(ConnectScopes, " ")}}.Encode(), "+", "%20")
	return u.String(), nil
}

// ConnectRedirectURI derives the redirect URI from the request that started a
// connect flow. The browser reaches the deployed server through the HTTPS
// proxy, so the proxy headers describe the public URL while the request host is
// what the browser typed.
func ConnectRedirectURI(req *http.Request) (string, error) {
	scheme := connectScheme(req.Header)
	host := firstHeaderValue(req.Header.Get("X-Forwarded-Host"))
	if host == "" {
		host = strings.TrimSpace(req.Host)
	}
	if host == "" {
		return "", errors.New("gmail: connect: the request carries no host to build the redirect URI from")
	}
	if strings.ContainsAny(host, " /\\?#") {
		return "", fmt.Errorf("gmail: connect: invalid host %q in request", host)
	}
	return scheme + "://" + host + ConnectCallbackPath, nil
}

// connectScheme returns the scheme the browser used to reach the server, read
// from the headers the HTTPS proxies in front of it add. The rules apply in
// precedence order and the first header that speaks decides, so a proxy that
// sends more than one convention cannot be overruled by a later one. A
// TLS-terminator affirmation of https wins over X-Forwarded-Proto: the hop that
// sets X-Forwarded-Proto describes the last internal hop, not the visitor
// scheme, while Cloudflare's Cf-Visitor describes the visitor's real scheme.
func connectScheme(header http.Header) string {
	// X-Forwarded-Ssl: on is Cloudflare's and other TLS terminators' marker for
	// a request that arrived over TLS. Cloudflare does not forward
	// X-Forwarded-Proto, so it is often the only scheme signal on the request.
	if strings.EqualFold(firstHeaderValue(header.Get("X-Forwarded-Ssl")), "on") {
		return "https"
	}
	// Front-End-Https: on is the marker of IIS/ARR and Azure Application Gateway
	// endpoints that terminate TLS in front of the app server.
	if strings.EqualFold(firstHeaderValue(header.Get("Front-End-Https")), "on") {
		return "https"
	}
	// Cf-Visitor carries the visitor's scheme as JSON ({"scheme":"https"}) on
	// every Cloudflare-proxied request. The value is not decoded: an https
	// scheme appears as the substring https and never as the closing quote of
	// "http", which separates it from any other scheme Cloudflare reports.
	if visitor := header.Get("Cf-Visitor"); strings.Contains(visitor, "https") && !strings.Contains(visitor, `http"`) {
		return "https"
	}
	// No TLS terminator affirms https, so the de-facto standard of reverse
	// proxies (nginx, HAProxy, Traefik) decides: the scheme of the last hop.
	if proto := firstHeaderValue(header.Get("X-Forwarded-Proto")); proto != "" {
		switch strings.ToLower(proto) {
		case "http", "https":
			return strings.ToLower(proto)
		}
	}
	// No forwarded header carries a scheme: the deployed server is reached over
	// TLS, so the browser used https.
	return "https"
}

// firstHeaderValue returns the first value of a comma-separated proxy header,
// trimmed, or "" when the header is absent.
func firstHeaderValue(raw string) string {
	if raw == "" {
		return ""
	}
	return strings.TrimSpace(strings.Split(raw, ",")[0])
}

// Exchange validates the state of a connect callback and exchanges its
// authorization code for a token, repeating the redirect URI of the consent
// URL. It never returns a token for a state the server did not issue, and it
// accepts a state the callback route already claimed with ConsumeState:
// claiming one only refuses a replay of it.
func Exchange(ctx context.Context, req *http.Request, credentialsPath string) (*oauth2.Token, error) {
	q := req.URL.Query()

	// Google reports a rejected consent request as an error redirect. There is
	// no code to exchange then, so the reason is reported as it is; the exact
	// redirect URI goes into the message because an unregistered one is the
	// usual cause.
	if code := q.Get("error"); code != "" {
		redirectURI, _ := ConnectRedirectURI(req)
		if description := q.Get("error_description"); description != "" {
			return nil, fmt.Errorf("gmail: connect authorization failed: %s (%s); add %s as an authorized redirect URI of the OAuth client",
				code, description, redirectURI)
		}
		return nil, fmt.Errorf("gmail: connect authorization failed: %s; add %s as an authorized redirect URI of the OAuth client",
			code, redirectURI)
	}

	pending, err := takePending(q.Get("state"))
	if err != nil {
		return nil, err
	}
	code := q.Get("code")
	if code == "" {
		return nil, errors.New("gmail: connect callback returned no authorization code")
	}

	cfg, err := connectConfig(credentialsPath)
	if err != nil {
		return nil, err
	}
	cfg.RedirectURL = pending.redirectURI
	tok, err := cfg.Exchange(ctx, code)
	if err != nil {
		return nil, fmt.Errorf("gmail: exchange authorization code: %w", err)
	}
	return tok.WithExtra(map[string]any{"scope": strings.Join(cfg.Scopes, " ")}), nil
}

// ConsumeState reports whether state is a pending connect session this server
// issued and claims it, so the callback can be used once: a forged, absent or
// expired state, and the replay of a claimed one, all answer false. It returns
// the redirect URI the consent URL was built with, which the code exchange must
// repeat exactly.
//
// The callback route runs this before it exchanges the code, so a callback this
// server did not start never reaches the exchange. Exchange still validates the
// state on its own and removes the claimed request, which starts a claim.
func ConsumeState(state string) (string, bool) {
	connectPendingMu.Lock()
	defer connectPendingMu.Unlock()

	pending, ok := connectPending[state]
	if !ok || pending.claimed || connectNow().After(pending.expires) {
		return "", false
	}
	pending.claimed = true
	connectPending[state] = pending
	return pending.redirectURI, true
}

// Persist stores tok at tokenPath with 0600 permissions, replacing any previous
// token atomically. The file keeps the layout of the token cache the gmail
// client reads, plus the granted scopes.
func Persist(tok *oauth2.Token, tokenPath string) error {
	if tok == nil {
		return errors.New("gmail: persist: no token")
	}
	data, err := json.MarshalIndent(storedToken{
		AccessToken:  tok.AccessToken,
		TokenType:    tok.TokenType,
		RefreshToken: tok.RefreshToken,
		Expiry:       tok.Expiry,
		Scope:        tokenScope(tok),
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("gmail: encode token: %w", err)
	}
	return writeTokenFile(tokenPath, data)
}

// StoredToken returns the token cached at tokenPath, and nil when no token has
// been stored yet.
func StoredToken(tokenPath string) (*oauth2.Token, error) {
	return loadToken(tokenPath)
}

// storedToken is what Persist writes: an oauth2.Token plus the scopes Google
// granted, which oauth2.Token has no field for. Token cache readers unmarshal it
// into oauth2.Token, which ignores the extra key.
type storedToken struct {
	AccessToken  string    `json:"access_token"`
	TokenType    string    `json:"token_type,omitempty"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	Expiry       time.Time `json:"expiry,omitempty"`
	Scope        string    `json:"scope,omitempty"`
}

// tokenScope returns the granted scopes Exchange recorded on tok, if any.
func tokenScope(tok *oauth2.Token) string {
	scope, _ := tok.Extra("scope").(string)
	return scope
}

// connectConfig builds the OAuth2 config of the browser flow from either
// credentials layout. The refresh token of the flat layout is ignored: the flow
// asks Google for a new authorization.
func connectConfig(credentialsPath string) (*oauth2.Config, error) {
	data, shape, err := loadCredentials(credentialsPath)
	if err != nil {
		return nil, err
	}
	if shape == shapeGoogle {
		return configFromJSON(credentialsPath, data, ConnectScopes)
	}
	clientID, clientSecret, _, err := loadFlatCredentials(credentialsPath, data)
	if err != nil {
		return nil, err
	}
	return &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		Endpoint:     google.Endpoint,
		Scopes:       ConnectScopes,
	}, nil
}

// newConnectState returns the random anti-CSRF value of one consent request.
func newConnectState() (string, error) {
	buf := make([]byte, connectStateBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("gmail: generate connect state: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// rememberState stores the pending request of state and drops the expired ones,
// so a browser that starts a flow and never comes back cannot grow the map.
func rememberState(state, redirectURI string) {
	now := connectNow()
	connectPendingMu.Lock()
	defer connectPendingMu.Unlock()
	for key, pending := range connectPending {
		if now.After(pending.expires) {
			delete(connectPending, key)
		}
	}
	connectPending[state] = pendingConnect{redirectURI: redirectURI, expires: now.Add(connectStateTTL)}
}

// takePending removes the pending request of state and returns it, whether
// ConsumeState claimed it or not. A state is single use: the same callback
// replayed finds nothing.
func takePending(state string) (pendingConnect, error) {
	connectPendingMu.Lock()
	pending, ok := connectPending[state]
	if ok {
		delete(connectPending, state)
	}
	connectPendingMu.Unlock()

	if !ok || connectNow().After(pending.expires) {
		return pendingConnect{}, errInvalidConnectSession
	}
	return pending, nil
}
