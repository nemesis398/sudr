// SPDX-License-Identifier: AGPL-3.0-or-later

package queue

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nemesis398/sudr/internal/media/mediatest"
	"github.com/nemesis398/sudr/internal/store"
	"github.com/nemesis398/sudr/internal/transcript"
	"github.com/nemesis398/sudr/internal/vocab"
	"github.com/nemesis398/sudr/internal/whisper"
	"github.com/nemesis398/sudr/internal/whisper/fakeengine"
)

// fixture is the engine's answer that the tests use: it is the answer in
// the repository, with 20 words and 4 segments.
const fixture = "../../testdata/answer.json"

// harness is the queue under test with the store and the state directory
// around it.
type harness struct {
	store *store.Store
	// dbDir is where the database is: the index rows are counted in it.
	dbDir string
	// state is the state directory: the work files and the transcripts live
	// in it.
	state    string
	archive  *archiver
	notified atomic.Int64
	// engine builds the client of an instance. A nil engine takes the
	// client of the package whisper.
	engine func(base string) Engine
}

// newHarness opens a store and makes a state directory for a test.
func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	s, err := store.Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return &harness{store: s, dbDir: dir, state: t.TempDir(), archive: &archiver{}}
}

// queue builds the queue over the harness, with one worker per instance. The
// client of an instance is the one of the package whisper, which is what the
// service uses; a test that needs another one sets the engine of the
// harness.
func (h *harness) queue(instances ...string) *Queue {
	o := Options{
		Store:     h.store,
		Instances: instances,
		StateDir:  h.state,
		Archive:   h.archive,
		Notify:    func() { h.notified.Add(1) },
		Backoff:   []time.Duration{50 * time.Millisecond},
	}
	if h.engine != nil {
		o.Engine = h.engine
	}
	return New(o)
}

// start runs the queue in the background and stops it when the test ends, so
// that the workers are gone before the store is closed.
func (h *harness) start(t *testing.T, q *Queue) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		q.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// create puts a recording into the queue of its owner.
func (h *harness) create(t *testing.T, n store.NewJob) store.Job {
	t.Helper()
	j, err := h.store.CreateJob(context.Background(), n)
	if err != nil {
		t.Fatalf("create %s: %v", n.Name, err)
	}
	return j
}

// job reads a recording.
func (h *harness) job(t *testing.T, id int64) store.Job {
	t.Helper()
	j, err := h.store.Job(context.Background(), id)
	if err != nil {
		t.Fatalf("read the recording %d: %v", id, err)
	}
	return j
}

// stateOf reads the state of a recording.
func (h *harness) stateOf(t *testing.T, id int64) string {
	t.Helper()
	return h.job(t, id).State
}

// fake is a fake engine and the server it answers on.
type fake struct {
	engine *fakeengine.Engine
	server *httptest.Server
}

// newFake starts a fake engine on a server of its own.
func newFake(t *testing.T, opt fakeengine.Options) *fake {
	t.Helper()
	e := fakeengine.New(opt)
	s := httptest.NewServer(e)
	t.Cleanup(s.Close)
	return &fake{engine: e, server: s}
}

// counting counts the calls of the engine, so that a test can count the
// tries of a worker.
type counting struct {
	inner Engine
	calls *atomic.Int64
}

// Transcribe asks the engine and counts the call.
func (c *counting) Transcribe(ctx context.Context, r whisper.Request) ([]byte, error) {
	c.calls.Add(1)
	return c.inner.Transcribe(ctx, r)
}

// archiver records what it was told to do.
type archiver struct {
	mu    sync.Mutex
	calls int
	job   store.Job
}

// AfterDone records the recording.
func (a *archiver) AfterDone(ctx context.Context, j store.Job) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	a.job = j
}

// count is how often the archive was told about a recording.
func (a *archiver) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}

// last is the recording the archive was told about last.
func (a *archiver) last() store.Job {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.job
}

