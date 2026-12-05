// Package gmail connects to the user's Gmail account with OAuth2 and turns
// messages into store.Message values.
//
// Authentication accepts two credentials file layouts. Google's downloaded
// desktop client JSON wraps the client id and secret in an "installed" (or
// "web") object and needs the OAuth2 "desktop" consent flow: the consent
// screen redirects to a loopback listener and the resulting token is cached on
// disk so later commands only refresh it. A flat pre-authorized file carries
// client_id, client_secret and refresh_token as root keys, so it skips the
// browser flow entirely and refreshes access tokens from the refresh token on
// demand.
package gmail

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
	gmailapi "google.golang.org/api/gmail/v1"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"

	"finance-agent/internal/store"
)

// Scope is the only Gmail scope finance-agent requests. gmail.readonly is
// needed because gmail.metadata hides message bodies, which the expense
// analysis requires.
const Scope = "https://www.googleapis.com/auth/gmail.readonly"

// maxPageSize is the largest page size users.messages.list accepts.
const maxPageSize = 500

// tokenFileMode keeps the cached OAuth2 token private to the user.
const tokenFileMode os.FileMode = 0o600

// Login runs the OAuth2 desktop consent flow and stores the resulting token at
// tokenPath. The consent URL is printed to stderr for the user to open; the
// redirect target is a loopback listener, so the authorization code never
// leaves the machine.
//
// A flat pre-authorized credentials file already carries the refresh token, so
// for that layout Login only validates the file: no browser, no network call
// and no token file.
func Login(ctx context.Context, credentialsPath, tokenPath string) error {
	data, shape, err := loadCredentials(credentialsPath)
	if err != nil {
		return err
	}
	if shape == shapeFlat {
		_, _, _, err := loadFlatCredentials(credentialsPath, data)
		return err
	}

	cfg, err := loadOAuthConfig(credentialsPath, data)
	if err != nil {
		return err
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("gmail: listen for oauth callback: %w", err)
	}
	defer ln.Close()
	cfg.RedirectURL = "http://" + ln.Addr().String()

	state, err := randomState()
	if err != nil {
		return err
	}
	results := make(chan callbackResult, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case q.Get("state") != state:
			http.Error(w, "state mismatch", http.StatusBadRequest)
			reportCallback(results, callbackResult{err: errors.New("oauth state mismatch")})
		case q.Get("error") != "":
			http.Error(w, "authorization failed", http.StatusBadRequest)
			reportCallback(results, callbackResult{err: fmt.Errorf("oauth authorization failed: %s", q.Get("error"))})
		default:
			fmt.Fprintln(w, "Authenticated. You can close this window.")
			reportCallback(results, callbackResult{code: q.Get("code")})
		}
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	defer srv.Close()

	// AccessTypeOffline makes Google return a refresh token, which is what lets
	// later commands reuse the cached token instead of asking for consent again.
	fmt.Fprintf(os.Stderr, "gmail: open this URL in a browser to authorize:\n%s\n",
		cfg.AuthCodeURL(state, oauth2.AccessTypeOffline))

	var code string
	select {
	case <-ctx.Done():
		return ctx.Err()
	case res := <-results:
		if res.err != nil {
			return fmt.Errorf("gmail: %w", res.err)
		}
		code = res.code
	}
	if code == "" {
		return errors.New("gmail: oauth callback returned no authorization code")
	}

	tok, err := cfg.Exchange(ctx, code)
	if err != nil {
		return fmt.Errorf("gmail: exchange authorization code: %w", err)
	}
	return saveToken(tokenPath, tok)
}

// callbackResult is the outcome the loopback handler sends back to Login.
type callbackResult struct {
	code string
	err  error
}

// reportCallback hands res to Login without blocking when Login already left.
func reportCallback(results chan<- callbackResult, res callbackResult) {
	select {
	case results <- res:
	default:
	}
}

