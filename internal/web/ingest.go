package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"finance-agent/internal/store"
)

// IngestPath is the Android notification webhook served by "finance-agent
// serve", on the same port as the web view.
const IngestPath = "/v1/notifications"

// IngestEnvToken is the environment variable that holds the webhook bearer
// token. When it is unset the endpoint answers 503 and the web view keeps
// working.
const IngestEnvToken = "FINANCE_AGENT_INGEST_TOKEN"

// Limits and defaults of the webhook. The payload is intentionally small and
// dumb: ingestion stores the notification text and leaves parsing to analyze.
const (
	maxIngestBodyBytes   = 32 * 1024
	maxIngestFieldBytes  = 8 * 1024
	defaultDedupCapacity = 5000
	defaultDedupTTL      = time.Hour
	defaultMaxClockDrift = 10 * time.Minute
	defaultRateLimit     = 20
	defaultRateWindow    = time.Minute
	// eventIDBytes is how much of the event key digest becomes the message ID.
	eventIDBytes = 8
	// minuteBucketMillis buckets the derived event key by minute.
	minuteBucketMillis = 60000
	// maxRateBuckets bounds the per-IP limiter map when many clients appear.
	maxRateBuckets = 1024
)

// IngestDeps are the inputs of the notification webhook.
type IngestDeps struct {
	// DataDir is the directory of the messages.json store written by the
	// webhook and read by analyze.
	DataDir string
	// Messages stores the accepted notification when the database is the
	// source of truth. Nil appends to the JSON store of DataDir, which keeps the
	// file mode working unchanged.
	Messages MessageSink
	// Token is the bearer token read from IngestEnvToken. Empty disables the
	// endpoint (503).
	Token string
	// Now is the clock used for dedup, rate limiting and the default
	// posted_at. Defaults to time.Now.
	Now func() time.Time
	// RateLimit is the accepted requests per RateWindow and IP. 0 uses 20.
	RateLimit int
	// RateWindow is the rate-limit refill window. 0 uses one minute.
	RateWindow time.Duration
	// DedupCapacity is how many event keys are remembered. 0 uses 5000.
	DedupCapacity int
	// DedupTTL is how long an event key counts as seen. 0 uses one hour.
	DedupTTL time.Duration
	// MaxDrift is the accepted distance between posted_at and the server
	// clock. 0 uses ten minutes.
	MaxDrift time.Duration
}

// MessageSink is the database half of the webhook. db.Store satisfies it, so a
// deployment with DATABASE_URL or FINANCE_AGENT_DB_PATH stores the notification
// in that database instead of messages.json. MessageExists is the cross-restart
// duplicate check: the primary key of the table backs it up when the lookup
// misses.
type MessageSink interface {
	MessageExists(ctx context.Context, id string) bool
	UpsertMessage(ctx context.Context, msg store.Message) error
}

// IngestHandler returns the http.Handler of POST IngestPath. Every accepted
// notification is appended to the messages.json store, so a later run of
// "finance-agent analyze" reads it without any extra extraction step here.
func IngestHandler(deps IngestDeps) http.Handler {
	now := deps.Now
	if now == nil {
		now = time.Now
	}
	h := &ingestHandler{
		dataDir:  deps.DataDir,
		messages: deps.Messages,
		token:    deps.Token,
		now:      now,
		maxDrift: deps.MaxDrift,
		limiter:  newRateLimiter(deps.RateLimit, deps.RateWindow),
		dedup:    newDedupCache(deps.DedupCapacity, deps.DedupTTL),
	}
	if h.maxDrift <= 0 {
		h.maxDrift = defaultMaxClockDrift
	}
	return h
}

// ingestHandler is the webhook state: the token, the dedup LRU and the
// per-IP rate limiter. The state lives for the process lifetime because the
// handler is built once by serve. storeMu serializes the dedup check with the
// store append, because MergeMessages is a read-modify-write of one file and
// the http server serves requests concurrently.
type ingestHandler struct {
	dataDir  string
	messages MessageSink
	token    string
	now      func() time.Time
	maxDrift time.Duration
	dedup    *dedupCache
	limiter  *rateLimiter
	storeMu  sync.Mutex
}

// ingestSuccess and ingestError are the two JSON shapes of the webhook: a
// success always carries dup, an error always carries the message.
type ingestSuccess struct {
	OK  bool `json:"ok"`
	Dup bool `json:"dup"`
}

type ingestError struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

// notification is the accepted JSON payload. Unknown fields are ignored by
// encoding/json; posted_at is a pointer so an absent value defaults to the
// server clock while an explicit 0 is still validated.
type notification struct {
	AppPackage string `json:"app_package"`
	Title      string `json:"title"`
	Text       string `json:"text"`
	PostedAt   *int64 `json:"posted_at"`
	EventID    string `json:"event_id"`
}