// answer reads the fixture of the repository.
func answer(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// waitFor waits until the condition holds, and fails the test when it does
// not hold in time.
func waitFor(t *testing.T, within time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s did not happen within %v", what, within)
}

// workPath is where the sound of a recording waits for the engine, and
// transcriptPath where the engine's answer is stored. The
// paths are written out here, so that the test holds the layout of the state
// directory and not the code that builds it.
func workPath(state string, id int64) string {
	return filepath.Join(state, "work", fmt.Sprintf("%d.flac", id))
}

func transcriptPath(state, owner string, id int64) string {
	return filepath.Join(state, "transcripts", owner, fmt.Sprintf("%d.json.gz", id))
}

// segments counts the rows of the search index that belong to a recording.
// The count is read from the database file, because the store does not offer
// a way to ask for it.
func segments(t *testing.T, dir string, id int64) int {
	t.Helper()
	db := rawDB(t, dir)
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM segment_fts WHERE job_id = ?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// rawDB opens the database of the store from the outside, so that a test can
// look into it or change it.
func rawDB(t *testing.T, dir string) *sql.DB {
	t.Helper()
	dsn := (&url.URL{Scheme: "file", Path: filepath.Join(dir, "sudr.db"), OmitHost: true}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// cpu is how much CPU the process used.
func cpu() time.Duration {
	var r syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &r); err != nil {
		return 0
	}
	return time.Duration(r.Utime.Nano() + r.Stime.Nano())
}

// gone says whether the file is not there.
func gone(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err == nil {
		return false
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the file %s: %v", path, err)
	}
	return true
}

// Two workers work at the same time, one per instance.
func TestTwoWorkers(t *testing.T) {
	files := mediatest.Files(t)
	one := newFake(t, fakeengine.Options{Answer: answer(t), Delay: 300 * time.Millisecond})
	two := newFake(t, fakeengine.Options{Answer: answer(t), Delay: 300 * time.Millisecond})
	h := newHarness(t)
	// Two people, so that both workers have a recording of their own to take.
	first := h.create(t, store.NewJob{Owner: "alice", Name: "one.wav", UploadPath: files.Tone})
	second := h.create(t, store.NewJob{Owner: "bob", Name: "two.wav", UploadPath: files.Tone})

	q := h.queue(one.server.URL, two.server.URL)
	h.start(t, q)

	// Both instances are busy at the same time.
	waitFor(t, 5*time.Second, "both workers busy", func() bool {
		busy := 0
		for _, s := range q.Status() {
			if s.Busy {
				busy++
			}
		}
		return busy == 2
	})

	// And both recordings are done within a second.
	waitFor(t, time.Second, "both recordings done", func() bool {
		return h.stateOf(t, first.ID) == store.StateDone &&
			h.stateOf(t, second.ID) == store.StateDone
	})
}

// A recording that is done has its answer on disk, its row in the database,
// its rows in the search index and its recording in the archive.
func TestDoneStoresAndArchives(t *testing.T) {
	files := mediatest.Files(t)
	answerBytes := answer(t)
	fake := newFake(t, fakeengine.Options{Answer: answerBytes})
	h := newHarness(t)
	job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})

	q := h.queue(fake.server.URL)
	h.start(t, q)
	waitFor(t, 5*time.Second, "the recording done", func() bool {
		return h.stateOf(t, job.ID) == store.StateDone
	})

	// The answer is stored as it came.
	got, err := transcript.ReadGz(transcriptPath(h.state, "alice", job.ID))
	if err != nil {
		t.Fatalf("read the transcript: %v", err)
	}
	if !bytes.Equal(got, answerBytes) {
		t.Errorf("the transcript holds %d bytes, want the %d bytes of the answer",
			len(got), len(answerBytes))
	}

	// The row of the transcript says the language, the length and the words.
	tr, err := h.store.Transcript(context.Background(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Language != "german" {
		t.Errorf("language = %q, want %q", tr.Language, "german")
	}
	if tr.Duration != 3730 {
		t.Errorf("duration = %v, want 3730", tr.Duration)
	}
	if tr.Words != 20 {
		t.Errorf("words = %d, want 20", tr.Words)
	}

	// Every segment of the answer has a row in the index.
	if n := segments(t, h.dbDir, job.ID); n != 4 {
		t.Errorf("index rows = %d, want 4", n)
	}

	// The work file is gone.
	if !gone(t, workPath(h.state, job.ID)) {
		t.Error("the work file is still there")
	}

	// The archive was told about the recording, once.
	if n := h.archive.count(); n != 1 {
		t.Errorf("AfterDone was called %d times, want 1", n)
	}
	if got := h.archive.last(); got.ID != job.ID {
		t.Errorf("AfterDone got the recording %d, want %d", got.ID, job.ID)
	}
	// The queue told the browser that something changed.
	if h.notified.Load() == 0 {
		t.Error("the queue did not notify")
	}
}

// An answer without speech is a recording that is done, with no words.
func TestNoSpeech(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{
		Answer: []byte(`{"language":"german","duration":2,"text":"","segments":[]}`),
	})
	h := newHarness(t)
	job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})

	q := h.queue(fake.server.URL)
	h.start(t, q)
	waitFor(t, 5*time.Second, "the recording done", func() bool {
		return h.stateOf(t, job.ID) == store.StateDone
	})

	tr, err := h.store.Transcript(context.Background(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Words != 0 {
		t.Errorf("words = %d, want 0", tr.Words)
	}
}

// The vocabulary of the owner goes with the recording.
func TestPromptSent(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{Answer: answer(t)})
	h := newHarness(t)
	if err := vocab.Save(vocab.Path(h.state, "alice"), "Huginn\n"); err != nil {
		t.Fatal(err)
	}
	job := h.create(t, store.NewJob{
		Owner: "alice", Name: "tone.wav", UploadPath: files.Tone, Language: "de",
	})

	q := h.queue(fake.server.URL)
	h.start(t, q)
	waitFor(t, 5*time.Second, "the recording done", func() bool {
		return h.stateOf(t, job.ID) == store.StateDone
	})

	if got := fake.engine.Last().Fields["prompt"]; got != "Huginn" {
		t.Errorf("the prompt was %q, want %q", got, "Huginn")
	}
	if got := h.job(t, job.ID).Vocabulary; got != "Huginn" {
		t.Errorf("the vocabulary of the recording is %q, want %q", got, "Huginn")
	}
}

// A file that is no sound cannot be transcribed, and its recording stays on
// the server.
func TestExtractFails(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{Answer: answer(t)})
	h := newHarness(t)
	job := h.create(t, store.NewJob{Owner: "alice", Name: "fake.m4a", UploadPath: files.Fake})

	q := h.queue(fake.server.URL)
	h.start(t, q)
	waitFor(t, 5*time.Second, "the recording failed", func() bool {
		return h.stateOf(t, job.ID) == store.StateFailed
	})

	// The detail is ffmpeg's own words, so only the kind is known here.
	if got := h.job(t, job.ID).Error; !strings.HasPrefix(got, FailExtract+": ") {
		t.Errorf("the error is %q, want the kind %q and ffmpeg's words", got, FailExtract)
	}
	// The recording stays, and the engine never saw it.
	if gone(t, files.Fake) {
		t.Error("the upload is gone")
	}
	if n := fake.engine.Requests(); n != 0 {
		t.Errorf("the engine got %d requests, want 0", n)
	}
}

