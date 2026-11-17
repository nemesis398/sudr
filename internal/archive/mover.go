// SPDX-License-Identifier: AGPL-3.0-or-later

package archive

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/nemesis398/sudr/internal/say"
	"github.com/nemesis398/sudr/internal/store"
)

// retryEvery is how long the wait is before the recordings that wait for an
// archive are tried again (spec §5.7).
const retryEvery = 15 * time.Minute

// ErrNotWaiting is what a retry gives back for a recording that does not wait
// for an archive: it is not done yet, it is in the archive already, or
// another move of it is under way.
var ErrNotWaiting = errors.New("archive: the recording does not wait for an archive")

// Mover moves the recording of a finished job off the server: into the
// archive of its person, or into nothing (spec §5.5).
type Mover struct {
	// Store is the database the recordings are in.
	Store *store.Store
	// StateDir is the state directory; the archive of a person is a file in
	// it.
	StateDir string
	// Notify tells the browser that something changed.
	Notify func()
	// Open opens the place a recording goes into. It is the package's Open
	// unless the caller gives its own.
	Open func(Config) (Store, error)
	// Forbidden are the host:port pairs an archive may not name (see
	// Check). A configuration saved before they were refused is refused
	// again here, so that it is never written to.
	Forbidden []string

	once sync.Once
	wake chan struct{}

	// mu guards moving.
	mu sync.Mutex
	// moving holds the jobs whose recording is being moved right now, so
	// that two moves of one job never overlap and write it twice.
	moving map[int64]struct{}
}

// AfterDone is called when a job is done. The recording of a done job goes
// into the archive of its person, or is deleted when the person has no
// archive.
//
// A job that is not done keeps its recording: a failed job has no
// transcript to stand in for it, and a canceled one has none either.
func (m *Mover) AfterDone(ctx context.Context, j store.Job) {
	if j.State != store.StateDone {
		return
	}
	if !m.begin(j.ID) {
		return
	}
	defer m.end(j.ID)
	if err := m.move(ctx, j); err != nil {
		// The recording waits for its archive: the retry loop takes it up
		// again.
		m.wakeUp()
	}
}

// RetryPending tries again the recordings that wait to be written into an
// archive (spec §5.7).
func (m *Mover) RetryPending(ctx context.Context) {
	list, err := m.Store.PendingArchive(ctx)
	if err != nil {
		slog.Error("the recordings that wait for an archive could not be read", "error", err)
		return
	}
	for _, j := range list {
		m.retry(ctx, j.ID)
	}
}

// RetryOne tries again the recording of one job that waits for its archive.
//
// It is what the panel of the admin does when a person asks for it. The
// retry loop of the service tries them all again every 15 minutes, but a
// person who waits does not wait for the clock.
//
// A job that does not wait for an archive is refused with ErrNotWaiting.
func (m *Mover) RetryOne(ctx context.Context, id int64) error {
	if !m.begin(id) {
		return ErrNotWaiting
	}
	defer m.end(id)
	j, err := m.Store.Job(ctx, id)
	if err != nil {
		return fmt.Errorf("archive: the recording %d could not be read: %w", id, err)
	}
	// The panel may be stale. Only a done job whose recording waits for its
	// archive is moved: for a queued job without an archive the move would
	// delete the only copy of the recording.
	if !waits(j) {
		return ErrNotWaiting
	}
	return m.move(ctx, j)
}

// retry moves the recording of a job that was listed as waiting for its
// archive. The job is read again once it is held, because a retry from the
// panel may have moved it since the list was made.
func (m *Mover) retry(ctx context.Context, id int64) {
	if !m.begin(id) {
		return
	}
	defer m.end(id)
	j, err := m.Store.Job(ctx, id)
	if err != nil {
		slog.Error("the recording could not be read", "job", id, "error", err)
		return
	}
	if !waits(j) {
		return
	}
	m.move(ctx, j)
}

// waits says whether the recording of a job waits for its archive.
func waits(j store.Job) bool {
	return j.State == store.StateDone && j.AudioState == store.AudioPending
}

// begin takes the right to move the recording of a job. It says false when
// another move of the same job is under way.
func (m *Mover) begin(id int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, busy := m.moving[id]; busy {
		return false
	}
	if m.moving == nil {
		m.moving = map[int64]struct{}{}
	}
	m.moving[id] = struct{}{}
	return true
}

// end gives the right to move the recording of a job back.
func (m *Mover) end(id int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.moving, id)
}

// DropPending takes the recordings of a person that wait for an archive off
// the server. It is what happens when the person takes their archive away
// (spec §5.5). The number of recordings that were waiting is given back.
func (m *Mover) DropPending(ctx context.Context, owner string) (int, error) {
	list, err := m.Store.PendingFor(ctx, owner)
	if err != nil {
		return 0, fmt.Errorf("the recordings that wait for an archive could not be read: %w", err)
	}
	n := 0
	for _, j := range list {
		if err := removeFile(j.UploadPath); err != nil {
			return n, fmt.Errorf("the recording %d could not be removed: %w", j.ID, err)
		}
		if err := m.Store.SetAudio(ctx, j.ID, store.AudioDeleted, "", ""); err != nil {
			return n, fmt.Errorf("the recording %d could not be marked: %w", j.ID, err)
		}
		n++
	}
	if n > 0 {
		m.notify()
	}
	return n, nil
}

