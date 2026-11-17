// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bufio"
	"context"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nemesis398/sudr/internal/queue"
)

// frame is one event of the stream.
type frame struct {
	name string
	data string
	raw  string
	// hasData says that the frame carried a payload, so that an empty
	// payload is not mistaken for no payload.
	hasData bool
}

// stream is the event stream of a page, read over a plain connection, so
// that a test can wait for a frame and give up after a time.
type stream struct {
	ch chan frame
}

// openStream opens the event stream and reads its frames in the background.
// The headers are written as they are, one "Name: value" each.
func openStream(t *testing.T, addr, path string, headers ...string) *stream {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	req := "GET " + path + " HTTP/1.1\r\nHost: " + testHost + "\r\nAccept: text/event-stream\r\n"
	for _, h := range headers {
		req += h + "\r\n"
	}
	req += "\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	// The head of the answer ends with an empty line.
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("the stream did not answer: %v", err)
		}
		if strings.TrimRight(line, "\r\n") == "" {
			break
		}
	}
	s := &stream{ch: make(chan frame, 32)}
	go func() {
		defer close(s.ch)
		for {
			f, ok := readFrame(br)
			if !ok {
				return
			}
			s.ch <- f
		}
	}()
	return s
}

// readFrame reads one frame of the stream.
func readFrame(br *bufio.Reader) (frame, bool) {
	var (
		f   frame
		raw strings.Builder
	)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return f, false
		}
		raw.WriteString(line)
		trimmed := strings.TrimRight(line, "\r\n")
		switch {
		case trimmed == "":
			if f.name == "" {
				continue
			}
			f.raw = raw.String()
			return f, true
		case strings.HasPrefix(trimmed, "event: "):
			f.name = strings.TrimPrefix(trimmed, "event: ")
		case strings.HasPrefix(trimmed, "data: "):
			if f.hasData {
				f.data += "\n"
			}
			f.data += strings.TrimPrefix(trimmed, "data: ")
			f.hasData = true
		}
	}
}

// next gives the next frame, or nothing within the time.
func (s *stream) next(t *testing.T, within time.Duration) (frame, bool) {
	t.Helper()
	select {
	case f, ok := <-s.ch:
		if !ok {
			t.Fatal("the stream ended")
		}
		return f, true
	case <-time.After(within):
		return frame{}, false
	}
}

// ended tells whether the stream ends within the time. The frames that come
// before the end are dropped.
func (s *stream) ended(within time.Duration) bool {
	deadline := time.After(within)
	for {
		select {
		case _, ok := <-s.ch:
			if !ok {
				return true
			}
		case <-deadline:
			return false
		}
	}
}

// frames gives the frames that come within the time.
func (s *stream) frames(t *testing.T, within time.Duration) []frame {
	t.Helper()
	var out []frame
	deadline := time.After(within)
	for {
		select {
		case f, ok := <-s.ch:
			if !ok {
				return out
			}
			out = append(out, f)
		case <-deadline:
			return out
		}
	}
}