// The engine refuses the file: the recording fails and keeps its file.
func TestEngineError(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{Status: 500, Body: `{"error":"failed to process audio"}`})
	h := newHarness(t)
	job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})

	q := h.queue(fake.server.URL)
	h.start(t, q)
	waitFor(t, 5*time.Second, "the recording failed", func() bool {
		return h.stateOf(t, job.ID) == store.StateFailed
	})

	j := h.job(t, job.ID)
	want := FailEngine + ": failed to process audio"
	if j.Error != want {
		t.Errorf("the error is %q, want %q", j.Error, want)
	}
	// The recording stays on the server, because a failed job has no
	// transcript to stand in for it.
	if gone(t, files.Tone) {
		t.Error("the upload is gone")
	}
	if j.AudioState != store.AudioKept {
		t.Errorf("the recording is %q, want %q", j.AudioState, store.AudioKept)
	}
}

// An instance that cannot be reached at all never fails a recording: nothing
// was sent, so the recording waits.
func TestRefusedNeverFails(t *testing.T) {
	files := mediatest.Files(t)
	// A port that nothing listens on.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()

	h := newHarness(t)
	job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})

	// The calls of the engine are counted, so that the test can count the
	// backoffs.
	calls := &atomic.Int64{}
	h.engine = func(base string) Engine {
		return &counting{inner: whisper.New(base), calls: calls}
	}

	q := h.queue("http://" + address)
	h.start(t, q)

	// Ten backoffs of 50 ms each: the recording never fails.
	waitFor(t, 10*time.Second, "ten backoffs", func() bool {
		return calls.Load() >= 10
	})
	if got := h.stateOf(t, job.ID); got == store.StateFailed {
		t.Fatalf("the recording is %q, want it to wait", got)
	}

	// The recording waits where it was, and the attempt it made is taken
	// back: nothing was sent to the engine, so the attempt does not count
	// against the recording.
	waitFor(t, 2*time.Second, "the recording waiting", func() bool {
		j := h.job(t, job.ID)
		return j.State == store.StateQueued && j.Attempts == 0 && j.Position == job.Position
	})
	status := q.Status()
	if len(status) != 1 {
		t.Fatalf("the status holds %d instances, want 1", len(status))
	}
	if status[0].DownUntil.IsZero() {
		t.Error("the instance has no time to try again")
	}
	if status[0].LastError == "" {
		t.Error("the instance has no error")
	}
}