// Run tries again the recordings that wait for an archive: once when the
// service starts, after every job that left one waiting, and every 15
// minutes while one waits (spec §5.7).
//
// The clock runs only while something waits, so that the service does not
// poll for nothing.
func (m *Mover) Run(ctx context.Context) {
	m.once.Do(func() { m.wake = make(chan struct{}, 1) })
	m.RetryPending(ctx)
	for {
		// The clock is armed only while a recording waits for an archive.
		var (
			timer *time.Timer
			tick  <-chan time.Time
		)
		if m.waiting(ctx) {
			timer = time.NewTimer(retryEvery)
			tick = timer.C
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return
		case <-m.wake:
			if timer != nil {
				timer.Stop()
			}
			m.RetryPending(ctx)
		case <-tick:
			m.RetryPending(ctx)
		}
	}
}

// move puts the recording of a job into the archive of its person, or takes
// it off the server when the person has no archive. The error is what kept
// the recording on the server. The caller holds the job with begin.
func (m *Mover) move(ctx context.Context, j store.Job) error {
	c, ok, err := Load(m.StateDir, j.Owner)
	if err != nil {
		slog.Error("the archive could not be read", "owner", j.Owner, "error", err)
		// The recording waits for its archive: the retry loop takes it
		// up again, and the page says why it stays.
		m.keep(ctx, j, err)
		return err
	}
	if !ok {
		m.remove(ctx, j)
		return nil
	}
	st, err := m.open(c)
	if err != nil {
		m.keep(ctx, j, err)
		return err
	}
	where, err := m.put(ctx, st, j)
	if err != nil {
		m.keep(ctx, j, err)
		return err
	}
	// The write has been said to have worked, so the local copy may go.
	if err := removeFile(j.UploadPath); err != nil {
		// The recording is in the archive, so it is not written there a
		// second time. The local copy stays, and the database says so: the
		// recording is still on the server.
		slog.Error("the recording could not be removed", "job", j.ID, "error", err)
		m.setAudio(ctx, j.ID, store.AudioKept, where, "")
		return nil
	}
	m.setAudio(ctx, j.ID, store.AudioArchived, where, "")
	return nil
}

// put writes the recording of a job into the place and gives the place of the
// file back.
func (m *Mover) put(ctx context.Context, st Store, j store.Job) (string, error) {
	// The name is the day of the upload and the name of the recording.
	name := FileName(j.CreatedAt.Local(), j.Name, 1)
	f, err := os.Open(j.UploadPath)
	if err != nil {
		return "", fmt.Errorf("the recording %d could not be read: %w", j.ID, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("the recording %d could not be read: %w", j.ID, err)
	}
	where, err := st.Put(ctx, name, f, info.Size())
	if err != nil {
		return "", err
	}
	return st.Describe() + "/" + where, nil
}

// removeFile takes a file away and says whether it went.
//
// A file that is not there is not an error: it is gone either way.
func removeFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// remove takes the recording of a job off the server. The transcript stays.
func (m *Mover) remove(ctx context.Context, j store.Job) {
	if err := removeFile(j.UploadPath); err != nil {
		slog.Error("the recording could not be removed", "job", j.ID, "error", err)
		m.setAudio(ctx, j.ID, store.AudioKept, "", "")
		return
	}
	m.setAudio(ctx, j.ID, store.AudioDeleted, "", "")
}

// keep leaves the recording on the server and says why.
func (m *Mover) keep(ctx context.Context, j store.Job, err error) {
	slog.Error("the archive refused the recording", "job", j.ID, "owner", j.Owner, "error", err)
	m.setAudio(ctx, j.ID, store.AudioPending, "", fmt.Sprintf(say.ErrArchiveRefused, err))
}

// setAudio says where the recording of a job is and tells the browser.
func (m *Mover) setAudio(ctx context.Context, id int64, state, where, reason string) {
	if err := m.Store.SetAudio(ctx, id, state, where, reason); err != nil {
		slog.Error("the recording could not be marked", "job", id, "error", err)
		return
	}
	m.notify()
}

// open opens the place a recording goes into.
func (m *Mover) open(c Config) (Store, error) {
	if err := Check(c, m.Forbidden); err != nil {
		return nil, err
	}
	if m.Open != nil {
		return m.Open(c)
	}
	return Open(c)
}

// notify tells the browser that something changed.
func (m *Mover) notify() {
	if m.Notify != nil {
		m.Notify()
	}
}

// waiting says whether a recording waits for an archive.
func (m *Mover) waiting(ctx context.Context) bool {
	list, err := m.Store.PendingArchive(ctx)
	if err != nil {
		slog.Error("the recordings that wait for an archive could not be read", "error", err)
		return false
	}
	return len(list) > 0
}

// wakeUp tells the retry loop that a recording waits for an archive.
func (m *Mover) wakeUp() {
	m.once.Do(func() { m.wake = make(chan struct{}, 1) })
	select {
	case m.wake <- struct{}{}:
	default:
	}
}