// The stream sends the four pieces of the page and then only what changed.
func TestEvents(t *testing.T) {
	w := newWorld(t, "alice")
	srv := httptest.NewServer(w.handler(t))
	t.Cleanup(srv.Close)
	s := openStream(t, srv.Listener.Addr().String(), "/events?page=overview&space=own")

	// The four pieces of the page come at once.
	var names []string
	var first []frame
	for range 4 {
		f, ok := s.next(t, 2*time.Second)
		if !ok {
			t.Fatal("the stream did not answer")
		}
		names = append(names, f.name)
		first = append(first, f)
	}
	want := []string{"queue", "recent", "need", "foot"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("the stream sent %v, want %v", names, want)
	}

	// A frame is never cut short by a CR, and every line of the HTML is its
	// own data line. The frames that were sent are the ones that are
	// checked: the stream stays quiet until something changes.
	for _, f := range first {
		if strings.Contains(f.data, "\r") {
			t.Errorf("the frame holds a CR: %q", f.data)
		}
		lines := strings.Count(f.raw, "data: ")
		html := strings.Count(f.data, "\n") + 1
		if lines != html {
			t.Errorf("the frame has %d data lines, want %d: %q", lines, html, f.raw)
		}
	}

	// A notify without a change sends nothing.
	w.hub.Notify()
	if f, ok := s.next(t, 100*time.Millisecond); ok {
		t.Errorf("the stream sent %q without a change", f.name)
	}

	// Pausing a recording sends the queue and nothing else.
	id := createJob(t, w, "alice", "one.wav", 10)
	if err := w.store.SetPaused(context.Background(), "alice", id, true); err != nil {
		t.Fatal(err)
	}
	w.hub.Notify()
	got := s.frames(t, 200*time.Millisecond)
	if len(got) != 1 || got[0].name != "queue" {
		t.Errorf("the stream sent %v, want the queue alone", namesOf(got))
	}

	// A failed recording wants the reader's attention.
	other := createJob(t, w, "alice", "broken.wav", 10)
	if err := w.store.Fail(context.Background(), other, "the engine refused the file"); err != nil {
		t.Fatal(err)
	}
	w.hub.Notify()
	got = s.frames(t, 200*time.Millisecond)
	names = namesOf(got)
	if !contains(names, "need") {
		t.Errorf("the stream sent %v, want the counter", names)
	}
	for _, f := range got {
		if f.name != "need" {
			continue
		}
		if !strings.Contains(f.data, "⚠ 1") {
			t.Errorf("the counter does not show the failure: %q", f.data)
		}
		if !strings.Contains(f.data, "/transcript/"+strconv.FormatInt(other, 10)) {
			t.Errorf("the counter does not link to the recording: %q", f.data)
		}
	}
}

