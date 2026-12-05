package web

import (
	"bytes"
	"crypto/subtle"
	"html/template"
	"net/http"
	"strings"

	"finance-agent/internal/gmail"
)

// ConnectPath is the dashboard route that starts the Gmail consent flow.
// ConnectCallbackPath is where Google redirects back with the code.
const (
	ConnectPath         = "/connect"
	ConnectCallbackPath = gmail.ConnectCallbackPath
)

// ConnectDeps are the inputs of the connect routes.
type ConnectDeps struct {
	// CredentialsPath is the OAuth2 client credentials file: Google's desktop
	// client JSON or the flat pre-authorized layout.
	CredentialsPath string
	// TokenPath is where a successful connect stores the token that the
	// scheduler refreshes from.
	TokenPath string
	// Token is IngestEnvToken's bearer, required by the connect page; empty is
	// open, like the local development setup.
	Token string
}

// ExchangeFunc performs the authorization-code exchange of the callback. It is
// a seam: tests replace it with a fake, so no test reaches Google.
var ExchangeFunc = gmail.Exchange

// ConnectHandler returns the handler of GET ConnectPath and GET
// ConnectCallbackPath.
func ConnectHandler(deps ConnectDeps) http.Handler {
	return &connectHandler{
		deps:      deps,
		templates: template.Must(template.New("connect").Parse(connectTemplates)),
	}
}

type connectHandler struct {
	deps      ConnectDeps
	templates *template.Template
}

func (h *connectHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == ConnectCallbackPath {
		h.serveCallbackRoute(w, r)
		return
	}

	// The page starts a connect session and shows the consent link, so it needs
	// the ingest bearer token; without it the page warns that it is unprotected.
	if h.deps.Token != "" && !bearerAuthorized(r, h.deps.Token) {
		h.render(w, http.StatusUnauthorized, "outcome", connectOutcome{
			Heading: "Unauthorized", Message: "Send the bearer token of " + IngestEnvToken + " in the Authorization header; it is never accepted in the query string.",
		})
		return
	}
	h.servePage(w, r)
}

// serveCallbackRoute gates the callback on the state of a connect session this
// server started. Google's browser redirect carries no Authorization header, so
// the bearer cannot gate this route; the state does: it is random, remembered
// in-process for ten minutes, single use, and only the bearer-gated page
// creates one. A forged, absent, expired or replayed state is refused here,
// before the exchange, which validates the state again on its own.
func (h *connectHandler) serveCallbackRoute(w http.ResponseWriter, r *http.Request) {
	if _, ok := gmail.ConsumeState(r.URL.Query().Get("state")); !ok {
		h.render(w, http.StatusUnauthorized, "outcome", connectOutcome{
			Heading: "Invalid connect session",
			Message: "The connect session is invalid or expired: it was never issued by this server, or it has already been used.",
		})
		return
	}
	h.serveCallback(w, r)
}

// bearerAuthorized checks the Authorization bearer header in constant time, like
// the ingest webhook; a query-string token never matches.
func bearerAuthorized(r *http.Request, token string) bool {
	scheme, presented, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	presented = strings.TrimSpace(presented)
	return subtle.ConstantTimeCompare([]byte(presented), []byte(token)) == 1
}

// servePage shows the consent link, or the already-connected state with its
// reconnect link. Nothing of the credentials file is echoed.
func (h *connectHandler) servePage(w http.ResponseWriter, r *http.Request) {
	redirectURI, err := gmail.ConnectRedirectURI(r)
	if err != nil {
		h.renderFailure(w, http.StatusInternalServerError, err, false, "")
		return
	}

	page := connectPage{RedirectURI: redirectURI, Unprotected: h.deps.Token == ""}
	if r.URL.Query().Get("reconnect") == "" {
		tok, err := gmail.StoredToken(h.deps.TokenPath)
		if err != nil {
			h.renderFailure(w, http.StatusInternalServerError, err, false, redirectURI)
			return
		}
		if tok != nil && tok.RefreshToken != "" {
			page.Connected = true
			h.render(w, http.StatusOK, "page", page)
			return
		}
	}

	consentURL, err := gmail.ConnectURL(r, h.deps.CredentialsPath)
	if err != nil {
		h.renderFailure(w, http.StatusInternalServerError, err, false, redirectURI)
		return
	}
	page.ConsentURL = consentURL
	h.render(w, http.StatusOK, "page", page)
}

// serveCallback exchanges the authorization code and stores the token, so the
// next scheduler tick refreshes from it without a restart.
func (h *connectHandler) serveCallback(w http.ResponseWriter, r *http.Request) {
	tok, err := ExchangeFunc(r.Context(), r, h.deps.CredentialsPath)
	if err != nil {
		redirectURI, _ := gmail.ConnectRedirectURI(r)
		mismatch := r.URL.Query().Get("error") == "redirect_uri_mismatch" ||
			strings.Contains(err.Error(), "redirect_uri_mismatch")
		h.renderFailure(w, http.StatusBadRequest, err, mismatch, redirectURI)
		return
	}
	if err := gmail.Persist(tok, h.deps.TokenPath); err != nil {
		h.renderFailure(w, http.StatusInternalServerError, err, false, "")
		return
	}
	h.render(w, http.StatusOK, "outcome", connectOutcome{
		Heading: "Gmail connected",
		Message: "The authorization is stored. The scheduler picks it up on its next tick, so no restart is needed.",
		Success: true,
	})
}

