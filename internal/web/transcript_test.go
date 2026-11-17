// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nemesis398/sudr/internal/queue"
	"github.com/nemesis398/sudr/internal/store"
	"github.com/nemesis398/sudr/internal/transcript"
)

// fixture is the answer of the engine that the tests store: the file of the
// fixture of the repository, read once.
func fixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "answer.json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// doneJob puts a recording with a transcript into the world: it is done, its
// answer lies where the queue writes it and the engine took ten seconds for
// a recording of 186 seconds, so that the page says 18.6x realtime.
func doneJob(t *testing.T, w *world, owner, name string, words int) (int64, []byte) {
	t.Helper()
	id := createJob(t, w, owner, name, 186)
	saveElapsed(t, w, id, 186, words, 10)
	answer := fixture(t)
	path := filepath.Join(w.state, "transcripts", owner, strconv.FormatInt(id, 10)+".json.gz")
	if err := transcript.WriteGz(path, answer); err != nil {
		t.Fatal(err)
	}
	return id, answer
}

// saveElapsed gives a recording its transcript and the time the engine took.
func saveElapsed(t *testing.T, w *world, id int64, seconds float64, words int, elapsed float64) {
	t.Helper()
	err := w.store.SaveTranscript(context.Background(), id,
		store.TranscriptRow{Language: "german", Duration: seconds, Words: words},
		[]store.Segment{{Start: 0, Text: "Guten Tag"}}, elapsed)
	if err != nil {
		t.Fatal(err)
	}
}

// getAs asks the world for a page as another person.
func (w *world) getAs(t *testing.T, person, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.Host = testHost
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	w.as(t, person).ServeHTTP(rec, req)
	return rec
}

// mainOf is the part of a page between the main tags, so that a test looks
// at what the page says and not at the bar around it.
func mainOf(body string) string {
	at := strings.Index(body, "<main")
	if at < 0 {
		return body
	}
	end := strings.Index(body, "</main>")
	if end < 0 {
		return body[at:]
	}
	return body[at:end]
}