func (h *ingestHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	now := h.now()

	if !h.limiter.allow(clientIP(r), now) {
		writeIngestJSON(w, http.StatusTooManyRequests, ingestError{Error: "rate limit exceeded"})
		return
	}
	if h.token == "" {
		writeIngestJSON(w, http.StatusServiceUnavailable, ingestError{
			Error: "ingest disabled: " + IngestEnvToken + " not set",
		})
		return
	}
	if !h.authorized(r) {
		writeIngestJSON(w, http.StatusUnauthorized, ingestError{Error: "unauthorized"})
		return
	}

	data, err := readBody(w, r)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeIngestJSON(w, http.StatusRequestEntityTooLarge, ingestError{Error: "payload too large"})
			return
		}
		writeIngestJSON(w, http.StatusBadRequest, ingestError{Error: "read body: " + err.Error()})
		return
	}

	var payload notification
	if err := json.Unmarshal(data, &payload); err != nil {
		writeIngestJSON(w, http.StatusBadRequest, ingestError{Error: "invalid JSON: " + err.Error()})
		return
	}

	appPackage := strings.TrimSpace(payload.AppPackage)
	if appPackage == "" {
		writeIngestJSON(w, http.StatusBadRequest, ingestError{Error: "app_package is required"})
		return
	}
	title := truncateUTF8(payload.Title, maxIngestFieldBytes)
	text := truncateUTF8(payload.Text, maxIngestFieldBytes)

	postedAt := now.UnixMilli()
	if payload.PostedAt != nil {
		postedAt = *payload.PostedAt
	}
	if drift := now.Sub(time.UnixMilli(postedAt)); drift > h.maxDrift || drift < -h.maxDrift {
		writeIngestJSON(w, http.StatusBadRequest, ingestError{
			Error: "posted_at is outside the allowed " + h.maxDrift.String() + " window",
		})
		return
	}

	key := eventKey(payload.EventID, appPackage, title, text, postedAt)

	h.storeMu.Lock()
	if h.dedup.seen(key, now) {
		h.storeMu.Unlock()
		writeIngestJSON(w, http.StatusOK, ingestSuccess{OK: true, Dup: true})
		return
	}
	message := store.Message{
		ID:       messageID(key),
		From:     "android:" + appPackage,
		Subject:  title,
		BodyText: text,
		Date:     time.UnixMilli(postedAt).UTC(),
	}
	duplicate := false
	if h.messages != nil {
		// A retry after a restart: the database already has the message, so the
		// request is a duplicate even with an empty in-memory cache.
		duplicate = h.messages.MessageExists(r.Context(), message.ID)
		if !duplicate {
			err = h.messages.UpsertMessage(r.Context(), message)
		}
	} else {
		err = store.New(h.dataDir).MergeMessages([]store.Message{message})
	}
	if err == nil {
		h.dedup.add(key, now)
	}
	h.storeMu.Unlock()

	if err != nil {
		writeIngestJSON(w, http.StatusInternalServerError, ingestError{Error: "store notification: " + err.Error()})
		return
	}
	if duplicate {
		writeIngestJSON(w, http.StatusOK, ingestSuccess{OK: true, Dup: true})
		return
	}

	// The store changed: wake the open page through the event stream. A dup
	// returned above never reaches this point, so only real writes reload it.
	BumpVersion()

	writeIngestJSON(w, http.StatusOK, ingestSuccess{OK: true})
}

// authorized checks the bearer token in constant time. A missing or
// non-bearer header never matches.
func (h *ingestHandler) authorized(r *http.Request) bool {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	token = strings.TrimSpace(token)
	return subtle.ConstantTimeCompare([]byte(token), []byte(h.token)) == 1
}

// readBody reads at most maxIngestBodyBytes and reports a larger body as
// *http.MaxBytesError.
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	return io.ReadAll(http.MaxBytesReader(w, r.Body, maxIngestBodyBytes))
}

// writeIngestJSON writes one JSON answer.
func writeIngestJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// eventKey is the dedup key: the client event_id when present, otherwise a
// deterministic digest of the notification fields bucketed by minute.
func eventKey(eventID, appPackage, title, text string, postedAt int64) string {
	if key := strings.TrimSpace(eventID); key != "" {
		return key
	}
	digest := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%d", appPackage, title, text, postedAt/minuteBucketMillis)))
	return hex.EncodeToString(digest[:])
}

// messageID derives the stored message ID from the event key, so an accepted
// event always maps to the same store entry.
func messageID(key string) string {
	digest := sha256.Sum256([]byte(key))
	return "notif-" + hex.EncodeToString(digest[:eventIDBytes])
}

// truncateUTF8 cuts s to at most max bytes without splitting a rune.
func truncateUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := s[:max]
	for !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}