// The wait of an instance that does not answer grows, and it holds the last
// value of the backoff.
func TestBackoffGrows(t *testing.T) {
	h := newHarness(t)
	q := New(Options{
		Store:     h.store,
		Instances: []string{"http://127.0.0.1:1"},
		StateDir:  h.state,
		Backoff:   []time.Duration{10 * time.Millisecond, 40 * time.Millisecond, 160 * time.Millisecond},
	})
	waits := make([]time.Duration, 0, 5)
	for range 5 {
		q.down(0, errors.New("the engine does not answer"))
		q.mu.Lock()
		until := q.instances[0].downUntil
		q.mu.Unlock()
		waits = append(waits, time.Until(until))
	}
	// The wait grows with every answer that did not come.
	if waits[1] < waits[0]+20*time.Millisecond {
		t.Errorf("the second wait is %v, want it to be longer than the first (%v)",
			waits[1], waits[0])
	}
	if waits[2] < waits[1]+80*time.Millisecond {
		t.Errorf("the third wait is %v, want it to be longer than the second (%v)",
			waits[2], waits[1])
	}
	// The last value of the backoff repeats.
	if waits[len(waits)-1] > waits[len(waits)-2]+time.Millisecond {
		t.Errorf("the last wait is %v, want it to hold the wait before (%v)",
			waits[len(waits)-1], waits[len(waits)-2])
	}
}

// The default backoff is 30 s, then 1, 2 and 4 minutes, then 5 minutes.
func TestDefaultBackoff(t *testing.T) {
	want := []time.Duration{
		30 * time.Second,
		time.Minute,
		2 * time.Minute,
		4 * time.Minute,
		5 * time.Minute,
	}
	if !slices.Equal(defaultBackoff, want) {
		t.Errorf("the backoff is %v, want %v", defaultBackoff, want)
	}
}

// The engine stops on the same recording three times: the recording fails.
func TestEngineStoppedThreeTimes(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{Drop: true})
	h := newHarness(t)
	job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})

	q := h.queue(fake.server.URL)
	h.start(t, q)
	waitFor(t, 5*time.Second, "the recording failed", func() bool {
		return h.stateOf(t, job.ID) == store.StateFailed
	})

	if got := h.job(t, job.ID).Error; got != FailStopped {
		t.Errorf("the error is %q, want %q", got, FailStopped)
	}
	if n := fake.engine.Requests(); n != MaxAttempts {
		t.Errorf("the engine got %d requests, want %d", n, MaxAttempts)
	}
}

// A cancel closes the connection to the engine, and the recording is gone.
func TestCancelRunning(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{Hold: true})
	h := newHarness(t)
	job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})

	q := h.queue(fake.server.URL)
	h.start(t, q)
	// The recording is at the engine: the file arrived and the answer is
	// held back.
	waitFor(t, 5*time.Second, "the request at the engine", func() bool {
		return fake.engine.Last().FileBytes > 0
	})

	if err := q.Cancel(context.Background(), "alice", job.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	waitFor(t, time.Second, "the recording canceled", func() bool {
		return h.stateOf(t, job.ID) == store.StateCanceled
	})
	// The engine saw the connection close.
	waitFor(t, time.Second, "the engine saw the connection close", func() bool {
		return fake.engine.Last().Closed
	})
	// The recording and the work file are gone.
	if !gone(t, files.Tone) {
		t.Error("the upload is still there")
	}
	waitFor(t, time.Second, "the work file gone", func() bool {
		return gone(t, workPath(h.state, job.ID))
	})
}

