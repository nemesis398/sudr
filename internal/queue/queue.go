// SPDX-License-Identifier: AGPL-3.0-or-later

// Package queue works the recordings of the household through the engines.
//
// One worker works one engine instance. A worker takes the recording whose
// owner waited longest, turns it into 16 kHz mono FLAC, sends it to its
// instance and stores what comes back. When an instance does not answer, the
// worker waits before it tries it again. When it stops on the same recording
// three times, the recording fails.
package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nemesis398/sudr/internal/store"
	"github.com/nemesis398/sudr/internal/whisper"
)

// MaxAttempts is how often the engine may stop on the same recording before
// the recording fails.
const MaxAttempts = 3

// ErrCancelTimeout is a recording that did not stop at the engine in the time
// a cancel waits for it. The caller turns it into a sentence, so the text
// stays inside the package and repeats none of the sentences the interface
// shows.
var ErrCancelTimeout = errors.New("queue: the recording did not stop in time")

// defaultBackoff is how long a worker waits before it tries an instance that
// did not answer again: 30 s, then 1, 2 and 4 minutes, and from then on every
// 5 minutes.
var defaultBackoff = []time.Duration{
	30 * time.Second,
	time.Minute,
	2 * time.Minute,
	4 * time.Minute,
	5 * time.Minute,
}

// cancelWait is how long a cancel waits for the worker to close the
// connection to the engine, and cancelPoll is how often it looks.
const (
	cancelWait = 5 * time.Second
	cancelPoll = 5 * time.Millisecond
)

// Engine is the engine a worker talks to. The whisper client implements it
// in the service and the fake engine behind that client stands in for it in
// the tests. The queue asks for a transcript and knows nothing about http.
type Engine interface {
	Transcribe(ctx context.Context, r whisper.Request) ([]byte, error)
}

// Archiver is what happens to a recording once its transcript is saved: it
// goes to the archive of its owner, or it is deleted. The queue does not
// know how: the archive's mover implements this interface.
type Archiver interface {
	AfterDone(ctx context.Context, j store.Job)
}

// Options is how the queue is built.
type Options struct {
	// Store holds the recordings and their transcripts.
	Store *store.Store
	// Instances are the engines to work on, one worker each.
	Instances []string
	// StateDir is where the work files and the transcripts live.
	StateDir string
	// Engine builds the client of an instance. A nil Engine takes the
	// client of the package whisper, which is what the service uses, so
	// that the service has one thing to name and the tests have another.
	Engine func(base string) Engine
	// Archive is told about every recording that is done. A nil Archive
	// leaves the recording where it is.
	Archive Archiver
	// Notify is called after every change of state.
	Notify func()
	// Backoff is how long a worker waits before it tries an instance that did
	// not answer again. The last value repeats. A nil Backoff means
	// defaultBackoff. It is an option because the tests need a wait of
	// milliseconds.
	Backoff []time.Duration
}

// InstanceStatus is what the footer shows about an instance: whether its
// worker is busy, when it is tried again and what it said the last time.
type InstanceStatus struct {
	Base      string
	Busy      bool
	DownUntil time.Time
	LastError string
}

// Queue works the recordings of the household through the engines. It is safe
// for concurrent use.
type Queue struct {
	store    *store.Store
	stateDir string
	engines  []Engine
	bases    []string
	archive  Archiver
	notify   func()
	backoff  []time.Duration

	mu sync.Mutex
	// instances are the engines and what their workers know about them.
	instances []instance
	// running holds the recordings that are at the engine, by their number.
	running map[int64]*running
}

// instance is one engine and what its worker knows about it. The fields that
// change while the queue runs are guarded by the lock of the queue.
type instance struct {
	// base is the address of the engine.
	base string
	// engine talks to it.
	engine Engine
	// wake tells the worker that there is something to do.
	wake chan struct{}

	// busy says the worker holds a recording.
	busy bool
	// downUntil is when the worker tries the instance again.
	downUntil time.Time
	// lastError is what the instance did the last time it did not answer.
	lastError string
	// step is the backoff step: how often the instance did not answer.
	step int
}

// New builds the queue.
func New(o Options) *Queue {
	q := &Queue{
		store:    o.Store,
		stateDir: o.StateDir,
		archive:  o.Archive,
		notify:   o.Notify,
		backoff:  o.Backoff,
		running:  map[int64]*running{},
	}
	if len(q.backoff) == 0 {
		q.backoff = defaultBackoff
	}
	build := o.Engine
	if build == nil {
		build = func(base string) Engine { return whisper.New(base) }
	}
	for _, base := range o.Instances {
		q.instances = append(q.instances, instance{
			base:   base,
			engine: build(base),
			wake:   make(chan struct{}, 1),
		})
	}
	return q
}