// clientIP is the remote host of the request, used as the rate-limit key.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// dedupCache is a small LRU of seen event keys with their first-seen time.
// Only keys seen within ttl count as duplicates; the oldest entry is evicted
// once capacity is reached.
type dedupCache struct {
	mu       sync.Mutex
	capacity int
	ttl      time.Duration
	entries  map[string]time.Time
	order    []string
}

func newDedupCache(capacity int, ttl time.Duration) *dedupCache {
	if capacity <= 0 {
		capacity = defaultDedupCapacity
	}
	if ttl <= 0 {
		ttl = defaultDedupTTL
	}
	return &dedupCache{
		capacity: capacity,
		ttl:      ttl,
		entries:  make(map[string]time.Time, capacity),
	}
}

// seen reports whether key was already accepted within ttl and refreshes its
// LRU position.
func (c *dedupCache) seen(key string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	at, ok := c.entries[key]
	if !ok {
		return false
	}
	if now.Sub(at) > c.ttl {
		c.removeLocked(key)
		return false
	}
	c.touchLocked(key)
	return true
}

// add records key as seen, updating its timestamp and LRU position.
func (c *dedupCache) add(key string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.entries[key]; ok {
		c.entries[key] = now
		c.touchLocked(key)
		return
	}
	c.entries[key] = now
	c.order = append(c.order, key)
	for len(c.order) > c.capacity {
		c.removeLocked(c.order[0])
	}
}

func (c *dedupCache) removeLocked(key string) {
	delete(c.entries, key)
	for i, k := range c.order {
		if k == key {
			c.order = append(c.order[:i], c.order[i+1:]...)
			return
		}
	}
}

func (c *dedupCache) touchLocked(key string) {
	for i, k := range c.order {
		if k != key {
			continue
		}
		c.order = append(append(c.order[:i], c.order[i+1:]...), key)
		return
	}
}

// rateLimiter is a per-IP token bucket: capacity rateLimit, refilled over
// RateWindow. Idle buckets are dropped so a wide internet cannot grow the map
// without bound.
type rateLimiter struct {
	mu        sync.Mutex
	limit     float64
	perSecond float64
	window    time.Duration
	buckets   map[string]*tokenBucket
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	if limit <= 0 {
		limit = defaultRateLimit
	}
	if window <= 0 {
		window = defaultRateWindow
	}
	return &rateLimiter{
		limit:     float64(limit),
		perSecond: float64(limit) / window.Seconds(),
		window:    window,
		buckets:   make(map[string]*tokenBucket),
	}
}

// allow consumes one token of ip's bucket and reports whether the request may
// proceed.
func (l *rateLimiter) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.buckets) >= maxRateBuckets {
		l.pruneLocked(now)
	}

	bucket, ok := l.buckets[ip]
	if !ok {
		if len(l.buckets) >= maxRateBuckets {
			l.evictOldestLocked()
		}
		bucket = &tokenBucket{tokens: l.limit, last: now}
		l.buckets[ip] = bucket
	}
	if elapsed := now.Sub(bucket.last).Seconds(); elapsed > 0 {
		bucket.tokens = math.Min(l.limit, bucket.tokens+elapsed*l.perSecond)
		bucket.last = now
	}
	if bucket.tokens < 1 {
		return false
	}
	bucket.tokens--
	return true
}

// pruneLocked drops buckets that would be full again after a refill window.
func (l *rateLimiter) pruneLocked(now time.Time) {
	for ip, bucket := range l.buckets {
		if now.Sub(bucket.last) > l.window && bucket.tokens >= l.limit {
			delete(l.buckets, ip)
		}
	}
}

// evictOldestLocked keeps the bucket map bounded when every client is active:
// the least recently used IP loses its bucket and starts fresh on its next
// request.
func (l *rateLimiter) evictOldestLocked() {
	var oldestIP string
	var oldest time.Time
	for ip, bucket := range l.buckets {
		if oldestIP == "" || bucket.last.Before(oldest) {
			oldestIP, oldest = ip, bucket.last
		}
	}
	delete(l.buckets, oldestIP)
}

// NewMux combines the web view, the notification webhook, the Gmail connect
// routes and the event stream on one handler and one port. The web view keeps
// serving every other path, so the existing read-only page is unchanged.
//
// dashToken is the dashboard access token: the page and the event stream sit
// behind DashGate, while the webhook and the connect routes keep their own
// bearer gate. Every response also carries SecurityHeaders.
func NewMux(page, ingest, connect http.Handler, dashToken string) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/", DashGate(dashToken, page))
	mux.Handle("POST "+IngestPath, ingest)
	mux.Handle("GET "+ConnectPath, connect)
	mux.Handle("GET "+ConnectCallbackPath, connect)
	mux.Handle("GET "+EventsPath, DashGate(dashToken, EventsHandler()))
	return SecurityHeaders(mux)
}