// A recording that waits is canceled without the engine hearing of it.
func TestCancelQueued(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{Answer: answer(t)})
	h := newHarness(t)
	job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})

	// The queue is not started: nobody takes the recording, and the cancel
	// must not reach the engine either.
	q := h.queue(fake.server.URL)
	if err := q.Cancel(context.Background(), "alice", job.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if got := h.stateOf(t, job.ID); got != store.StateCanceled {
		t.Errorf("the state is %q, want %q", got, store.StateCanceled)
	}
	if !gone(t, files.Tone) {
		t.Error("the upload is still there")
	}
	if n := fake.engine.Requests(); n != 0 {
		t.Errorf("the engine got %d requests, want 0", n)
	}
}

// Only the owner may cancel a recording, and only one that is not finished.
func TestCancelOthers(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{Answer: answer(t)})
	h := newHarness(t)
	job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})

	q := h.queue(fake.server.URL)
	h.start(t, q)
	waitFor(t, 5*time.Second, "the recording done", func() bool {
		return h.stateOf(t, job.ID) == store.StateDone
	})

	// Another person's recording is not there.
	if err := q.Cancel(context.Background(), "bob", job.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("the cancel of another person's recording: err = %v, want ErrNotFound", err)
	}
	// A finished recording cannot be canceled.
	if err := q.Cancel(context.Background(), "alice", job.ID); !errors.Is(err, store.ErrState) {
		t.Errorf("the cancel of a done recording: err = %v, want ErrState", err)
	}
	if got := h.stateOf(t, job.ID); got != store.StateDone {
		t.Errorf("the state is %q, want %q", got, store.StateDone)
	}
}

// The service stopping puts a running recording back into the queue, and the
// attempt it made is taken back.
func TestShutdownRequeues(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{Hold: true})
	h := newHarness(t)
	job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})

	q := h.queue(fake.server.URL)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		q.Run(ctx)
	}()
	// The recording is at the engine: the file arrived and the answer is
	// held back.
	waitFor(t, 5*time.Second, "the request at the engine", func() bool {
		return fake.engine.Last().FileBytes > 0
	})

	cancel()
	<-done
	waitFor(t, 5*time.Second, "the recording back in the queue", func() bool {
		return h.stateOf(t, job.ID) == store.StateQueued
	})
	if got := h.job(t, job.ID).Attempts; got != 0 {
		t.Errorf("attempts = %d, want 0", got)
	}
}

// A recording that was running when the service stopped runs again, and its
// stale work file is gone.
func TestRecoverOnStart(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{Hold: true})
	h := newHarness(t)
	// The recording was at the engine when the service stopped.
	stale := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})
	if _, err := h.store.Claim(context.Background()); err != nil {
		t.Fatalf("claim: %v", err)
	}
	// The stale work file is a directory on purpose: ffmpeg cannot write over
	// a directory, so the recording only reaches the engine when the queue
	// removed the stale path before it wrote the new one.
	if err := os.MkdirAll(workPath(h.state, stale.ID), 0o700); err != nil {
		t.Fatal(err)
	}
	// A second recording of the same person waits behind it.
	second := h.create(t, store.NewJob{Owner: "alice", Name: "second.wav", UploadPath: files.Tone})

	q := h.queue(fake.server.URL)
	h.start(t, q)

	// The sound is taken out again: the new work file replaces the stale
	// path.
	waitFor(t, 5*time.Second, "the sound taken out", func() bool {
		if h.stateOf(t, stale.ID) == store.StateFailed {
			return true
		}
		info, err := os.Stat(workPath(h.state, stale.ID))
		return err == nil && info.Mode().IsRegular()
	})
	j := h.job(t, stale.ID)
	if j.State == store.StateFailed {
		t.Fatalf("the recovered recording failed: %s", j.Error)
	}
	info, err := os.Stat(workPath(h.state, stale.ID))
	if err != nil {
		t.Fatalf("the work file: %v", err)
	}
	if !info.Mode().IsRegular() {
		t.Errorf("the work file is %v, want a regular file", info.Mode())
	}
	// The recovered recording runs first: the other one still waits.
	if got := h.stateOf(t, second.ID); got != store.StateQueued {
		t.Errorf("the second recording is %q, want %q", got, store.StateQueued)
	}
}