// randomState returns the anti-CSRF state value for the consent request.
func randomState() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("gmail: generate oauth state: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// Auth returns an HTTP client authorized for the Gmail API. It reuses the
// token cached at tokenPath, refreshing it when it expired, and runs Login when
// no token has been stored yet. A flat pre-authorized credentials file without a
// cached token refreshes its access token from the refresh token of the file
// whenever the Gmail API needs one.
func Auth(ctx context.Context, credentialsPath, tokenPath string) (*http.Client, error) {
	data, shape, err := loadCredentials(credentialsPath)
	if err != nil {
		return nil, err
	}

	// The token file is the freshest grant whichever layout the credentials use:
	// the browser connect flow of "serve" writes it, and the next scheduler tick
	// has to pick it up without a restart. The flat refresh token stays the
	// fallback, so a deployment that only ships the pre-authorized file keeps
	// working.
	tok, err := loadToken(tokenPath)
	if err != nil {
		return nil, err
	}
	if shape == shapeFlat && (tok == nil || tok.RefreshToken == "") {
		return flatClient(ctx, credentialsPath, data)
	}

	cfg, err := authConfig(credentialsPath, data, shape)
	if err != nil {
		return nil, err
	}
	if tok == nil {
		if err := Login(ctx, credentialsPath, tokenPath); err != nil {
			return nil, err
		}
		if tok, err = loadToken(tokenPath); err != nil {
			return nil, err
		}
	}

	// TokenSource refreshes an expired token; Token() forces that refresh now
	// instead of at the first API call, so the refreshed token gets persisted.
	fresh, err := cfg.TokenSource(ctx, tok).Token()
	if err != nil {
		return nil, fmt.Errorf("gmail: refresh token: %w", err)
	}
	if fresh.AccessToken != tok.AccessToken {
		if err := saveToken(tokenPath, fresh); err != nil {
			return nil, err
		}
	}
	return oauth2.NewClient(ctx, oauth2.StaticTokenSource(fresh)), nil
}

// Client returns a Gmail service backed by the cached token at tokenPath,
// running Login when the file is missing.
func Client(ctx context.Context, credentialsPath, tokenPath string) (*gmailapi.Service, error) {
	httpClient, err := Auth(ctx, credentialsPath, tokenPath)
	if err != nil {
		return nil, err
	}
	svc, err := gmailapi.NewService(ctx, option.WithHTTPClient(httpClient))
	if err != nil {
		return nil, fmt.Errorf("gmail: create service: %w", err)
	}
	return svc, nil
}

// credentialsShape names the accepted credentials file layouts.
type credentialsShape int

const (
	// shapeGoogle is Google's downloaded client JSON, which wraps the client id
	// and secret in an "installed" (or "web") object.
	shapeGoogle credentialsShape = iota
	// shapeFlat is the pre-authorized layout: client_id, client_secret and
	// refresh_token as root keys, with no wrapper.
	shapeFlat
)

// googleCredentialsProbe reports only which wrapper key a credentials file
// uses, so the layout is detected without decoding the secret values.
type googleCredentialsProbe struct {
	Installed json.RawMessage `json:"installed"`
	Web       json.RawMessage `json:"web"`
}

// flatCredentials is the pre-authorized credentials layout.
type flatCredentials struct {
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	RefreshToken string `json:"refresh_token"`
}

// loadCredentials reads the credentials file and reports which layout it uses.
// Both layouts share the same file name, so the caller needs the shape before
// interpreting the content it gets back.
func loadCredentials(credentialsPath string) ([]byte, credentialsShape, error) {
	data, err := os.ReadFile(credentialsPath)
	if err != nil {
		return nil, shapeGoogle, fmt.Errorf("gmail: read credentials %s: %w", credentialsPath, err)
	}
	var probe googleCredentialsProbe
	if err := json.Unmarshal(data, &probe); err != nil {
		return nil, shapeGoogle, fmt.Errorf("gmail: parse credentials %s: %w", credentialsPath, err)
	}
	if len(probe.Installed) > 0 || len(probe.Web) > 0 {
		return data, shapeGoogle, nil
	}
	return data, shapeFlat, nil
}

// loadFlatCredentials decodes and validates the pre-authorized layout in data,
// the already-read content of credentialsPath. Google needs all three fields to
// refresh an access token, so each of them must be present and non-empty.
func loadFlatCredentials(credentialsPath string, data []byte) (clientID, clientSecret, refreshToken string, err error) {
	var flat flatCredentials
	if err := json.Unmarshal(data, &flat); err != nil {
		return "", "", "", fmt.Errorf("gmail: parse credentials %s: %w", credentialsPath, err)
	}
	for _, field := range []struct{ name, value string }{
		{"client_id", flat.ClientID},
		{"client_secret", flat.ClientSecret},
		{"refresh_token", flat.RefreshToken},
	} {
		if strings.TrimSpace(field.value) == "" {
			return "", "", "", fmt.Errorf("gmail: credentials %s: %q is required", credentialsPath, field.name)
		}
	}
	return flat.ClientID, flat.ClientSecret, flat.RefreshToken, nil
}

// flatClient builds an authorized HTTP client from a pre-authorized credentials
// file. The config deliberately carries no scopes, so Google keeps the scopes
// the refresh token was originally granted, which may be broader than Scope.
// The token source refreshes on demand, at the first Gmail API call.
func flatClient(ctx context.Context, credentialsPath string, data []byte) (*http.Client, error) {
	clientID, clientSecret, refreshToken, err := loadFlatCredentials(credentialsPath, data)
	if err != nil {
		return nil, err
	}
	cfg := &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		Endpoint:     google.Endpoint,
	}
	return oauth2.NewClient(ctx, cfg.TokenSource(ctx, &oauth2.Token{RefreshToken: refreshToken})), nil
}

