// SPDX-License-Identifier: AGPL-3.0-or-later

package archive

import (
	"context"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nemesis398/sudr/internal/archive/davtest"
	"github.com/nemesis398/sudr/internal/media/mediatest"
	"github.com/nemesis398/sudr/internal/store"
)

// The day in a file name is the local day, so the tests fix the local time.
// The times in the database are UTC (spec §5.1).
func local(t *testing.T) {
	t.Helper()
	old := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = old })
}

// mover holds what the tests of the mover need.
type mover struct {
	mover    *Mover
	dav      *davtest.Server
	address  string
	store    *store.Store
	notified int
}

// newMover makes a mover with a store, a state directory and a place to put
// the recordings in.
func newMover(t *testing.T) *mover {
	t.Helper()
	local(t)

	s, err := store.Open(t.TempDir(), func() time.Time {
		return time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })

	dav := davtest.New("alice", "alice-pass-1")
	address := httptestServer(t, dav)

	m := &mover{dav: dav, address: address, store: s}
	m.mover = &Mover{
		Store:    s,
		StateDir: t.TempDir(),
		Notify:   func() { m.notified++ },
		// The place is opened with the config of the person, so that the
		// test sees that the right archive is used.
		Open: func(c Config) (Store, error) {
			if c.Kind != "webdav" {
				t.Fatalf("the archive is a %q, want webdav", c.Kind)
			}
			return Open(c)
		},
	}
	return m
}

// archive gives the person an archive that is the place of the test.
func (m *mover) archive(t *testing.T, owner string) {
	t.Helper()
	err := Save(m.mover.StateDir, owner, Config{
		Kind:     "webdav",
		Address:  m.address,
		User:     "alice",
		Password: "alice-pass-1",
	})
	if err != nil {
		t.Fatal(err)
	}
}

