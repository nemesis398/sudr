// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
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
	render func(viewer, space, page, q string) map[string]string
}

// subscriber is one open page.
type subscriber struct {
	viewer string
	space  string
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
}

// NewHub gives a hub without a drawing function. The server sets it with
// SetRender before the first page opens.
func NewHub() *Hub {
	return &Hub{subs: map[*subscriber]struct{}{}}
}

// SetRender sets the function that draws the pieces of a page.
func (h *Hub) SetRender(f func(viewer, space, page, q string) map[string]string) {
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

// Subscribe gives the pieces of a page as they change. The channel is
// closed when ctx ends.
func (h *Hub) Subscribe(ctx context.Context, viewer, space, page, q string) <-chan map[string]string {
	sub := &subscriber{
		viewer: viewer,
		space:  space,
		page:   page,
		q:      q,
		wake:   make(chan struct{}, 1),
		out:    make(chan map[string]string, 1),
	}
	h.mu.Lock()
	h.subs[sub] = struct{}{}
	render := h.render
	h.mu.Unlock()

	go h.serve(ctx, sub, render)
	return sub.out
}

// serve is the goroutine of one subscriber.
func (h *Hub) serve(ctx context.Context, sub *subscriber, render func(string, string, string, string) map[string]string) {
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
			changed := changed(sent, render(sub.viewer, sub.space, sub.page, sub.q), first)
			if len(changed) > 0 {
				select {
				case sub.out <- changed:
				case <-ctx.Done():
					return
				}
			}
			first = false
		}
		select {
		case <-ctx.Done():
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
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if err := rc.Flush(); err != nil {
		return
	}

	person := auth.FromContext(r.Context())
	sp := space(r)
	page := r.URL.Query().Get("page")
	q := r.URL.Query().Get("q")
	for pieces := range s.deps.Hub.Subscribe(r.Context(), person, sp, page, q) {
		for _, name := range piecesOf(page) {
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
	fmt.Fprintf(&b, "event: %s\n", event)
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