// unpack reads a body that is compressed.
func unpack(t *testing.T, b []byte) []byte {
	t.Helper()
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The owner of a recording sees the share and the delete. Another person sees
// nothing of it while it is not shared, and the transcript without the share
// and the delete once it is shared (spec §5.4).
func TestPageOwnerAndShared(t *testing.T) {
	w := newWorld(t, "alice")
	id, _ := doneJob(t, w, "alice", "interview.wav", 412)
	path := "/transcript/" + strconv.FormatInt(id, 10)

	rec := w.get(t, path)
	if rec.Code != http.StatusOK {
		t.Fatalf("the page answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "share") {
		t.Errorf("the page of the owner does not offer the share: %s", body)
	}
	if !strings.Contains(body, "delete") {
		t.Errorf("the page of the owner does not offer the delete: %s", body)
	}

	// Another person gets nothing while it is not shared.
	rec = w.getAs(t, "bob", path)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("the page answered %d for another person, want 404: %s", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != noSuchText {
		t.Errorf("the body is %q, want %q", got, noSuchText)
	}

	// The owner shares it.
	if err := w.store.SetShared(context.Background(), "alice", id, true); err != nil {
		t.Fatal(err)
	}

	// Now another person reads the transcript, but does not share it and
	// does not delete it.
	rec = w.getAs(t, "bob", path)
	if rec.Code != http.StatusOK {
		t.Fatalf("the shared page answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body = rec.Body.String()
	if strings.Contains(body, "share") {
		t.Errorf("the page of another person offers the share: %s", body)
	}
	if strings.Contains(body, "delete") {
		t.Errorf("the page of another person offers the delete: %s", body)
	}
	if !strings.Contains(body, "interview.wav") {
		t.Errorf("the shared page does not show the recording: %s", body)
	}
}

// The page of a recording says what happened to it: the error of a failed
// one, the silence of one the engine heard nothing in, and the state of one
// that still waits.
func TestPageStates(t *testing.T) {
	w := newWorld(t, "alice")

	// A failed recording shows its error and the delete.
	failed := createJob(t, w, "alice", "broken.wav", 10)
	if err := w.store.Fail(context.Background(), failed, queue.FailExtract+": no such file"); err != nil {
		t.Fatal(err)
	}
	reason := fmt.Sprintf(extractFailedText, "no such file")
	rec := w.get(t, "/transcript/"+strconv.FormatInt(failed, 10))
	if rec.Code != http.StatusOK {
		t.Fatalf("the page answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, reason) {
		t.Errorf("the page does not show the error of the recording: %s", body)
	}
	if !strings.Contains(body, "delete") {
		t.Errorf("the page does not offer the delete: %s", body)
	}

	// A recording the engine found no speech in says so, and draws no
	// script.
	empty, _ := doneJob(t, w, "alice", "silent.wav", 0)
	rec = w.get(t, "/transcript/"+strconv.FormatInt(empty, 10))
	if rec.Code != http.StatusOK {
		t.Fatalf("the page answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body = rec.Body.String()
	if !strings.Contains(body, "The engine found no speech in this recording.") {
		t.Errorf("the page does not say that there was no speech: %s", body)
	}
	if strings.Contains(body, `id="script"`) {
		t.Errorf("the page draws a script of a recording without words: %s", body)
	}

	// A recording that waits shows its state and a way back to the
	// overview.
	waiting := createJob(t, w, "alice", "waiting.wav", 10)
	rec = w.get(t, "/transcript/"+strconv.FormatInt(waiting, 10))
	if rec.Code != http.StatusOK {
		t.Fatalf("the page answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	main := mainOf(rec.Body.String())
	if !strings.Contains(main, store.StateQueued) {
		t.Errorf("the page does not show the state of the recording: %s", main)
	}
	if !strings.Contains(main, `href="/"`) {
		t.Errorf("the page does not link to the overview: %s", main)
	}

	// A recording that is done shows the line under its name and how much
	// faster than the real time the engine was.
	done, _ := doneJob(t, w, "alice", "interview.wav", 412)
	rec = w.get(t, "/transcript/"+strconv.FormatInt(done, 10))
	if rec.Code != http.StatusOK {
		t.Fatalf("the page answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body = rec.Body.String()
	// The factor of the realtime stands in a box of its own, and the word
	// follows it (spec §4.3).
	for _, want := range []string{"german", "3.1 min", "412 words", ">18.6x</span> realtime"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page does not hold %q: %s", want, body)
		}
	}
}

// A transcript that cannot be read is an error and not a recording without
// speech: the page must not say that a recording has no speech when nobody
// knows what it holds (spec §4.9).
func TestTranscriptThatCannotBeReadIsAnError(t *testing.T) {
	w := newWorld(t, "alice")
	id, _ := doneJob(t, w, "alice", "interview.wav", 412)

	// The row of the transcript is gone: the database says the recording is
	// done, and it holds nothing about it.
	db, err := sql.Open("sqlite", filepath.Join(w.state, "db", "sudr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("DELETE FROM transcript WHERE job_id = ?", id); err != nil {
		t.Fatal(err)
	}

	rec := w.get(t, "/transcript/"+strconv.FormatInt(id, 10))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("the page answered %d, want 500: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "The engine found no speech in this recording.") {
		t.Errorf("the page says that there was no speech: %s", rec.Body.String())
	}
}

// A recording whose archive refused it says so on its page: the reason is
// the only thing the person can act on (spec §5.7).
func TestTheArchiveRefusalReachesThePage(t *testing.T) {
	w := newWorld(t, "alice")
	id, _ := doneJob(t, w, "alice", "interview.wav", 412)
	reason := "the folder is gone"
	if err := w.store.SetAudio(context.Background(), id, store.AudioPending, "", reason); err != nil {
		t.Fatal(err)
	}

	rec := w.get(t, "/transcript/"+strconv.FormatInt(id, 10))
	if rec.Code != http.StatusOK {
		t.Fatalf("the page answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	main := mainOf(rec.Body.String())
	if !strings.Contains(main, fmt.Sprintf(archiveRefusedText, reason)) {
		t.Errorf("the page does not say that the archive refused the recording: %s", main)
	}
}

// The answer of the engine is sent as it is stored: compressed for a browser
// that takes gzip, and unpacked for one that does not (spec §4.6).
func TestDataIsTheAnswer(t *testing.T) {
	w := newWorld(t, "alice")
	id, answer := doneJob(t, w, "alice", "interview.wav", 412)
	stored, err := os.ReadFile(filepath.Join(w.state, "transcripts", "alice",
		strconv.FormatInt(id, 10)+".json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	path := "/transcript/" + strconv.FormatInt(id, 10) + "/data"

	// A browser that takes gzip gets the stored bytes.
	req := httptest.NewRequest("GET", path, nil)
	req.Host = testHost
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	w.handler(t).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("the data answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
		t.Errorf("the content encoding is %q, want %q", got, "gzip")
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("the content type is %q, want %q", got, "application/json")
	}
	if got := rec.Header().Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
		t.Errorf("the vary is %q, want it to hold %q", got, "Accept-Encoding")
	}
	if got := rec.Header().Get("Cache-Control"); !strings.Contains(got, "no-cache") {
		t.Errorf("the cache control is %q, want it to hold %q", got, "no-cache")
	}
	if !bytes.Equal(rec.Body.Bytes(), stored) {
		t.Error("the body is not the stored answer of the engine")
	}
	if got := unpack(t, rec.Body.Bytes()); !bytes.Equal(got, answer) {
		t.Error("the unpacked body is not the answer of the engine")
	}

	// A browser that takes nothing gets the answer itself.
	rec = w.get(t, path)
	if rec.Code != http.StatusOK {
		t.Fatalf("the data answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !bytes.Equal(rec.Body.Bytes(), answer) {
		t.Error("the body is not the answer of the engine")
	}
}

// A client that says in writing that it cannot take gzip is answered
// without it.
func TestDataRefusesGzipWhenTheClientSaysSo(t *testing.T) {
	w := newWorld(t, "alice")
	id, answer := doneJob(t, w, "alice", "interview.wav", 412)
	path := "/transcript/" + strconv.FormatInt(id, 10) + "/data"

	req := httptest.NewRequest("GET", path, nil)
	req.Host = testHost
	req.Header.Set("Accept-Encoding", "gzip;q=0")
	rec := httptest.NewRecorder()
	w.handler(t).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("the data answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("the content encoding is %q, want none", got)
	}
	if !bytes.Equal(rec.Body.Bytes(), answer) {
		t.Error("the body is not the answer of the engine")
	}
}

// The three exports of a transcript (spec §4.10).
func TestExports(t *testing.T) {
	w := newWorld(t, "alice")
	id, answer := doneJob(t, w, "alice", "interview.wav", 412)
	base := "/transcript/" + strconv.FormatInt(id, 10) + "/export/"

	// JSON: the answer of the engine, as it is.
	rec := w.get(t, base+"json")
	if rec.Code != http.StatusOK {
		t.Fatalf("the json answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.Contains(got, "interview.json") {
		t.Errorf("the content disposition is %q, want it to name %q", got, "interview.json")
	}
	body := rec.Body.Bytes()
	if rec.Header().Get("Content-Encoding") == "gzip" {
		body = unpack(t, body)
	}
	if !bytes.Equal(body, answer) {
		t.Error("the json export is not the answer of the engine")
	}

	// Markdown: a front matter and the timed lines.
	rec = w.get(t, base+"md")
	if rec.Code != http.StatusOK {
		t.Fatalf("the markdown answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.HasPrefix(rec.Body.String(), "---\ntitle: \"interview.wav\"") {
		t.Errorf("the markdown does not begin with its front matter: %q", rec.Body.String())
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.Contains(got, "interview.md") {
		t.Errorf("the content disposition is %q, want it to name %q", got, "interview.md")
	}

	// PDF: a document.
	rec = w.get(t, base+"pdf")
	if rec.Code != http.StatusOK {
		t.Fatalf("the pdf answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.HasPrefix(rec.Body.String(), "%PDF-") {
		t.Error("the pdf does not begin with its signature")
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.Contains(got, "interview.pdf") {
		t.Errorf("the content disposition is %q, want it to name %q", got, "interview.pdf")
	}

	// A format that does not exist is not there.
	rec = w.get(t, base+"docx")
	if rec.Code != http.StatusNotFound {
		t.Errorf("the docx answered %d, want 404", rec.Code)
	}
}

// The delete of the transcript page takes the files of the recording away:
// the answer of the engine of a done recording and the kept upload of a
// failed one (spec §5.5).
func TestDeleteRemovesFiles(t *testing.T) {
	w := newWorld(t, "alice")

	// A done recording with its answer.
	done, _ := doneJob(t, w, "alice", "interview.wav", 412)
	answer := filepath.Join(w.state, "transcripts", "alice",
		strconv.FormatInt(done, 10)+".json.gz")

	// A failed recording that keeps its upload.
	failed := createJob(t, w, "alice", "kept.wav", 10)
	upload := filepath.Join(w.state, "uploads", "alice", "kept.wav")
	if err := os.MkdirAll(filepath.Dir(upload), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(upload, []byte("the sound"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, id := range []int64{done, failed} {
		// The page offers the delete, and the delete is what the page does.
		page := w.get(t, "/transcript/"+strconv.FormatInt(id, 10))
		if page.Code != http.StatusOK {
			t.Fatalf("the page answered %d, want 200: %s", page.Code, page.Body.String())
		}
		if !strings.Contains(mainOf(page.Body.String()), "delete") {
			t.Fatalf("the page of the recording does not offer the delete: %s", page.Body.String())
		}
		rec := w.action(t, strconv.FormatInt(id, 10), "delete")
		if rec.Code != http.StatusOK {
			t.Fatalf("the delete answered %d, want 200: %s", rec.Code, rec.Body.String())
		}
	}

	for _, path := range []string{answer, upload} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the file %s is still there", path)
		}
	}
}

// Only the owner of a transcript shares it.
func TestShareOnlyOwner(t *testing.T) {
	w := newWorld(t, "alice")
	id, _ := doneJob(t, w, "bob", "interview.wav", 412)
	if err := w.store.SetShared(context.Background(), "bob", id, true); err != nil {
		t.Fatal(err)
	}

	rec := w.post(t, "/transcript/"+strconv.FormatInt(id, 10)+"/share", "shared=0")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("the share answered %d, want 404: %s", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != noSuchText {
		t.Errorf("the body is %q, want %q", got, noSuchText)
	}
	if !w.job(t, id).Shared {
		t.Error("the transcript is not shared any more")
	}

	// The owner shares its own transcript, and the answer is the share as it
	// is now.
	own, _ := doneJob(t, w, "alice", "own.wav", 412)
	rec = w.post(t, "/transcript/"+strconv.FormatInt(own, 10)+"/share", "shared=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("the share answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `data-share="1"`) {
		t.Errorf("the answer does not carry the share: %s", rec.Body.String())
	}
	if !w.job(t, own).Shared {
		t.Error("the transcript is not shared")
	}
}

// A name is shown and never interpreted (Review Focus 5).
func TestNameEscaped(t *testing.T) {
	w := newWorld(t, "alice")
	id, _ := doneJob(t, w, "alice", "<script>alert(1)</script>.m4a", 412)

	rec := w.get(t, "/transcript/"+strconv.FormatInt(id, 10))
	if rec.Code != http.StatusOK {
		t.Fatalf("the page answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if got := strings.Count(body, "&lt;script&gt;"); got != 1 {
		t.Errorf("the name is shown %d times, want once: %s", got, body)
	}
	if strings.Contains(body, "<script>alert") {
		t.Errorf("the page holds the name of the engine: %s", body)
	}
}

// Only a number is a recording (spec §5.4).
func TestNumbersOnly(t *testing.T) {
	w := newWorld(t, "alice")
	for _, path := range []string{"/transcript/abc", "/transcript/1x", "/transcript/-1"} {
		rec := w.get(t, path)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s answered %d, want 404", path, rec.Code)
		}
	}
}

// The copy button waits for the answer of the engine: a recording without
// speech has nothing to copy, and the button comes out of its hiding when
// the answer is there.
func TestCopyWaitsForTheAnswer(t *testing.T) {
	w := newWorld(t, "alice")

	id, _ := doneJob(t, w, "alice", "interview.wav", 412)
	body := w.get(t, "/transcript/"+strconv.FormatInt(id, 10)).Body.String()
	if !strings.Contains(body, `id="tr-copy" hidden`) {
		t.Errorf("the copy button does not wait for the answer: %s", body)
	}
	if !strings.Contains(body, `data-src="/transcript/`) {
		t.Errorf("the page does not carry the answer of the engine: %s", body)
	}

	empty, _ := doneJob(t, w, "alice", "silent.wav", 0)
	body = w.get(t, "/transcript/"+strconv.FormatInt(empty, 10)).Body.String()
	if !strings.Contains(body, `id="tr-copy" hidden`) {
		t.Errorf("the copy button is offered without an answer: %s", body)
	}
	if strings.Contains(body, `data-src=`) {
		t.Errorf("the page of a recording without speech asks for an answer: %s", body)
	}
}

// The transcript page carries the bar and the footer, and not the queue of
// the reader: it shows no recording that waits (spec §7).
func TestPageHasTheBarAndTheFoot(t *testing.T) {
	w := newWorld(t, "alice")
	id, _ := doneJob(t, w, "alice", "interview.wav", 412)
	body := w.get(t, "/transcript/"+strconv.FormatInt(id, 10)).Body.String()
	for _, want := range []string{`id="need"`, `id="foot"`, "the engine answers"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page does not carry %q: %s", want, body)
		}
	}
	if strings.Contains(body, `id="queue"`) {
		t.Errorf("the page carries the queue of the reader: %s", body)
	}
}

// The error of the archive of the owner can hold the address of the archive,
// so a reader of a shared transcript does not see it, and the owner does.
func TestAReaderDoesNotSeeTheOwnersArchiveError(t *testing.T) {
	w := newWorld(t, "alice")
	id, _ := doneJob(t, w, "alice", "interview.wav", 412)
	reason := "the archive answered 507 for https://nas.example.com/dav/sudr"
	if err := w.store.SetAudio(context.Background(), id, store.AudioPending, "", reason); err != nil {
		t.Fatal(err)
	}
	if err := w.store.SetShared(context.Background(), "alice", id, true); err != nil {
		t.Fatal(err)
	}
	path := "/transcript/" + strconv.FormatInt(id, 10)

	rec := w.getAs(t, "bob", path)
	if rec.Code != http.StatusOK {
		t.Fatalf("the shared page answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "nas.example.com") || strings.Contains(rec.Body.String(), "The archive refused") {
		t.Errorf("the reader sees the archive error of the owner: %s", mainOf(rec.Body.String()))
	}

	rec = w.get(t, path)
	if !strings.Contains(mainOf(rec.Body.String()), "nas.example.com") {
		t.Errorf("the owner does not see the archive error: %s", mainOf(rec.Body.String()))
	}
}

// The queue stores the kind of a failure, and the page words it. An error
// stored before the kinds existed is shown as it is.
func TestFailText(t *testing.T) {
	for _, tc := range []struct{ stored, want string }{
		{queue.FailExtract + ": exit status 1", fmt.Sprintf(extractFailedText, "exit status 1")},
		{queue.FailEngine + ": failed to process audio", fmt.Sprintf(engineFailedText, "failed to process audio")},
		{queue.FailEngine + ": failed to process audio.", fmt.Sprintf(engineFailedText, "failed to process audio")},
		{queue.FailStopped, fmt.Sprintf(engineStoppedText, queue.MaxAttempts)},
		{queue.FailWrite, writeFailedText},
		{queue.FailStore, storeFailedText},
		{"the engine refused the file: boom", "the engine refused the file: boom"},
	} {
		if got := failText(tc.stored); got != tc.want {
			t.Errorf("failText(%q) = %q, want %q", tc.stored, got, tc.want)
		}
	}
}