// authConfig builds the config that refreshes a cached token. The flat layout
// carries the client id and secret as root keys, so it cannot go through
// google.ConfigFromJSON; its config deliberately requests no scopes, so a
// refreshed token keeps the scopes it was originally granted.
func authConfig(credentialsPath string, data []byte, shape credentialsShape) (*oauth2.Config, error) {
	if shape == shapeGoogle {
		return loadOAuthConfig(credentialsPath, data)
	}
	clientID, clientSecret, _, err := loadFlatCredentials(credentialsPath, data)
	if err != nil {
		return nil, err
	}
	return &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		Endpoint:     google.Endpoint,
	}, nil
}

// loadOAuthConfig parses Google's downloaded desktop client JSON in data, the
// already-read content of credentialsPath.
func loadOAuthConfig(credentialsPath string, data []byte) (*oauth2.Config, error) {
	return configFromJSON(credentialsPath, data, []string{Scope})
}

// configFromJSON parses Google's downloaded client JSON in data for the given
// scopes.
func configFromJSON(credentialsPath string, data []byte, scopes []string) (*oauth2.Config, error) {
	cfg, err := google.ConfigFromJSON(data, scopes...)
	if err != nil {
		return nil, fmt.Errorf("gmail: parse credentials %s: %w", credentialsPath, err)
	}
	return cfg, nil
}

// loadToken reads the cached token. A missing file returns (nil, nil), which
// is the normal state before the first login.
func loadToken(tokenPath string) (*oauth2.Token, error) {
	data, err := os.ReadFile(tokenPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("gmail: read token %s: %w", tokenPath, err)
	}
	var tok oauth2.Token
	if err := json.Unmarshal(data, &tok); err != nil {
		return nil, fmt.Errorf("gmail: decode token %s: %w", tokenPath, err)
	}
	return &tok, nil
}

// saveToken writes tok to tokenPath with 0600 permissions, replacing any
// previous token atomically.
func saveToken(tokenPath string, tok *oauth2.Token) error {
	data, err := json.MarshalIndent(tok, "", "  ")
	if err != nil {
		return fmt.Errorf("gmail: encode token: %w", err)
	}
	return writeTokenFile(tokenPath, data)
}

