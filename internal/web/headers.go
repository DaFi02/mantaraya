package web

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"net/http"
)

// nonceBytes is the entropy of one Content-Security-Policy nonce.
const nonceBytes = 16

// nonceKey is the request-context key of the CSP nonce.
type nonceKey struct{}

// SecurityHeaders adds the hardening headers every response carries: a
// Content-Security-Policy that allows only inline styles and the nonce-bearing
// inline script, nosniff and frame denial.
func SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nonce := newNonce()
		header := w.Header()
		header.Set("Content-Security-Policy", cspFor(nonce))
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), nonceKey{}, nonce)))
	})
}

// cspFor builds the policy of one response. connect-src is spelled out because
// it falls back to default-src, and the page opens the /events stream: with
// 'none' the live refresh would be blocked. form-action is spelled out for the
// same reason from the other side: the access-token form is the only way into a
// closed dashboard, so its same-origin submission must not depend on how a
// browser treats a missing form-action.
func cspFor(nonce string) string {
	return "default-src 'none'; style-src 'unsafe-inline'; script-src 'nonce-" + nonce +
		"'; connect-src 'self'; form-action 'self'"
}

// nonceFor returns the nonce of the response. A handler mounted without
// SecurityHeaders (a test, an embedder) gets a fresh nonce and installs the
// matching policy itself, so the inline script is never served blocked.
func nonceFor(w http.ResponseWriter, r *http.Request) string {
	if nonce, ok := r.Context().Value(nonceKey{}).(string); ok && nonce != "" {
		return nonce
	}
	nonce := newNonce()
	if w.Header().Get("Content-Security-Policy") == "" {
		w.Header().Set("Content-Security-Policy", cspFor(nonce))
	}
	return nonce
}

// newNonce returns a fresh random nonce. crypto/rand never fails: a broken
// system entropy source crashes the process, so a predictable nonce cannot be
// served. The encoding is base64url, which the CSP nonce grammar accepts and
// html/template leaves unescaped, so the header and the attribute match
// byte for byte.
func newNonce() string {
	buf := make([]byte, nonceBytes)
	_, _ = rand.Read(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}