// The archive is told about the recording as it is now: it is done, and the
// moment of its end is there.
func TestArchiveIsToldTheDoneRecording(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{Answer: answer(t)})
	h := newHarness(t)
	job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})

	q := h.queue(fake.server.URL)
	h.start(t, q)
	waitFor(t, 5*time.Second, "the recording done", func() bool {
		return h.stateOf(t, job.ID) == store.StateDone
	})
	waitFor(t, time.Second, "the archive told", func() bool {
		return h.archive.count() == 1
	})

	got := h.archive.last()
	if got.State != store.StateDone {
		t.Errorf("the archive got the state %q, want %q", got.State, store.StateDone)
	}
	if got.FinishedAt.IsZero() {
		t.Error("the archive got no moment of the end")
	}
	if got.Elapsed == 0 {
		t.Error("the archive got no length of the work")
	}
}

// The work file has the mode the files of the state directory have.
func TestWorkFileMode(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{Hold: true})
	h := newHarness(t)
	job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})

	q := h.queue(fake.server.URL)
	h.start(t, q)
	// The recording is at the engine, so the work file is there.
	waitFor(t, 5*time.Second, "the request at the engine", func() bool {
		return fake.engine.Last().FileBytes > 0
	})
	info, err := os.Stat(workPath(h.state, job.ID))
	if err != nil {
		t.Fatalf("the work file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("the work file has the mode %v, want 0600", info.Mode().Perm())
	}
}

// The queue tells the browser that the worker is free again: every change of
// the queue reaches it.
func TestWorkerFreeIsTold(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{Answer: answer(t)})
	h := newHarness(t)
	job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})

	var mu sync.Mutex
	var busy []bool
	var q *Queue
	q = New(Options{
		Store:     h.store,
		Instances: []string{fake.server.URL},
		StateDir:  h.state,
		Archive:   h.archive,
		Notify: func() {
			mu.Lock()
			defer mu.Unlock()
			for _, s := range q.Status() {
				busy = append(busy, s.Busy)
			}
		},
		Backoff: []time.Duration{50 * time.Millisecond},
	})
	h.start(t, q)
	waitFor(t, 5*time.Second, "the recording done", func() bool {
		return h.stateOf(t, job.ID) == store.StateDone
	})
	waitFor(t, time.Second, "the worker free", func() bool {
		return !q.Status()[0].Busy
	})

	mu.Lock()
	defer mu.Unlock()
	if len(busy) == 0 {
		t.Fatal("the queue did not notify")
	}
	if busy[len(busy)-1] {
		t.Error("the last notification says the worker is busy, want it to be free")
	}
}

// A vocabulary that cannot be read does not fail the recording: the
// vocabulary is an aid and not the recording.
func TestVocabularyNotReadable(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{Answer: answer(t)})
	h := newHarness(t)
	// A vocabulary that is larger than the limit.
	if err := os.MkdirAll(filepath.Dir(vocab.Path(h.state, "alice")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vocab.Path(h.state, "alice"),
		bytes.Repeat([]byte("word\n"), 20000), 0o600); err != nil {
		t.Fatal(err)
	}
	job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})

	q := h.queue(fake.server.URL)
	h.start(t, q)
	waitFor(t, 5*time.Second, "the recording done", func() bool {
		return h.stateOf(t, job.ID) == store.StateDone
	})
	if got := h.job(t, job.ID).Vocabulary; got != "" {
		t.Errorf("the vocabulary of the recording is %q, want it to be empty", got)
	}
}

// A transcript that cannot be saved leaves the recording in no state that
// nothing owns: it fails with the reason.
func TestTranscriptNotSaved(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{Answer: answer(t)})
	h := newHarness(t)
	job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})

	// The transcript table refuses every row, so that the transcript
	// cannot be saved while the rest of the database works.
	db := rawDB(t, h.dbDir)
	if _, err := db.Exec(`CREATE TRIGGER no_transcript BEFORE INSERT ON transcript
		BEGIN SELECT RAISE(ABORT, 'the transcript table is closed'); END`); err != nil {
		t.Fatal(err)
	}

	q := h.queue(fake.server.URL)
	h.start(t, q)
	waitFor(t, 5*time.Second, "the recording failed", func() bool {
		return h.stateOf(t, job.ID) == store.StateFailed
	})
	if got := h.job(t, job.ID).Error; got == "" {
		t.Error("the recording failed without a reason")
	}
}