// Ending the sessions of a person closes the person's open streams and no
// other.
func TestEndSessionsClosesTheStreamsOfThePerson(t *testing.T) {
	h := NewHub()
	h.SetRender(func(viewer, page, q string) map[string]string {
		return map[string]string{"foot": viewer}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	alice := h.Subscribe(ctx, "alice", "overview", "")
	bob := h.Subscribe(ctx, "bob", "overview", "")
	for _, ch := range []<-chan map[string]string{alice, bob} {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatal("the stream sent nothing")
		}
	}

	h.EndSessions("alice")
	select {
	case _, ok := <-alice:
		if ok {
			t.Error("the stream of alice sent a piece instead of closing")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the stream of alice is still open")
	}
	select {
	case _, ok := <-bob:
		if !ok {
			t.Error("the stream of bob was closed")
		}
	case <-time.After(100 * time.Millisecond):
	}
}

// Closing the hub ends every open stream, and a stream that opens after the
// close ends at once: the stop of the service must not wait for a tab.
func TestCloseEndsTheStreams(t *testing.T) {
	h := NewHub()
	h.SetRender(func(viewer, page, q string) map[string]string {
		return map[string]string{"foot": viewer}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	open := h.Subscribe(ctx, "alice", "overview", "")
	select {
	case <-open:
	case <-time.After(2 * time.Second):
		t.Fatal("the stream sent nothing")
	}

	h.Close()
	select {
	case _, ok := <-open:
		if ok {
			t.Error("the open stream sent a piece instead of closing")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the open stream is still open after the close")
	}

	late := h.Subscribe(ctx, "bob", "overview", "")
	deadline := time.After(2 * time.Second)
	for {
		select {
		case _, ok := <-late:
			if ok {
				// The first draw may still be on its way.
				continue
			}
		case <-deadline:
			t.Fatal("a stream opened after the close is still open")
		}
		break
	}

	// A second close is harmless.
	h.Close()
}

// A stop waits for the requests that run, and an open event stream runs as
// long as the tab stays open. The hub ends the streams when the shutdown
// starts, so the shutdown returns at once.
func TestShutdownDoesNotWaitForAnOpenStream(t *testing.T) {
	w := newWorld(t, "alice")
	srv := httptest.NewServer(w.handler(t))
	t.Cleanup(srv.Close)
	srv.Config.RegisterOnShutdown(w.hub.Close)
	s := openStream(t, srv.Listener.Addr().String(), "/events?page=overview&space=own")
	for range 4 {
		if _, ok := s.next(t, 2*time.Second); !ok {
			t.Fatal("the stream did not answer")
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	if err := srv.Config.Shutdown(ctx); err != nil {
		t.Fatalf("the shutdown did not finish: %v", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("the shutdown took %v with a stream open", took)
	}
}

// A CR inside the payload does not cut the frame short: the line breaks are
// folded into LF before the frame is written.
func TestWriteEventFoldsTheLineBreaks(t *testing.T) {
	rec := httptest.NewRecorder()
	if err := writeEvent(rec, "queue", "a\r\nb\rc\nd"); err != nil {
		t.Fatal(err)
	}
	raw := rec.Body.String()
	if strings.Contains(raw, "\r") {
		t.Errorf("the frame holds a CR: %q", raw)
	}
	want := "event: queue\ndata: a\ndata: b\ndata: c\ndata: d\n\n"
	if raw != want {
		t.Errorf("the frame is %q, want %q", raw, want)
	}
}

// A write on the queue tells the other pages, so that two tabs show the
// same queue.
func TestActionsTellThePages(t *testing.T) {
	w := newWorld(t, "alice")
	srv := httptest.NewServer(w.handler(t))
	t.Cleanup(srv.Close)
	s := openStream(t, srv.Listener.Addr().String(), "/events?page=overview&space=own")
	for range 4 {
		if _, ok := s.next(t, 2*time.Second); !ok {
			t.Fatal("the stream did not answer")
		}
	}

	id := createJob(t, w, "alice", "one.wav", 10)
	rec := w.action(t, strconv.FormatInt(id, 10), "pause")
	if rec.Code != 200 {
		t.Fatalf("the pause answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	f, ok := s.next(t, 2*time.Second)
	if !ok {
		t.Fatal("the stream did not answer")
	}
	if f.name != "queue" {
		t.Errorf("the stream sent %q, want the queue", f.name)
	}
}

// The footer says what the engines do.
func TestFoot(t *testing.T) {
	old := time.Local
	time.Local = time.FixedZone("CET", 3600)
	t.Cleanup(func() { time.Local = old })

	up := []queue.InstanceStatus{
		{Base: "http://127.0.0.1:8081", Busy: true},
		{Base: "http://127.0.0.1:8082"},
	}
	got, bad := footText(up, time.Now())
	if got != "the engine answers · 1 of 2 workers busy" {
		t.Errorf("the footer is %q, want %q", got, "the engine answers · 1 of 2 workers busy")
	}
	if bad {
		t.Error("the footer of engines that answer is red")
	}

	down := []queue.InstanceStatus{
		{
			Base:      "http://127.0.0.1:8081",
			DownUntil: time.Date(2026, 11, 16, 14, 32, 0, 0, time.Local),
			LastError: "connection refused",
		},
		{Base: "http://127.0.0.1:8082"},
	}
	want := "the engine at 8081 does not answer: connection refused · trying again at 14:32"
	got, bad = footText(down, time.Now())
	if got != want {
		t.Errorf("the footer is %q, want %q", got, want)
	}
	if !bad {
		t.Error("the footer of an engine that does not answer is not red")
	}
}

// An engine that does not answer is an error, so the footer that says so
// carries the class that makes it red, and a footer of engines that answer
// does not.
func TestTheFootOfAnEngineThatDoesNotAnswerIsRed(t *testing.T) {
	s := testServer(t)
	if got := string(s.piece("foot", view{Foot: "down", FootBad: true})); !strings.Contains(got, `<span id="foot" class="bad">down</span>`) {
		t.Errorf("the footer of an engine that does not answer is %q", got)
	}
	if got := string(s.piece("foot", view{Foot: "up"})); !strings.Contains(got, `<span id="foot">up</span>`) {
		t.Errorf("the footer of engines that answer is %q", got)
	}
}

// namesOf are the names of the frames.
func namesOf(frames []frame) []string {
	out := make([]string, 0, len(frames))
	for _, f := range frames {
		out = append(out, f.name)
	}
	return out
}

// contains says whether a list holds a name.
func contains(list []string, name string) bool {
	for _, s := range list {
		if s == name {
			return true
		}
	}
	return false
}