// writeTokenFile replaces tokenPath with data using a temporary file in the same
// directory and a rename, so readers never observe a half-written token.
func writeTokenFile(tokenPath string, data []byte) error {
	dir := filepath.Dir(tokenPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("gmail: create token dir %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".token-*.tmp")
	if err != nil {
		return fmt.Errorf("gmail: create temp token file in %s: %w", dir, err)
	}
	tmpName := tmp.Name()
	committed := false
	defer func() {
		if !committed {
			os.Remove(tmpName)
		}
	}()

	if err := tmp.Chmod(tokenFileMode); err != nil {
		tmp.Close()
		return fmt.Errorf("gmail: set token permissions: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("gmail: write temp token file %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("gmail: close temp token file %s: %w", tmpName, err)
	}
	if err := os.Rename(tmpName, tokenPath); err != nil {
		return fmt.Errorf("gmail: replace %s: %w", tokenPath, err)
	}
	committed = true
	return nil
}

// Fetch returns the messages received since the given time, as at most
// maxResults messages (0 means no limit). Header and body extraction mirrors
// what the expense analysis needs.
func Fetch(ctx context.Context, svc *gmailapi.Service, since time.Time, maxResults int64) ([]store.Message, error) {
	return FetchWithOptions(ctx, svc, since, FetchOptions{MaxResults: int(maxResults)})
}

// defaultPause is the standard wait after each successful message get. A get
// costs 5 quota units against Gmail's 6000 units per minute budget, so 600ms
// spacing keeps a fetch at roughly 100 gets per minute, inside the limit.
const defaultPause = 600 * time.Millisecond

// rateLimitBackoff is the wait before each retry of a rate-limited message get.
// Once the retries run out the message is skipped with a warning, so one
// unlucky message does not throw away the messages already fetched.
var rateLimitBackoff = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second}

// FetchOptions tunes FetchWithOptions. Its zero value is the safe default: no
// limit, the default pacing, no known IDs, real waits and no warnings.
type FetchOptions struct {
	// MaxResults caps how many new messages are fetched, 0 means no limit.
	MaxResults int
	// Pause is the wait after each successful message get. Zero or negative
	// uses defaultPause.
	Pause time.Duration
	// KnownIDs holds the message IDs the store already contains. Those
	// messages are skipped without a get request, which makes a repeated
	// fetch cheap and keeps a partially fetched window resumable.
	KnownIDs map[string]bool
	// Sleep performs the pacing and backoff waits. Nil uses time.Sleep.
	Sleep func(time.Duration)
	// Warnf receives one message per skipped message. Nil disables warnings.
	Warnf func(format string, args ...any)
	// Stats, when non-nil, receives the counts of skipped and dropped messages.
	Stats *FetchStats
}

// FetchStats reports what a fetch did with the messages it did not return.
type FetchStats struct {
	// Skipped counts the messages whose ID was already known.
	Skipped int
	// Errors counts the messages dropped after the rate-limit retries ran out.
	Errors int
}

// FetchWithOptions returns the messages received since the given time that the
// store does not have yet.
//
// Each message get is followed by a pause so a large window stays inside
// Gmail's per-user quota. When Gmail rejects a get for exceeding the quota the
// call is retried after 5s, 10s and 20s; if it still fails the message is
// skipped with a warning and the remaining messages are fetched, so the run
// keeps its partial progress. Every other error, including a non-rate-limit
// 401/403, aborts the fetch as before.
func FetchWithOptions(ctx context.Context, svc *gmailapi.Service, since time.Time, opts FetchOptions) ([]store.Message, error) {
	sleep := opts.Sleep
	if sleep == nil {
		sleep = time.Sleep
	}
	pause := opts.Pause
	if pause <= 0 {
		pause = defaultPause
	}
	stats := opts.Stats
	if stats == nil {
		stats = &FetchStats{}
	}
	warn := opts.Warnf
	if warn == nil {
		warn = func(string, ...any) {}
	}

	query := fmt.Sprintf("after:%d", since.Unix())
	messages := make([]store.Message, 0)
	pageToken := ""
	for {
		pageSize := int64(maxPageSize)
		if opts.MaxResults > 0 {
			remaining := int64(opts.MaxResults) - int64(len(messages))
			if remaining <= 0 {
				break
			}
			if remaining < pageSize {
				pageSize = remaining
			}
		}

		call := svc.Users.Messages.List("me").Q(query).MaxResults(pageSize).Context(ctx)
		if pageToken != "" {
			call = call.PageToken(pageToken)
		}
		page, err := call.Do()
		if err != nil {
			return nil, fmt.Errorf("gmail: list messages: %w", err)
		}

		for _, ref := range page.Messages {
			if opts.MaxResults > 0 && len(messages) >= opts.MaxResults {
				break
			}
			if opts.KnownIDs[ref.Id] {
				stats.Skipped++
				continue
			}
			msg, err := getMessage(ctx, svc, ref.Id, sleep)
			if err != nil {
				if !isRateLimit(err) {
					return nil, fmt.Errorf("gmail: get message %s: %w", ref.Id, err)
				}
				stats.Errors++
				warn("skipping message %s after %d rate-limit retries: %v", ref.Id, len(rateLimitBackoff), err)
				continue
			}
			messages = append(messages, toStoreMessage(msg))
			sleep(pause)
		}

		pageToken = page.NextPageToken
		if pageToken == "" {
			break
		}
	}
	return messages, nil
}

// getMessage fetches one message, waiting out a rate-limit rejection with the
// backoff and returning the last error once the retries run out. Any other
// error is returned immediately, without a retry.
func getMessage(ctx context.Context, svc *gmailapi.Service, id string, sleep func(time.Duration)) (*gmailapi.Message, error) {
	for attempt := 0; ; attempt++ {
		msg, err := svc.Users.Messages.Get("me", id).Format("full").Context(ctx).Do()
		if err == nil {
			return msg, nil
		}
		if !isRateLimit(err) || attempt >= len(rateLimitBackoff) {
			return nil, err
		}
		sleep(rateLimitBackoff[attempt])
	}
}

// isRateLimit reports whether err is Gmail rejecting a request for exceeding a
// quota: HTTP 429, or a 403 whose reason names a rate limit. Other 401/403
// responses, such as invalid credentials, must never be retried.
func isRateLimit(err error) bool {
	var apiErr *googleapi.Error
	if !errors.As(err, &apiErr) {
		return false
	}
	if apiErr.Code == http.StatusTooManyRequests {
		return true
	}
	if apiErr.Code != http.StatusForbidden {
		return false
	}
	for _, item := range apiErr.Errors {
		if strings.Contains(strings.ToLower(item.Reason), "ratelimit") {
			return true
		}
	}
	return strings.Contains(strings.ToLower(apiErr.Body), "ratelimit")
}

// toStoreMessage extracts the fields finance-agent stores from an API message.
func toStoreMessage(msg *gmailapi.Message) store.Message {
	out := store.Message{
		ID:       msg.Id,
		ThreadID: msg.ThreadId,
		BodyText: ParseBody(msg),
	}
	if msg.Payload != nil {
		for _, header := range msg.Payload.Headers {
			switch strings.ToLower(header.Name) {
			case "from":
				out.From = header.Value
			case "subject":
				out.Subject = header.Value
			case "date":
				out.Date = parseDate(header.Value)
			}
		}
	}
	if out.Date.IsZero() && msg.InternalDate > 0 {
		out.Date = time.UnixMilli(msg.InternalDate).UTC()
	}
	return out
}

// parseDate parses a Date header, tolerating the odd formats mail clients use.
func parseDate(raw string) time.Time {
	t, err := mail.ParseDate(strings.TrimSpace(raw))
	if err != nil {
		return time.Time{}
	}
	return t
}

// ParseBody returns the plain text body of msg. It walks the MIME tree,
// preferring the first text/plain part and falling back to the text of the
// first text/html part with its tags removed. Attachments are ignored.
func ParseBody(msg *gmailapi.Message) string {
	if msg == nil || msg.Payload == nil {
		return ""
	}
	var plain, markup string
	collectBodies(msg.Payload, &plain, &markup)
	if strings.TrimSpace(plain) != "" {
		return plain
	}
	if strings.TrimSpace(markup) != "" {
		return htmlToText(markup)
	}
	return ""
}

// collectBodies records the first text/plain and first text/html bodies found
// below part.
func collectBodies(part *gmailapi.MessagePart, plain, markup *string) {
	if part == nil {
		return
	}
	if len(part.Parts) > 0 {
		for _, child := range part.Parts {
			collectBodies(child, plain, markup)
		}
		return
	}
	if part.Filename != "" {
		// A named part is an attachment, never the message body.
		return
	}
	if part.Body == nil {
		return
	}
	decoded, ok := decodeBase64URL(part.Body.Data)
	if !ok {
		return
	}
	text := string(decoded)
	switch mediaType(part.MimeType) {
	case "text/plain":
		if *plain == "" {
			*plain = text
		}
	case "text/html":
		if *markup == "" {
			*markup = text
		}
	}
}

// mediaType returns the bare MIME type of a part, dropping parameters such as
// charset.
func mediaType(raw string) string {
	if mt, _, err := mime.ParseMediaType(raw); err == nil {
		return mt
	}
	return strings.ToLower(strings.TrimSpace(strings.SplitN(raw, ";", 2)[0]))
}

// decodeBase64URL decodes the base64url body the Gmail API returns, accepting
// both padded and unpadded input.
func decodeBase64URL(data string) ([]byte, bool) {
	if data == "" {
		return nil, false
	}
	for _, enc := range []*base64.Encoding{base64.URLEncoding, base64.RawURLEncoding} {
		if decoded, err := enc.DecodeString(data); err == nil {
			return decoded, true
		}
	}
	return nil, false
}

// tagPattern matches the markup removed by htmlToText.
var tagPattern = regexp.MustCompile(`<[^>]*>`)

// htmlToText is a deliberately minimal HTML-to-text conversion: drop tags,
// unescape entities, trim. Rich HTML is not the primary body anyway.
func htmlToText(markup string) string {
	return strings.TrimSpace(html.UnescapeString(tagPattern.ReplaceAllString(markup, "")))
}