// Run recovers the recordings that were running when the service stopped and
// then works the queue, one worker per instance, until ctx ends.
func (q *Queue) Run(ctx context.Context) {
	// The work directory holds the sound of the recordings that are running.
	if err := os.MkdirAll(filepath.Join(q.stateDir, "work"), 0o700); err != nil {
		slog.Error("make work directory", "error", err)
	}
	q.recover(ctx)
	// The recordings that wait are taken right away: nobody has to wake the
	// workers for them.
	q.Wake()

	var wg sync.WaitGroup
	for i := range q.instances {
		wg.Add(1)
		go func() {
			defer wg.Done()
			q.worker(ctx, i)
		}()
	}
	wg.Wait()
}

// orphaned is the directory under uploads/ that the sweep moves leftover
// files into, one subdirectory per person. A person's name never starts
// with a dot, so it cannot be a person's directory.
const orphaned = ".orphaned"

// SweepUploads moves the files in uploads/<person>/ that no recording points
// to into uploads/.orphaned/<person>/. An upload that was in flight when the
// service stopped leaves such a file, and nothing else would remove it.
//
// It moves and does not delete: a file is matched on the text of its path,
// and a state directory that was once reached by another path would make
// every recording look like a leftover. A file of the same name that is
// already in .orphaned is not overwritten: the leftover stays where it is.
//
// It has to run before the server takes requests: a file that is being
// uploaded has no recording until the upload is done, and the sweep would take
// it for a leftover. Directories and anything that is not a regular file stay.
func (q *Queue) SweepUploads(ctx context.Context) {
	known, err := q.store.UploadPaths(ctx)
	if err != nil {
		slog.Error("sweep uploads", "error", err)
		return
	}

	root := filepath.Join(q.stateDir, "uploads")
	people, err := os.ReadDir(root)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Error("read upload directory", "path", root, "error", err)
		}
		return
	}
	for _, person := range people {
		if !person.IsDir() || person.Name() == orphaned {
			continue
		}
		dir := filepath.Join(root, person.Name())
		files, err := os.ReadDir(dir)
		if err != nil {
			slog.Error("read upload directory", "path", dir, "error", err)
			continue
		}
		aside := filepath.Join(root, orphaned, person.Name())
		for _, f := range files {
			path := filepath.Join(dir, f.Name())
			if !f.Type().IsRegular() || known[path] {
				continue
			}
			if err := os.MkdirAll(aside, 0o700); err != nil {
				slog.Error("make orphaned directory", "path", aside, "error", err)
				break
			}
			to := filepath.Join(aside, f.Name())
			if _, err := os.Lstat(to); !errors.Is(err, os.ErrNotExist) {
				slog.Error("move orphaned upload", "path", path, "to", to, "error", "the target is taken")
				continue
			}
			if err := os.Rename(path, to); err != nil {
				slog.Error("move orphaned upload", "path", path, "to", to, "error", err)
				continue
			}
			slog.Info("move orphaned upload", "path", path, "to", to)
		}
	}
}

// recover puts the recordings that were running when the service stopped back
// into the queue of their person and deletes their work files.
func (q *Queue) recover(ctx context.Context) {
	jobs, err := q.store.Recover(ctx)
	if err != nil {
		slog.Error("recover running recordings", "error", err)
		return
	}
	for _, j := range jobs {
		remove(q.workPath(j.ID))
	}
	if len(jobs) > 0 {
		q.changed()
	}
}

// Wake tells the workers that there is something to do.
func (q *Queue) Wake() {
	for _, in := range q.instances {
		select {
		case in.wake <- struct{}{}:
		default:
		}
	}
}

// Status is what the workers know about the instances.
func (q *Queue) Status() []InstanceStatus {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]InstanceStatus, 0, len(q.instances))
	for _, in := range q.instances {
		out = append(out, InstanceStatus{
			Base:      in.base,
			Busy:      in.busy,
			DownUntil: in.downUntil,
			LastError: in.lastError,
		})
	}
	return out
}