// The worker sleeps when the instance does not answer and there is nothing
// to do: it asks the store for work that is not there, and then for the next
// one, and the next one.
func TestIdleWorkerDoesNotSpin(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{Drop: true})
	h := newHarness(t)
	job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})

	q := h.queue(fake.server.URL)
	h.start(t, q)
	// The engine stops on the recording three times: the recording fails
	// and the instance does not answer.
	waitFor(t, 10*time.Second, "the recording failed", func() bool {
		return h.stateOf(t, job.ID) == store.StateFailed
	})

	// The worker waits for the instance and for the queue. It does no work
	// while nothing waits.
	before := cpu()
	time.Sleep(time.Second)
	if used := cpu() - before; used > 250*time.Millisecond {
		t.Errorf("the worker used %v of CPU in a second, want it to sleep", used)
	}
}

// A cancel of a recording that a worker takes in the same moment is not
// lost: the recording is canceled either way.
func TestCancelWhileTaken(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{Answer: answer(t)})
	h := newHarness(t)

	// The claim of a worker takes its time, so that the cancel is in the
	// middle of it: the worker has the recording, and the cancel does not
	// know it yet.
	db := rawDB(t, h.dbDir)
	if _, err := db.Exec(`CREATE TRIGGER slow_claim AFTER UPDATE OF state ON job
		WHEN NEW.state = 'running'
		BEGIN
			WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 500000)
			SELECT count(*) FROM c;
		END`); err != nil {
		t.Fatal(err)
	}

	q := h.queue(fake.server.URL)
	h.start(t, q)

	for range 3 {
		// Every recording has a file of its own, so that the deletion of
		// one does not break the others.
		upload := filepath.Join(t.TempDir(), "tone.wav")
		b, err := os.ReadFile(files.Tone)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(upload, b, 0o600); err != nil {
			t.Fatal(err)
		}
		job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: upload})
		// The worker takes the recording while the cancel is on its way.
		q.Wake()
		runtime.Gosched()
		if err := q.Cancel(context.Background(), "alice", job.ID); err != nil {
			t.Fatalf("Cancel: %v", err)
		}
		waitFor(t, 5*time.Second, "the recording canceled", func() bool {
			return h.stateOf(t, job.ID) == store.StateCanceled
		})
		// And it stays canceled: the worker does not take it over.
		time.Sleep(300 * time.Millisecond)
		if got := h.stateOf(t, job.ID); got != store.StateCanceled {
			t.Errorf("the recording is %q after the cancel, want %q", got, store.StateCanceled)
		}
	}
}

// A cancel that waits for the engine meets a worker that puts the recording
// back into the queue, because the engine refused it: the cancel ends the
// recording there instead of waiting for a worker that is not coming.
//
// The test plays the worker by hand, so that the order is fixed: the recording
// is at the engine, the cancel is waiting, and only then does the engine
// refuse. The worker is not started, because a started one would take the
// recording again and the cancel would reach it at the engine.
func TestACancelCatchesARequeuedJob(t *testing.T) {
	files := mediatest.Files(t)
	h := newHarness(t)
	job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})
	q := h.queue("http://127.0.0.1:1")

	// A worker takes the recording and is at the engine. Its request ends
	// when the cancel closes it, and that is how the test learns that the
	// cancel is waiting.
	if _, err := h.store.Claim(context.Background()); err != nil {
		t.Fatal(err)
	}
	reached := make(chan struct{})
	var once sync.Once
	q.setRunning(job.ID, &running{cancel: func() { once.Do(func() { close(reached) }) }})

	result := make(chan error, 1)
	go func() {
		result <- q.Cancel(context.Background(), "alice", job.ID)
	}()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("the cancel did not reach the engine")
	}

	// The engine refuses, and the worker puts the recording back into the
	// queue, with the instance in its backoff.
	q.clearRunning(job.ID)
	if err := h.store.Requeue(context.Background(), job.ID, false); err != nil {
		t.Fatal(err)
	}
	q.down(0, whisper.ErrRefused)

	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("Cancel: %v", err)
		}
	case <-time.After(cancelWait + 5*time.Second):
		t.Fatal("the cancel did not come back")
	}
	if got := h.stateOf(t, job.ID); got != store.StateCanceled {
		t.Errorf("the recording is %q, want %q", got, store.StateCanceled)
	}
	if !gone(t, files.Tone) {
		t.Error("the upload is still there")
	}
}

