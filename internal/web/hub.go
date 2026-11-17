// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"strings"
	"sync"

	"github.com/nemesis398/sudr/internal/auth"
)

// Hub tells the open pages that something changed (spec §10).
//
// One goroutine serves one subscriber: it draws the pieces of the page,
// compares them with what it sent last and sends only what changed. Notify
// never blocks: a subscriber that is behind does not hold the others up.
type Hub struct {
	mu     sync.Mutex
	subs   map[*subscriber]struct{}
	closed bool
	render func(viewer, page, q string) map[string]string
}

// subscriber is one open page.
type subscriber struct {
	viewer string
	page   string
	// q is what the reader searched for. The list of the transcripts page
	// is the hits of the search, and the hits depend on the query.
	q string
	// wake is the signal that something changed. It holds one signal, so
	// that a subscriber that is behind reads the state when it wakes up
	// instead of collecting signals it does not need.
	wake chan struct{}
	// out carries the pieces that changed.
	out chan map[string]string
	// end is closed when the sessions of the viewer end, so that the
	// stream stops with them.
	end chan struct{}
}

// NewHub gives a hub without a drawing function. The server sets it with
// SetRender before the first page opens.
func NewHub() *Hub {
	return &Hub{subs: map[*subscriber]struct{}{}}
}

// SetRender sets the function that draws the pieces of a page. The hub is
// made before the server because the queue and the mover, which the server
// is built with, already notify it.
func (h *Hub) SetRender(f func(viewer, page, q string) map[string]string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.render = f
}

// Notify tells the subscribers that something changed.
//
// The signal is a send that does not block: a subscriber whose signal is
// already waiting gets none and reads the state when it wakes up.
func (h *Hub) Notify() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		select {
		case sub.wake <- struct{}{}:
		default:
		}
	}
}

// EndSessions closes the open pages of a person.
//
// The gate checks the session when a stream starts, and a stream runs as
// long as the tab stays open. A sign-out, a new password or switching the
// account off ends the sessions of the person at once, so the streams that
// are open end with them. The subscribers leave the hub here, so that a
// second call does not close them again.
func (h *Hub) EndSessions(person string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		if sub.viewer == person {
			close(sub.end)
			delete(h.subs, sub)
		}
	}
}

// Close ends every open stream, and a stream that opens afterwards ends at
// once. The server calls it when the shutdown starts: a stream runs as long as
// the tab stays open, and the shutdown waits for every request that runs, so
// without it one open tab would hold the stop for the whole time it may take.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for sub := range h.subs {
		close(sub.end)
		delete(h.subs, sub)
	}
}

// Subscribe gives the pieces of a page as they change. The channel is
// closed when ctx ends or when the sessions of the viewer end.
func (h *Hub) Subscribe(ctx context.Context, viewer, page, q string) <-chan map[string]string {
	sub := &subscriber{
		viewer: viewer,
		page:   page,
		q:      q,
		wake:   make(chan struct{}, 1),
		out:    make(chan map[string]string, 1),
		end:    make(chan struct{}),
	}
	h.mu.Lock()
	if h.closed {
		close(sub.end)
	} else {
		h.subs[sub] = struct{}{}
	}
	render := h.render
	h.mu.Unlock()

	go h.serve(ctx, sub, render)
	return sub.out
}

// serve is the goroutine of one subscriber.
func (h *Hub) serve(ctx context.Context, sub *subscriber, render func(string, string, string) map[string]string) {
	defer close(sub.out)
	defer func() {
		h.mu.Lock()
		delete(h.subs, sub)
		h.mu.Unlock()
	}()

	sent := map[string]string{}
	first := true
	for {
		if render != nil {
			changed := changed(sent, render(sub.viewer, sub.page, sub.q), first)
			if len(changed) > 0 {
				select {
				case sub.out <- changed:
				case <-ctx.Done():
					return
				case <-sub.end:
					return
				}
			}
			first = false
		}
		select {
		case <-ctx.Done():
			return
		case <-sub.end:
			return
		case <-sub.wake:
		}
	}
}

// changed are the pieces that changed since the last time, and it remembers
// what it sent. The first time, every piece is new.
func changed(sent map[string]string, all map[string]string, first bool) map[string]string {
	out := map[string]string{}
	for name, html := range all {
		if first || sent[name] != html {
			out[name] = html
			sent[name] = html
		}
	}
	return out
}

// notify tells the open pages that something changed.
func (s *Server) notify() {
	if s.deps.Hub != nil {
		s.deps.Hub.Notify()
	}
}

// events streams the pieces of the page as Server-Sent Events.
//
// The stream sends every piece once and then only the ones that changed, so
// that a page that sits still is not written to again and again.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	if s.deps.Hub == nil {
		http.NotFound(w, r)
		return
	}
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if err := rc.Flush(); err != nil {
		return
	}

	person := auth.FromContext(r.Context())
	page := r.URL.Query().Get("page")
	q := r.URL.Query().Get("q")
	// The pieces of a page do not change while the stream runs.
	names := piecesOf(page)
	for pieces := range s.deps.Hub.Subscribe(r.Context(), person, page, q) {
		for _, name := range names {
			html, ok := pieces[name]
			if !ok {
				continue
			}
			if err := writeEvent(w, name, html); err != nil {
				return
			}
		}
		if err := rc.Flush(); err != nil {
			return
		}
	}
}

// writeEvent frames html as one event.
//
// Every line of the payload needs its own "data:" prefix, and a CR inside
// the payload would end the frame early, so the line breaks are folded into
// LF first.
func writeEvent(w http.ResponseWriter, event, html string) error {
	html = lineBreaks.Replace(html)
	var b strings.Builder
	b.WriteString("event: " + event + "\n")
	for _, line := range strings.Split(html, "\n") {
		b.WriteString("data: " + line + "\n")
	}
	b.WriteString("\n")
	_, err := w.Write([]byte(b.String()))
	return err
}

// lineBreaks folds CRLF and a bare CR into LF: the stream ends a line at
// any of the three, so a CR inside a name would cut the frame short.
var lineBreaks = strings.NewReplacer("\r\n", "\n", "\r", "\n")