// Cancel stops a recording. A recording that waits is canceled right away and
// its file is deleted; a recording that is at the engine has its connection
// closed.
//
// Only the owner may cancel a recording, and only one that is not finished: a
// recording of somebody else is not there, and a finished one cannot be
// canceled.
func (q *Queue) Cancel(ctx context.Context, owner string, id int64) error {
	job, err := q.store.Own(ctx, owner, id)
	if err != nil {
		return err
	}
	switch job.State {
	case store.StateDone, store.StateFailed, store.StateCanceled:
		return store.ErrState
	case store.StateQueued, store.StatePaused:
		// The cancel is one write with the state in it: a recording that
		// a worker takes in the meantime is at the engine, and the cancel
		// has to stop it there.
		canceled, err := q.cancelWaiting(ctx, job)
		if err != nil {
			return err
		}
		if canceled {
			return nil
		}
		// The worker took the recording in the meantime, so the cancel
		// goes the other way around.
	}

	// The recording is at the engine: the worker closes the connection and
	// deletes the files. Wait for it, so that the recording is canceled when
	// the caller comes back.
	deadline := time.Now().Add(cancelWait)
	for {
		q.cancelRunning(id)
		now, err := q.store.Job(ctx, id)
		if err != nil {
			return err
		}
		switch now.State {
		case store.StateCanceled:
			return nil
		case store.StateDone, store.StateFailed:
			// The recording ended while the cancel was on its way: the
			// caller is told the state it has.
			return store.ErrState
		case store.StateQueued, store.StatePaused:
			// The engine refused the recording and the worker put it back
			// into the queue: no worker holds it, so the cancel ends it as
			// it does for any recording that waits.
			canceled, err := q.cancelWaiting(ctx, now)
			if err != nil {
				return err
			}
			if canceled {
				return nil
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return ErrCancelTimeout
		}
		time.Sleep(cancelPoll)
	}
}

// cancelWaiting cancels a recording that waits, in one write that carries the
// state, and deletes its file. It says false when a worker took the recording
// first.
func (q *Queue) cancelWaiting(ctx context.Context, job store.Job) (bool, error) {
	canceled, err := q.store.CancelWaiting(ctx, job.ID)
	if err != nil || !canceled {
		return false, err
	}
	remove(job.UploadPath)
	q.changed()
	return true, nil
}

// AtEngine gives the recordings that are at the engine, by their number.
//
// The panel of the admin asks it, so that it can tell a recording that is
// being worked on from one whose worker died: the first is in the map, the
// second is only in the database.
func (q *Queue) AtEngine() map[int64]bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make(map[int64]bool, len(q.running))
	for id := range q.running {
		out[id] = true
	}
	return out
}

// cancelRunning tells the worker of a recording that the person wants it to
// stop. It does nothing when the worker has not taken the recording yet.
func (q *Queue) cancelRunning(id int64) {
	q.mu.Lock()
	run, ok := q.running[id]
	q.mu.Unlock()
	if ok {
		run.cancelByUser()
	}
}

// setBusy says whether the worker of an instance holds a recording.
func (q *Queue) setBusy(index int, busy bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.instances[index].busy = busy
}

// setRunning remembers the recording that is at the engine, so that it can
// be canceled from the outside.
func (q *Queue) setRunning(id int64, run *running) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.running[id] = run
}

// clearRunning forgets a recording that is not at the engine any more.
func (q *Queue) clearRunning(id int64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.running, id)
}

// down remembers that an instance did not answer: the worker waits before it
// tries it again, and the footer says when.
func (q *Queue) down(index int, err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	s := &q.instances[index]
	step := min(s.step, len(q.backoff)-1)
	s.downUntil = time.Now().Add(q.backoff[step])
	s.lastError = err.Error()
	s.step++
}

// answered forgets that an instance did not answer: it answers again, so the
// wait is over and the step of the backoff starts at the beginning.
func (q *Queue) answered(index int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	s := &q.instances[index]
	s.downUntil = time.Time{}
	s.lastError = ""
	s.step = 0
}

// isDown says whether the worker of an instance is waiting for it.
func (q *Queue) isDown(index int) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return !q.instances[index].downUntil.IsZero()
}

// workPath is where the sound of a recording waits for the engine.
func (q *Queue) workPath(id int64) string {
	return filepath.Join(q.stateDir, "work", fmt.Sprintf("%d.flac", id))
}

// remove deletes a file. A file that is not there is not an error.
func remove(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Error("delete file", "path", path, "error", err)
	}
}

// changed says that something changed.
func (q *Queue) changed() {
	if q.notify != nil {
		q.notify()
	}
}
