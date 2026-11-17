// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nemesis398/sudr/internal/say"
	"github.com/nemesis398/sudr/internal/store"
)

// action asks for one of the things a row of the queue offers.
func (w *world) action(t *testing.T, id, act string) *httptest.ResponseRecorder {
	t.Helper()
	return w.post(t, "/jobs/"+id+"/"+act, "")
}

// reorder puts the queue in a new order.
func (w *world) reorder(t *testing.T, ids string) *httptest.ResponseRecorder {
	t.Helper()
	return w.post(t, "/jobs/reorder", "ids="+ids)
}

// post sends a write to the service.
func (w *world) post(t *testing.T, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Host = testHost
	req.Header.Set("X-Sudr-Token", testToken)
	if body != "" {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	rec := httptest.NewRecorder()
	w.handler(t).ServeHTTP(rec, req)
	return rec
}

// job reads one recording of the store.
func (w *world) job(t *testing.T, id int64) store.Job {
	t.Helper()
	j, err := w.store.Job(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

// Only the owner may act on a recording.
func TestActionsAreOwners(t *testing.T) {
	w := newWorld(t, "alice")
	id := createJob(t, w, "bob", "bob.wav", 10)
	for _, act := range []string{"pause", "resume", "up", "down", "cancel", "delete"} {
		rec := w.action(t, strconv.FormatInt(id, 10), act)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s answered %d, want 404", act, rec.Code)
		}
		if got := strings.TrimSpace(rec.Body.String()); got != say.ErrNoSuch {
			t.Errorf("%s answered %q, want %q", act, got, say.ErrNoSuch)
		}
	}
	// A number that is not a number and an action that does not exist.
	if rec := w.action(t, "abc", "pause"); rec.Code != http.StatusNotFound {
		t.Errorf("a name answered %d, want 404", rec.Code)
	}
	if rec := w.action(t, "1", "explode"); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown action answered %d, want 404", rec.Code)
	}
}

// The actions change the queue and answer with the new queue.
func TestActions(t *testing.T) {
	w := newWorld(t, "alice")
	first := createJob(t, w, "alice", "one.wav", 10)
	second := createJob(t, w, "alice", "two.wav", 10)

	rec := w.action(t, strconv.FormatInt(first, 10), "pause")
	if rec.Code != http.StatusOK {
		t.Fatalf("the pause answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := w.job(t, first).State; got != store.StatePaused {
		t.Errorf("the recording is %q, want %q", got, store.StatePaused)
	}
	if !strings.Contains(rec.Body.String(), "paused") {
		t.Errorf("the answer does not show the queue: %s", rec.Body.String())
	}

	rec = w.action(t, strconv.FormatInt(first, 10), "resume")
	if rec.Code != http.StatusOK {
		t.Fatalf("the resume answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := w.job(t, first).State; got != store.StateQueued {
		t.Errorf("the recording is %q, want %q", got, store.StateQueued)
	}
	if !strings.Contains(rec.Body.String(), "queued") {
		t.Errorf("the answer does not show the queue: %s", rec.Body.String())
	}

	// The second recording walks up and down the queue.
	rec = w.action(t, strconv.FormatInt(second, 10), "up")
	if rec.Code != http.StatusOK {
		t.Fatalf("the move answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := w.job(t, second).Position; got != 0 {
		t.Errorf("the recording is at the place %d, want 0", got)
	}
	if got := w.job(t, first).Position; got != 1 {
		t.Errorf("the other recording is at the place %d, want 1", got)
	}

	rec = w.action(t, strconv.FormatInt(second, 10), "down")
	if rec.Code != http.StatusOK {
		t.Fatalf("the move answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := w.job(t, second).Position; got != 1 {
		t.Errorf("the recording is at the place %d, want 1", got)
	}
}

// A recording that is at the engine cannot be deleted.
func TestActionsDeleteRunning(t *testing.T) {
	w := newWorld(t, "alice")
	id := createJob(t, w, "alice", "at-the-engine.wav", 10)
	if _, err := w.store.Claim(context.Background()); err != nil {
		t.Fatal(err)
	}
	rec := w.action(t, strconv.FormatInt(id, 10), "delete")
	if rec.Code != http.StatusConflict {
		t.Fatalf("the delete answered %d, want 409: %s", rec.Code, rec.Body.String())
	}
	want := "that recording is being transcribed · cancel it first"
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Errorf("the body is %q, want %q", got, want)
	}
}

// A recording that just finished is not an error when it is canceled: the
// answer carries the state it has.
func TestCancelFinishedIsQuiet(t *testing.T) {
	w := newWorld(t, "alice")
	id := createJob(t, w, "alice", "done.wav", 144)
	saveTranscript(t, w, id, 144, 412)

	rec := w.action(t, strconv.FormatInt(id, 10), "cancel")
	if rec.Code != http.StatusOK {
		t.Fatalf("the cancel answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "done") {
		t.Errorf("the answer does not show the state of the recording: %s", rec.Body.String())
	}
}

// A delete takes the files of the recording away: the upload of the person
// and the transcript of the engine.
func TestDeleteActionRemovesTheFiles(t *testing.T) {
	w := newWorld(t, "alice")
	id := createJob(t, w, "alice", "gone.wav", 10)

	upload := filepath.Join(w.state, "uploads", "alice", "gone.wav")
	if err := os.MkdirAll(filepath.Dir(upload), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(upload, []byte("the sound"), 0o600); err != nil {
		t.Fatal(err)
	}
	answer := filepath.Join(w.state, "transcripts", "alice", strconv.FormatInt(id, 10)+".json.gz")
	if err := os.MkdirAll(filepath.Dir(answer), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(answer, []byte("the answer"), 0o600); err != nil {
		t.Fatal(err)
	}

	rec := w.action(t, strconv.FormatInt(id, 10), "delete")
	if rec.Code != http.StatusOK {
		t.Fatalf("the delete answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	for _, path := range []string{upload, answer} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the file %s is still there", path)
		}
	}
}

// The answer of an action is drawn in the view of the reader, and the view
// holds the household.
func TestActionAnswersInTheView(t *testing.T) {
	w := newWorld(t, "alice")
	ctx := context.Background()
	for _, a := range []store.Account{
		{Username: "alice", DisplayName: "Alice Example"},
		{Username: "bob", DisplayName: "Bob"},
	} {
		if _, err := w.store.MakeAccount(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	id := createJob(t, w, "alice", "one.wav", 10)
	createJob(t, w, "bob", "bob.wav", 10)

	rec := w.post(t, "/jobs/"+strconv.FormatInt(id, 10)+"/pause", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("the pause answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Bob · 1 waiting") {
		t.Errorf("the answer does not hold the rows of the household: %s", rec.Body.String())
	}
}

// A server without a store and without a queue answers with a sentence
// instead of falling over.
func TestActionWithoutTheDependencies(t *testing.T) {
	h := serverWithoutDeps(t)
	req := httptest.NewRequest("POST", "/jobs/1/cancel", nil)
	req.Host = testHost
	req.Header.Set("X-Sudr-Token", testToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("the cancel answered %d, want 500", rec.Code)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != say.ErrActionFailed {
		t.Errorf("the body is %q, want %q", got, say.ErrActionFailed)
	}
}

// A new order for the queue is written in one go.
func TestReorder(t *testing.T) {
	w := newWorld(t, "alice")
	first := createJob(t, w, "alice", "one.wav", 10)
	second := createJob(t, w, "alice", "two.wav", 10)

	rec := w.reorder(t, strconv.FormatInt(second, 10)+","+strconv.FormatInt(first, 10))
	if rec.Code != http.StatusOK {
		t.Fatalf("the reorder answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := w.job(t, second).Position; got != 0 {
		t.Errorf("the recording is at the place %d, want 0", got)
	}
}

// A list that does not match the queue is refused, and the answer carries
// the queue as it is.
func TestReorderStale(t *testing.T) {
	w := newWorld(t, "alice")
	first := createJob(t, w, "alice", "one.wav", 10)
	createJob(t, w, "alice", "two.wav", 10)

	rec := w.reorder(t, strconv.FormatInt(first, 10))
	if rec.Code != http.StatusConflict {
		t.Fatalf("the reorder answered %d, want 409: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, say.ErrQueueChanged) {
		t.Errorf("the answer does not say that the queue changed: %s", body)
	}
	if !strings.Contains(body, "two.wav") {
		t.Errorf("the answer does not carry the current queue: %s", body)
	}
}

// PlusFiveIsNoRecordingNumber checks that a number with a sign is not a
// recording: "+5" must not pause the recording 5.
func TestPlusFiveIsNoRecordingNumber(t *testing.T) {
	w := newWorld(t, "alice")
	var five int64
	for i := range 5 {
		five = createJob(t, w, "alice", "take"+strconv.Itoa(i)+".wav", 10)
	}
	if five != 5 {
		t.Fatalf("the fifth recording has the number %d, want 5", five)
	}
	for _, raw := range []string{"+5", "-5", "0", "%205", "5.0", "9223372036854775808"} {
		rec := w.action(t, raw, "pause")
		if rec.Code != http.StatusNotFound {
			t.Errorf("%q answered %d, want 404", raw, rec.Code)
		}
	}
	if got := w.job(t, five).State; got != store.StateQueued {
		t.Errorf("the recording 5 is %q, want %q", got, store.StateQueued)
	}
}