// upload makes a recording on disk: a real media file under the name the
// person gave it.
func upload(t *testing.T, files mediatest.Set, name string) string {
	t.Helper()
	data, err := os.ReadFile(files.Tone)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// finished puts a recording into the state it has after the engine
// answered: done, with a transcript.
func finished(t *testing.T, s *store.Store, owner, name, path string) store.Job {
	t.Helper()
	j, err := s.CreateJob(context.Background(), store.NewJob{
		Owner:      owner,
		Name:       name,
		UploadPath: path,
		Bytes:      size(path),
	})
	if err != nil {
		t.Fatal(err)
	}
	row := store.TranscriptRow{Language: "german", Duration: 2, Words: 1}
	if err := s.SaveTranscript(context.Background(), j.ID, row, nil, 1); err != nil {
		t.Fatal(err)
	}
	got, err := s.Job(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// size gives the length of a file.
func size(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// gone says whether a file is not there any more.
func gone(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, fs.ErrNotExist)
}

// TestMoverDeletesWithoutArchive checks the rule of a person without an
// archive: the recording goes, the transcript stays.
func TestMoverDeletesWithoutArchive(t *testing.T) {
	m := newMover(t)
	files := mediatest.Files(t)
	path := upload(t, files, "interview.m4a")
	j := finished(t, m.store, "carol", "interview.m4a", path)

	m.mover.AfterDone(context.Background(), j)

	got, err := m.store.Job(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AudioState != store.AudioDeleted {
		t.Errorf("audio state = %q, want %q", got.AudioState, store.AudioDeleted)
	}
	if !gone(path) {
		t.Error("the recording is still on the server")
	}
	if m.notified == 0 {
		t.Error("the browser was not told")
	}
}

// TestMoverArchives checks the rule of a person with an archive: the
// recording goes there, and only then it leaves the server.
func TestMoverArchives(t *testing.T) {
	m := newMover(t)
	files := mediatest.Files(t)
	path := upload(t, files, "interview.m4a")
	j := finished(t, m.store, "carol", "interview.m4a", path)
	m.archive(t, "carol")
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	m.mover.AfterDone(context.Background(), j)

	files2 := m.dav.Files()
	got, ok := files2["sudr/2026-11-15 interview.m4a"]
	if !ok {
		t.Fatalf("the archive holds %v, want the recording", files2)
	}
	if string(got) != string(want) {
		t.Error("the archive holds another recording")
	}

	job, err := m.store.Job(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if job.AudioState != store.AudioArchived {
		t.Errorf("audio state = %q, want %q", job.AudioState, store.AudioArchived)
	}
	if job.ArchivedTo == "" {
		t.Error("the place of the recording is not named")
	}
	if !strings.Contains(job.ArchivedTo, m.address) {
		t.Errorf("archived to = %q, want the place %q", job.ArchivedTo, m.address)
	}
	if !gone(path) {
		t.Error("the recording is still on the server")
	}
}

// TestMoverKeepsOnFailure checks that a recording is never lost because a
// network was down: it stays on the server and the job says why.
func TestMoverKeepsOnFailure(t *testing.T) {
	m := newMover(t)
	files := mediatest.Files(t)
	path := upload(t, files, "interview.m4a")
	j := finished(t, m.store, "carol", "interview.m4a", path)
	m.archive(t, "carol")
	m.dav.Fail(503)

	m.mover.AfterDone(context.Background(), j)

	got, err := m.store.Job(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AudioState != store.AudioPending {
		t.Errorf("audio state = %q, want %q", got.AudioState, store.AudioPending)
	}
	if !strings.HasPrefix(got.ArchiveError, "the archive refused it: ") {
		t.Errorf("archive error = %q, want it to start with the refusal", got.ArchiveError)
	}
	if gone(path) {
		t.Error("the recording is gone although the archive refused it")
	}

	// When the archive answers again, the retry puts the recording there.
	m.dav.Fail(0)
	m.mover.RetryPending(context.Background())

	got, err = m.store.Job(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AudioState != store.AudioArchived {
		t.Errorf("audio state = %q, want %q", got.AudioState, store.AudioArchived)
	}
	if !gone(path) {
		t.Error("the recording is still on the server")
	}
}

// TestMoverKeepsWhenTheLocalCopyStays checks that a recording whose archive
// write worked but whose local copy could not be removed is not marked as
// archived: it is still on the server, and the database says so.
func TestMoverKeepsWhenTheLocalCopyStays(t *testing.T) {
	m := newMover(t)
	files := mediatest.Files(t)
	path := upload(t, files, "interview.m4a")
	j := finished(t, m.store, "carol", "interview.m4a", path)
	m.archive(t, "carol")

	// The directory of the recording cannot be written to any more, so the
	// local copy stays. The permission is given back before the directory of
	// the test is removed.
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })

	m.mover.AfterDone(context.Background(), j)

	got, err := m.store.Job(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AudioState != store.AudioKept {
		t.Errorf("audio state = %q, want %q", got.AudioState, store.AudioKept)
	}
	if gone(path) {
		t.Error("the recording is gone")
	}
	if held := m.dav.Files(); len(held) != 1 {
		t.Errorf("the archive holds %v, want the recording", held)
	}
}

// TestMoverSkipsFailedJobs checks that the recording of a job that failed
// stays on the server: a failed job has no transcript to stand in for it.
func TestMoverSkipsFailedJobs(t *testing.T) {
	m := newMover(t)
	files := mediatest.Files(t)
	path := upload(t, files, "interview.m4a")
	m.archive(t, "carol")

	j, err := m.store.CreateJob(context.Background(), store.NewJob{
		Owner:      "carol",
		Name:       "interview.m4a",
		UploadPath: path,
		Bytes:      size(path),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.store.Fail(context.Background(), j.ID, "the engine refused the file: boom"); err != nil {
		t.Fatal(err)
	}
	failed, err := m.store.Job(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}

	m.mover.AfterDone(context.Background(), failed)

	if gone(path) {
		t.Error("the recording of a failed job is gone")
	}
	if files := m.dav.Files(); len(files) != 0 {
		t.Errorf("the archive holds %v, want nothing", files)
	}
	got, err := m.store.Job(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AudioState != store.AudioKept {
		t.Errorf("audio state = %q, want %q", got.AudioState, store.AudioKept)
	}
}

// TestDropPending checks what happens when a person takes their archive
// away: the recordings that wait for it are deleted, and the number of them
// is given back.
func TestDropPending(t *testing.T) {
	m := newMover(t)
	files := mediatest.Files(t)
	first := upload(t, files, "a.m4a")
	second := upload(t, files, "b.m4a")
	j1 := finished(t, m.store, "carol", "a.m4a", first)
	j2 := finished(t, m.store, "carol", "b.m4a", second)
	for _, j := range []store.Job{j1, j2} {
		if err := m.store.SetAudio(context.Background(), j.ID, store.AudioPending, "", ""); err != nil {
			t.Fatal(err)
		}
	}

	n, err := m.mover.DropPending(context.Background(), "carol")
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("n = %d, want 2", n)
	}
	for _, j := range []store.Job{j1, j2} {
		got, err := m.store.Job(context.Background(), j.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.AudioState != store.AudioDeleted {
			t.Errorf("audio state = %q, want %q", got.AudioState, store.AudioDeleted)
		}
	}
	if !gone(first) || !gone(second) {
		t.Error("a recording is still on the server")
	}
}

// TestMoverNumbersTheName checks that a second recording of the same name
// on the same day gets the next number: the recording goes into the
// archive the way it is written, and never over an old file.
func TestMoverNumbersTheName(t *testing.T) {
	m := newMover(t)
	files := mediatest.Files(t)
	first := upload(t, files, "interview.m4a")
	second := upload(t, files, "interview.m4a")
	j1 := finished(t, m.store, "carol", "interview.m4a", first)
	j2 := finished(t, m.store, "carol", "interview.m4a", second)
	m.archive(t, "carol")

	m.mover.AfterDone(context.Background(), j1)
	m.mover.AfterDone(context.Background(), j2)

	held := m.dav.Files()
	for _, want := range []string{
		"sudr/2026-11-15 interview.m4a",
		"sudr/2026-11-15 interview (2).m4a",
	} {
		if _, ok := held[want]; !ok {
			t.Errorf("the archive holds %v, want %q", held, want)
		}
	}
	if !gone(first) || !gone(second) {
		t.Error("a recording is still on the server")
	}
}

// TestMoverKeepsWhenTheArchiveCannotBeRead checks that a recording whose
// archive cannot be read stays on the server and says why: it waits for
// the retry.
func TestMoverKeepsWhenTheArchiveCannotBeRead(t *testing.T) {
	m := newMover(t)
	files := mediatest.Files(t)
	path := upload(t, files, "interview.m4a")
	j := finished(t, m.store, "carol", "interview.m4a", path)

	// The archive of the person is a file that cannot be read.
	dir := filepath.Join(m.mover.StateDir, "archive")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "carol.conf"), []byte("{no config"), 0o600); err != nil {
		t.Fatal(err)
	}

	m.mover.AfterDone(context.Background(), j)

	got, err := m.store.Job(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AudioState != store.AudioPending {
		t.Errorf("audio state = %q, want %q", got.AudioState, store.AudioPending)
	}
	if got.ArchiveError == "" {
		t.Error("the job does not say why the recording stays")
	}
	if gone(path) {
		t.Error("the recording is gone although the archive could not be read")
	}
}

// TestRetryPendingSkipsUnfinishedJobs checks that a recording whose
// transcript is not saved yet stays on the server: it goes into the
// archive only when it is done (spec §5.5).
func TestRetryPendingSkipsUnfinishedJobs(t *testing.T) {
	m := newMover(t)
	files := mediatest.Files(t)
	path := upload(t, files, "interview.m4a")
	m.archive(t, "carol")

	j, err := m.store.CreateJob(context.Background(), store.NewJob{
		Owner:      "carol",
		Name:       "interview.m4a",
		UploadPath: path,
		Bytes:      size(path),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.store.SetAudio(context.Background(), j.ID, store.AudioPending, "", ""); err != nil {
		t.Fatal(err)
	}

	m.mover.RetryPending(context.Background())

	if gone(path) {
		t.Error("the recording of a job that is not done is gone")
	}
	if held := m.dav.Files(); len(held) != 0 {
		t.Errorf("the archive holds %v, want nothing", held)
	}
}

// TestRetryRefusesAQueuedJob checks that a stale panel cannot lose a
// recording: a job that is still in the queue is not done, so the retry
// leaves its upload alone, even when its owner has no archive.
func TestRetryRefusesAQueuedJob(t *testing.T) {
	m := newMover(t)
	files := mediatest.Files(t)
	path := upload(t, files, "interview.m4a")
	j, err := m.store.CreateJob(context.Background(), store.NewJob{
		Owner:      "carol",
		Name:       "interview.m4a",
		UploadPath: path,
		Bytes:      size(path),
	})
	if err != nil {
		t.Fatal(err)
	}

	err = m.mover.RetryOne(context.Background(), j.ID)
	if !errors.Is(err, ErrNotWaiting) {
		t.Errorf("the retry of a queued job gave %v, want ErrNotWaiting", err)
	}

	if gone(path) {
		t.Error("the upload of a queued job is gone")
	}
	got, err := m.store.Job(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AudioState != j.AudioState {
		t.Errorf("audio state = %q, want it unchanged at %q", got.AudioState, j.AudioState)
	}
	if got.State != store.StateQueued {
		t.Errorf("state = %q, want %q", got.State, store.StateQueued)
	}
}

// TestRetryRefusesAnArchivedJob checks that a retry from a stale panel does
// not write a recording into the archive a second time.
func TestRetryRefusesAnArchivedJob(t *testing.T) {
	m := newMover(t)
	files := mediatest.Files(t)
	path := upload(t, files, "interview.m4a")
	j := finished(t, m.store, "carol", "interview.m4a", path)
	m.archive(t, "carol")
	opened := 0
	open := m.mover.Open
	m.mover.Open = func(c Config) (Store, error) {
		opened++
		return open(c)
	}
	m.mover.AfterDone(context.Background(), j)
	if opened != 1 {
		t.Fatalf("the archive was opened %d times by the first move, want 1", opened)
	}

	err := m.mover.RetryOne(context.Background(), j.ID)
	if !errors.Is(err, ErrNotWaiting) {
		t.Errorf("the retry of an archived job gave %v, want ErrNotWaiting", err)
	}

	if opened != 1 {
		t.Errorf("the archive was opened %d times, want 1", opened)
	}
	got, err := m.store.Job(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AudioState != store.AudioArchived {
		t.Errorf("audio state = %q, want %q", got.AudioState, store.AudioArchived)
	}
}

// TestTwoMovesOfOneJobWriteOnce checks that a retry from the panel and the
// retry loop never move one recording at the same time.
func TestTwoMovesOfOneJobWriteOnce(t *testing.T) {
	m := newMover(t)
	files := mediatest.Files(t)
	path := upload(t, files, "interview.m4a")
	j := finished(t, m.store, "carol", "interview.m4a", path)
	if err := m.store.SetAudio(context.Background(), j.ID, store.AudioPending, "", ""); err != nil {
		t.Fatal(err)
	}
	m.archive(t, "carol")

	// The first move stops inside the archive until the second one has been
	// tried.
	var (
		mu      sync.Mutex
		opened  int
		entered = make(chan struct{})
		release = make(chan struct{})
	)
	open := m.mover.Open
	m.mover.Open = func(c Config) (Store, error) {
		mu.Lock()
		opened++
		first := opened == 1
		mu.Unlock()
		if first {
			close(entered)
			select {
			case <-release:
			case <-time.After(5 * time.Second):
			}
		}
		return open(c)
	}

	done := make(chan error)
	go func() { done <- m.mover.RetryOne(context.Background(), j.ID) }()
	<-entered

	m.mover.RetryPending(context.Background())
	close(release)
	if err := <-done; err != nil {
		t.Errorf("the first move gave %v, want nothing", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if opened != 1 {
		t.Errorf("the archive was opened %d times, want 1", opened)
	}
	if held := m.dav.Files(); len(held) != 1 {
		t.Errorf("the archive holds %d files, want 1", len(held))
	}
}

// TestMoverNeverWritesToAForbiddenPlace checks that an archive saved before
// the engines were refused is refused again when the recording moves: it
// stays on the server and the place gets no request.
func TestMoverNeverWritesToAForbiddenPlace(t *testing.T) {
	m := newMover(t)
	u, err := url.Parse(m.address)
	if err != nil {
		t.Fatal(err)
	}
	m.mover.Forbidden = []string{u.Host}
	files := mediatest.Files(t)
	path := upload(t, files, "interview.m4a")
	j := finished(t, m.store, "carol", "interview.m4a", path)
	m.archive(t, "carol")

	m.mover.AfterDone(context.Background(), j)

	got, err := m.store.Job(context.Background(), j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AudioState != store.AudioPending {
		t.Errorf("audio state = %q, want %q", got.AudioState, store.AudioPending)
	}
	if gone(path) {
		t.Error("the recording is gone although the place is forbidden")
	}
	if held := m.dav.Files(); len(held) != 0 {
		t.Errorf("the place holds %d files, want none", len(held))
	}
}