// renderFailure shows a failed connect step: the reason, and the redirect URI
// when registering it is the likely fix.
func (h *connectHandler) renderFailure(w http.ResponseWriter, status int, err error, mismatch bool, redirectURI string) {
	h.render(w, status, "outcome", connectOutcome{
		Heading:     "Gmail connect failed",
		Message:     err.Error(),
		Mismatch:    mismatch,
		RedirectURI: redirectURI,
	})
}

// render executes one template into a buffer first, so a template error cannot
// leave a half-written page behind.
func (h *connectHandler) render(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := h.templates.ExecuteTemplate(&buf, name, data); err != nil {
		http.Error(w, "failed to render page: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// connectPage is the body of the consent page.
type connectPage struct {
	// Connected is true when a stored token already authorizes Gmail; the page
	// then offers the reconnect link instead of a consent link.
	Connected bool
	// ConsentURL is the Google consent link of a fresh authorization.
	ConsentURL string
	// RedirectURI is the URI the OAuth client must have registered.
	RedirectURI string
	// Unprotected is true when no bearer token is configured, so the page warns
	// that anyone who reaches it can replace the stored grant.
	Unprotected bool
}

// connectOutcome is the result page of the callback.
type connectOutcome struct {
	Heading string
	Message string
	// Success is true for the stored-token page.
	Success bool
	// Mismatch is true when Google rejected the redirect URI itself.
	Mismatch bool
	// RedirectURI is repeated on the failure page.
	RedirectURI string
}

// connectTemplates holds the three pages of the flow behind one shared style.
// The templates are plain HTML with no external asset, and html/template escapes
// every value, so no stored or request data can inject markup.
const connectTemplates = `{{define "style"}}<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>finance-agent - Gmail connect</title>
<style>
  :root { color-scheme: dark; }
  body { margin: 0; padding: 2rem; background: #12151b; color: #e6e9ef;
         font: 15px/1.5 -apple-system, "Segoe UI", Roboto, sans-serif; }
  main { max-width: 42rem; }
  h1 { margin: 0 0 .75rem; font-size: 1.35rem; }
  code { color: #9fd3a7; word-break: break-all; }
  .button { display: inline-block; padding: .55rem 1rem; border-radius: .4rem;
            background: #2b5bdc; color: #fff; text-decoration: none; font-weight: 600; }
  .warning { padding: .75rem 1rem; border: 1px solid #d9534f; border-radius: .4rem;
             background: #3b1d1f; color: #ffd7d7; }
  .hint { color: #8b93a7; }
</style>
</head>
<body>
<main>
{{end}}{{define "end"}}</main>
</body>
</html>
{{end}}{{define "page"}}{{template "style"}}
{{if .Unprotected}}
<p class="warning"><strong>Unprotected:</strong> FINANCE_AGENT_INGEST_TOKEN is not set, so
anyone can replace the stored Gmail grant. Set it in production: these routes then
need <code>Authorization: Bearer &lt;token&gt;</code>.</p>
{{end}}
<h1>Connect Gmail</h1>
{{if .Connected}}
<p>Gmail already connected: an authorized token is stored and the scheduler
refreshes it on its own.</p>
<p><a class="button" href="/connect?reconnect=1">Reconnect Gmail</a></p>
<p class="hint">Reconnecting replaces the stored token with a new authorization,
for example after revoking access in your Google account.</p>
{{else}}
<p>finance-agent reads your banking and payment notification emails. It asks
Google for read-only Gmail access (<code>gmail.readonly</code>) and your account
address (<code>userinfo.email</code>); it never modifies, sends or deletes
mail.</p>
<p><a class="button" href="{{.ConsentURL}}">Authorize Gmail</a></p>
<p>Google only redirects back to a URI that is registered on the OAuth client.
Add this exact URI under "Authorized redirect URIs" of your OAuth client in the
Google Cloud Console before you authorize:</p>
<p><code>{{.RedirectURI}}</code></p>
{{end}}
<p><a href="/">Back to the dashboard</a></p>
{{template "end"}}{{end}}{{define "outcome"}}{{template "style"}}
<h1>{{.Heading}}</h1>
<p>{{.Message}}</p>
{{if .Success}}
<p><a href="/">Back to the dashboard</a></p>
{{else if .Mismatch}}
<p>Google only redirects back to a URI that is registered on the OAuth client.
Add this exact URI under "Authorized redirect URIs" of your OAuth client in the
Google Cloud Console, then start again from <a href="/connect">/connect</a>:</p>
<p><code>{{.RedirectURI}}</code></p>
{{else}}
<p>Start again from <a href="/connect">/connect</a>.</p>
{{if .RedirectURI}}<p>The redirect URI of this page is
<code>{{.RedirectURI}}</code>.</p>{{end}}
{{end}}
{{template "end"}}{{end}}`