// The answer cannot be written: the failure is its kind and not the raw words
// of the program, which name the server's paths.
func TestStoreFailureIsAKind(t *testing.T) {
	files := mediatest.Files(t)
	fake := newFake(t, fakeengine.Options{Answer: answer(t)})
	h := newHarness(t)
	// A file where the directory of the transcripts belongs: the answer
	// cannot be written there.
	if err := os.WriteFile(filepath.Join(h.state, "transcripts"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	job := h.create(t, store.NewJob{Owner: "alice", Name: "tone.wav", UploadPath: files.Tone})

	q := h.queue(fake.server.URL)
	h.start(t, q)
	waitFor(t, 5*time.Second, "the recording failed", func() bool {
		return h.stateOf(t, job.ID) == store.StateFailed
	})

	if got := h.job(t, job.ID).Error; got != FailWrite {
		t.Errorf("the error is %q, want %q", got, FailWrite)
	}
}

// A file in uploads/ that no recording points to is what an upload leaves
// when the service stops in the middle of it, and nothing else would ever
// remove it. The sweep at the start moves it to uploads/.orphaned/<person>/
// and keeps the files of the recordings. It moves rather than deletes: the
// match is on the path text, and a state directory that was once reached by
// another path would make every recording look like a leftover.
func TestTheUploadsWithoutAJobGo(t *testing.T) {
	h := newHarness(t)
	dir := filepath.Join(h.state, "uploads", "alice")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("sound"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	kept := write("kept.wav")
	stray := write("stray.wav")
	// A directory and a link are not files of an upload: they stay.
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	inner := filepath.Join(sub, "inner.wav")
	if err := os.WriteFile(inner, []byte("sound"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.wav")
	if err := os.Symlink(kept, link); err != nil {
		t.Fatal(err)
	}
	h.create(t, store.NewJob{Owner: "alice", Name: "kept.wav", UploadPath: kept})

	// A file that an earlier sweep moved aside stays where it is: the
	// .orphaned directory is not a person's and is never swept.
	aside := filepath.Join(h.state, "uploads", ".orphaned", "alice")
	if err := os.MkdirAll(aside, 0o700); err != nil {
		t.Fatal(err)
	}
	earlier := filepath.Join(aside, "earlier.wav")
	loose := filepath.Join(h.state, "uploads", ".orphaned", "loose.wav")
	for _, path := range []string{earlier, loose} {
		if err := os.WriteFile(path, []byte("sound"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	h.queue().SweepUploads(context.Background())

	if _, err := os.Stat(stray); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file without a recording is still there: %v", err)
	}
	moved := filepath.Join(aside, "stray.wav")
	if got, err := os.ReadFile(moved); err != nil || string(got) != "sound" {
		t.Errorf("the file without a recording is not in %s: %q, %v", aside, got, err)
	}
	for _, path := range []string{kept, inner, link, earlier, loose} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s was removed: %v", path, err)
		}
	}
	if _, err := os.Stat(filepath.Join(h.state, "uploads", ".orphaned", ".orphaned")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the sweep went into its own directory: %v", err)
	}
}

// A file of the same name that an earlier sweep moved aside is not
// overwritten: the second file stays where it is.
func TestTheSweepOverwritesNothing(t *testing.T) {
	h := newHarness(t)
	dir := filepath.Join(h.state, "uploads", "alice")
	aside := filepath.Join(h.state, "uploads", ".orphaned", "alice")
	for _, d := range []string{dir, aside} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	stray := filepath.Join(dir, "stray.wav")
	earlier := filepath.Join(aside, "stray.wav")
	if err := os.WriteFile(stray, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(earlier, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	h.queue().SweepUploads(context.Background())

	if got, err := os.ReadFile(earlier); err != nil || string(got) != "old" {
		t.Errorf("the earlier file is %q, %v; want %q", got, err, "old")
	}
	if got, err := os.ReadFile(stray); err != nil || string(got) != "new" {
		t.Errorf("the second file is %q, %v; want it left in place", got, err)
	}
}
