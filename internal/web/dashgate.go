package web

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"html/template"
	"net/http"
	"strings"
	"time"
)

// DashEnvToken is the environment variable that holds the dashboard access
// token of "finance-agent serve". When it is set, the page and the event stream
// require it; when it is unset the dashboard stays open for local development
// and warns about it.
const DashEnvToken = "FINANCE_AGENT_DASH_TOKEN"

// Dashboard session constants.
const (
	// dashCookieName is the cookie that carries the dashboard session.
	dashCookieName = "dash_sid"
	// dashTokenField is the form field of the access-token form.
	dashTokenField = "token"
	// dashTokenFormPath is where the access-token form posts.
	dashTokenFormPath = "/"
	// dashCookieTTL is how long an accepted token stays valid.
	dashCookieTTL = 7 * 24 * time.Hour
	// dashCookiePayload is the constant the session cookie signs. The cookie is
	// only proof that dashToken was presented, so it carries no user or request
	// data at all.
	dashCookiePayload = "finance-agent dashboard session"
	// dashFormBodyLimit bounds the token form POST, which carries one short
	// field.
	dashFormBodyLimit = 1024
)

// DashGate returns next behind the dashboard access token: without a valid
// session cookie it answers 401 with the access-token form, accepts the token
// the form posts in constant time, and then sets the signed session cookie.
//
// An empty token disables the gate, which keeps local development working; the
// page then shows the unprotected banner.
func DashGate(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if dashSessionValid(r, token) {
			next.ServeHTTP(w, r)
			return
		}

		// The form is the only accepted submission: a token in the query string
		// would end up in logs and browser history.
		if r.Method == http.MethodPost && r.URL.Path == dashTokenFormPath {
			r.Body = http.MaxBytesReader(w, r.Body, dashFormBodyLimit)
			if err := r.ParseForm(); err != nil {
				renderDashTokenForm(w, http.StatusUnauthorized, false)
				return
			}
			if !dashTokenEqual(r.PostForm.Get(dashTokenField), token) {
				renderDashTokenForm(w, http.StatusUnauthorized, true)
				return
			}
			http.SetCookie(w, dashCookie(r, token))
			http.Redirect(w, r, dashTokenFormPath, http.StatusFound)
			return
		}

		renderDashTokenForm(w, http.StatusUnauthorized, false)
	})
}

// dashTokenEqual compares the presented token with the configured one in
// constant time, so a wrong token leaks nothing about its prefix.
func dashTokenEqual(presented, token string) bool {
	return subtle.ConstantTimeCompare([]byte(presented), []byte(token)) == 1
}

// dashSessionValid reports whether the request carries the session cookie this
// token signs.
func dashSessionValid(r *http.Request, token string) bool {
	cookie, err := r.Cookie(dashCookieName)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(dashCookieValue(token))) == 1
}

// dashCookie returns the session cookie of an accepted token.
func dashCookie(r *http.Request, token string) *http.Cookie {
	return &http.Cookie{
		Name:     dashCookieName,
		Value:    dashCookieValue(token),
		Path:     "/",
		MaxAge:   int(dashCookieTTL.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   requestIsHTTPS(r),
	}
}

// dashCookieValue is the signed cookie value: HMAC-SHA256 over a fixed string
// with the token as key, base64url. It is deterministic, so a restart of serve
// keeps the sessions of the open browsers valid.
func dashCookieValue(token string) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(dashCookiePayload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// requestIsHTTPS reports whether the browser reached the server over TLS: either
// directly, or through the HTTPS proxy that announces itself with
// X-Forwarded-Proto.
func requestIsHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

// dashTokenForm is the body of the access-token form. It is small on purpose: it
// is the only page a closed dashboard shows.
type dashTokenForm struct {
	// Wrong is true after a refused token.
	Wrong bool
}

// renderDashTokenForm answers the closed gate with the token form. The response
// is buffered first, so a template error cannot leave a half-written page.
func renderDashTokenForm(w http.ResponseWriter, status int, wrong bool) {
	var buf bytes.Buffer
	if err := dashFormTemplate.Execute(&buf, dashTokenForm{Wrong: wrong}); err != nil {
		http.Error(w, "failed to render page: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// dashFormTemplate holds no request data, so nothing can be injected into it.
var dashFormTemplate = template.Must(template.New("dash-token").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>finance-agent - access token</title>
<style>
  :root { color-scheme: dark; }
  body { margin: 0; padding: 2rem; background: #12151b; color: #e6e9ef;
         font: 15px/1.5 -apple-system, "Segoe UI", Roboto, sans-serif; }
  main { max-width: 22rem; }
  h1 { margin: 0 0 .5rem; font-size: 1.2rem; }
  .hint { color: #8b93a7; font-size: .85rem; }
  .error { color: #ffd7d7; font-size: .85rem; }
  form { display: flex; gap: .5rem; margin-top: 1rem; }
  input { flex: 1; min-width: 0; padding: .5rem .6rem; border: 1px solid #2a2f3a;
          border-radius: .4rem; background: #181c24; color: #e6e9ef; }
  button { padding: .5rem .9rem; border: 0; border-radius: .4rem; background: #2b5bdc;
           color: #fff; font-weight: 600; }
</style>
</head>
<body>
<main>
<h1>Access token required</h1>
<p class="hint">This dashboard is protected by <code>FINANCE_AGENT_DASH_TOKEN</code>.</p>
{{if .Wrong}}<p class="error">Wrong token, try again.</p>{{end}}
<form method="post" action="/">
<label class="hint" for="token">Access token</label>
<input id="token" name="token" type="password" autocomplete="current-password" required autofocus>
<button type="submit">Enter</button>
</form>
</main>
</body>
</html>
`))
