package web

import (
	"fmt"
	"net/http"
	"sync/atomic"
)

// EventsPath is the server-sent-events endpoint of the page. The page holds one
// open stream and reloads itself when a refresh event arrives.
const EventsPath = "/events"

// versionSignals is the single-listener channel of the data version bumps. Its
// buffer keeps the writer non-blocking: a slow or absent listener loses the
// signal instead of delaying the write that produced it.
const versionBuffer = 8

// currentVersion is the version of the data the page renders. It is bumped by
// every writer of the serve process (the notification webhook, the Gmail
// scheduler), so an open page knows the data changed.
var currentVersion atomic.Int64

// versionSignals delivers the bumps to the event stream listener.
var versionSignals = make(chan int64, versionBuffer)

// SetVersion records n as the current data version and wakes the listener. The
// scheduler uses it as its version-bump hook.
func SetVersion(n int64) {
	currentVersion.Store(n)
	notifyVersion(n)
}

// BumpVersion increments the data version and wakes the listener, returning the
// version it stored. The in-process writers that do not track a version of their
// own (the notification webhook) call this.
func BumpVersion() int64 {
	n := currentVersion.Add(1)
	notifyVersion(n)
	return n
}

// notifyVersion hands n to the listener without ever blocking.
func notifyVersion(n int64) {
	select {
	case versionSignals <- n:
	default:
		// The listener is slow or absent: drop the signal. The next page load
		// reads the current version anyway, and the event stream is only a
		// convenience on top of the reload.
	}
}

// EventsHandler serves GET EventsPath.
//
// The stream starts with the current version, then waits for one data change:
// it answers it with a refresh event and closes, and the browser's EventSource
// reconnects on its own. A bump that arrived before the connection is delivered
// too, so a page opened right after a write still reloads.
func EventsHandler() http.Handler {
	return http.HandlerFunc(serveEvents)
}

func serveEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "event stream not supported by this server", http.StatusInternalServerError)
		return
	}

	header := w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("Cache-Control", "no-cache")
	header.Set("Connection", "keep-alive")
	// Reverse proxies must not buffer the stream, or the page never reloads.
	header.Set("X-Accel-Buffering", "no")

	fmt.Fprintf(w, "event: version\ndata: %d\n\n", currentVersion.Load())
	flusher.Flush()

	select {
	case <-r.Context().Done():
		return
	case version := <-versionSignals:
		fmt.Fprintf(w, "event: refresh\ndata: %d\n\n", version)
		flusher.Flush()
	}
}
