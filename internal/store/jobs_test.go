// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"
)

// create puts a recording into the queue of owner.
func create(t *testing.T, s *Store, owner, name string) Job {
	t.Helper()
	j, err := s.CreateJob(context.Background(), NewJob{
		Owner:      owner,
		Name:       name,
		UploadPath: "/uploads/" + owner + "/" + name,
	})
	if err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	return j
}

// names are the names of the recordings in a queue, in order.
func names(t *testing.T, s *Store, owner string) []string {
	t.Helper()
	q, err := s.Queue(context.Background(), owner)
	if err != nil {
		t.Fatalf("queue %s: %v", owner, err)
	}
	out := make([]string, 0, len(q))
	for _, j := range q {
		out = append(out, j.Name)
	}
	return out
}

func TestPositions(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	for _, name := range []string{"a", "b", "c"} {
		create(t, s, "alice", name)
	}
	if got := names(t, s, "alice"); !slices.Equal(got, []string{"a", "b", "c"}) {
		t.Fatalf("queue = %v, want a b c", got)
	}
	if _, err := s.CreateJob(ctx, NewJob{Owner: "alice", Name: "front", UploadPath: "/u/front", Front: true}); err != nil {
		t.Fatal(err)
	}
	if got := names(t, s, "alice"); !slices.Equal(got, []string{"front", "a", "b", "c"}) {
		t.Fatalf("queue = %v, want front a b c", got)
	}
}

// TestTheOrderSurvivesARestart checks that the queue of a person is the same
// after the service was stopped and started again: the order is in the
// database and not in the memory of the running service.
func TestTheOrderSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	c := &clock{now: time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)}
	s, err := Open(dir, c.time)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, name := range []string{"a", "b", "c"} {
		create(t, s, "alice", name)
	}
	// The last one walks to the front of the queue.
	queue, err := s.Queue(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Move(ctx, "alice", queue[len(queue)-1].ID, -2); err != nil {
		t.Fatal(err)
	}
	want := names(t, s, "alice")
	if !slices.Equal(want, []string{"c", "a", "b"}) {
		t.Fatalf("queue = %v, want c a b", want)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// The service starts again.
	again, err := Open(dir, c.time)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { again.Close() })
	if got := names(t, again, "alice"); !slices.Equal(got, want) {
		t.Errorf("the queue after the restart = %v, want %v", got, want)
	}
}

func TestQueueFull(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	for i := range MaxWaiting {
		create(t, s, "alice", fmt.Sprintf("j%d", i))
	}
	_, err := s.CreateJob(ctx, NewJob{Owner: "alice", Name: "eleven", UploadPath: "/u/eleven"})
	if !errors.Is(err, ErrQueueFull) {
		t.Fatalf("the eleventh recording: err = %v, want ErrQueueFull", err)
	}
	// A canceled recording is no longer waiting, so there is room again.
	q, err := s.Queue(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.MarkCanceled(ctx, q[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateJob(ctx, NewJob{Owner: "alice", Name: "eleven", UploadPath: "/u/eleven"}); err != nil {
		t.Fatalf("after a cancel: %v", err)
	}
}

func TestPauseResume(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	a := create(t, s, "alice", "a")
	create(t, s, "alice", "b")

	if err := s.SetPaused(ctx, "alice", a.ID, true); err != nil {
		t.Fatal(err)
	}
	j, err := s.Job(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if j.State != StatePaused {
		t.Errorf("state = %q, want %q", j.State, StatePaused)
	}
	// A paused recording keeps its place.
	if got := names(t, s, "alice"); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("queue = %v, want a b", got)
	}

	if err := s.SetPaused(ctx, "alice", a.ID, false); err != nil {
		t.Fatal(err)
	}
	j, err = s.Job(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if j.State != StateQueued {
		t.Errorf("state = %q, want %q", j.State, StateQueued)
	}
	if j.Position != a.Position {
		t.Errorf("position = %d, want %d", j.Position, a.Position)
	}

	// A recording at the engine cannot be paused.
	claimed, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetPaused(ctx, "alice", claimed.ID, true); !errors.Is(err, ErrState) {
		t.Errorf("pausing a running recording: err = %v, want ErrState", err)
	}
}

func TestMove(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	create(t, s, "alice", "a")
	b := create(t, s, "alice", "b")
	c := create(t, s, "alice", "c")

	if err := s.Move(ctx, "alice", b.ID, -1); err != nil {
		t.Fatal(err)
	}
	if got := names(t, s, "alice"); !slices.Equal(got, []string{"b", "a", "c"}) {
		t.Fatalf("queue = %v, want b a c", got)
	}
	// The first one cannot go up any further.
	if err := s.Move(ctx, "alice", b.ID, -1); err != nil {
		t.Fatalf("moving the first one up: %v", err)
	}
	if got := names(t, s, "alice"); !slices.Equal(got, []string{"b", "a", "c"}) {
		t.Fatalf("queue = %v, want b a c", got)
	}
	// The last one cannot go down any further.
	if err := s.Move(ctx, "alice", c.ID, 1); err != nil {
		t.Fatalf("moving the last one down: %v", err)
	}
	if got := names(t, s, "alice"); !slices.Equal(got, []string{"b", "a", "c"}) {
		t.Fatalf("queue = %v, want b a c", got)
	}

	// A delta of more than one walks that many places.
	d := create(t, s, "alice", "d")
	e := create(t, s, "alice", "e")
	if err := s.Move(ctx, "alice", d.ID, -2); err != nil {
		t.Fatal(err)
	}
	if got := names(t, s, "alice"); !slices.Equal(got, []string{"b", "d", "a", "c", "e"}) {
		t.Fatalf("queue = %v, want b d a c e", got)
	}
	if err := s.Move(ctx, "alice", d.ID, 2); err != nil {
		t.Fatal(err)
	}
	if got := names(t, s, "alice"); !slices.Equal(got, []string{"b", "a", "c", "d", "e"}) {
		t.Fatalf("queue = %v, want b a c d e", got)
	}
	// The walk ends at the end of the queue.
	if err := s.Move(ctx, "alice", e.ID, 5); err != nil {
		t.Fatal(err)
	}
	if got := names(t, s, "alice"); !slices.Equal(got, []string{"b", "a", "c", "d", "e"}) {
		t.Fatalf("queue = %v, want b a c d e", got)
	}
}

func TestReorder(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	a := create(t, s, "alice", "a")
	b := create(t, s, "alice", "b")
	c := create(t, s, "alice", "c")
	other := create(t, s, "bob", "x")

	if err := s.Reorder(ctx, "alice", []int64{c.ID, a.ID, b.ID}); err != nil {
		t.Fatal(err)
	}
	if got := names(t, s, "alice"); !slices.Equal(got, []string{"c", "a", "b"}) {
		t.Fatalf("queue = %v, want c a b", got)
	}

	// A list that leaves one out.
	if err := s.Reorder(ctx, "alice", []int64{c.ID, a.ID}); !errors.Is(err, ErrStale) {
		t.Errorf("a list that leaves one out: err = %v, want ErrStale", err)
	}
	// A list that brings one along that is not there.
	if err := s.Reorder(ctx, "alice", []int64{c.ID, a.ID, b.ID, other.ID}); !errors.Is(err, ErrStale) {
		t.Errorf("a list with an extra id: err = %v, want ErrStale", err)
	}
	// A list with another person's recording.
	if err := s.Reorder(ctx, "alice", []int64{c.ID, a.ID, other.ID}); !errors.Is(err, ErrStale) {
		t.Errorf("a list with another person's id: err = %v, want ErrStale", err)
	}
	// A list that names one twice.
	if err := s.Reorder(ctx, "alice", []int64{c.ID, a.ID, a.ID}); !errors.Is(err, ErrStale) {
		t.Errorf("a list with a repeated id: err = %v, want ErrStale", err)
	}
	if got := names(t, s, "alice"); !slices.Equal(got, []string{"c", "a", "b"}) {
		t.Fatalf("the queue changed anyway: queue = %v, want c a b", got)
	}

	// A recording at the engine is part of the queue, so the list names it
	// as well.
	claimed, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Reorder(ctx, "alice", []int64{claimed.ID, a.ID, b.ID}); err != nil {
		t.Fatalf("reorder with a recording at the engine: %v", err)
	}
	// A list that leaves the recording at the engine out is stale.
	if err := s.Reorder(ctx, "alice", []int64{a.ID, b.ID}); !errors.Is(err, ErrStale) {
		t.Errorf("a list without the running recording: err = %v, want ErrStale", err)
	}
}

func TestOtherOwners(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	j := create(t, s, "alice", "a")

	if _, err := s.Own(ctx, "bob", j.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Own of another person's recording: err = %v, want ErrNotFound", err)
	}
	if err := s.SetPaused(ctx, "bob", j.ID, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetPaused of another person's recording: err = %v, want ErrNotFound", err)
	}
	if err := s.Move(ctx, "bob", j.ID, -1); !errors.Is(err, ErrNotFound) {
		t.Errorf("Move of another person's recording: err = %v, want ErrNotFound", err)
	}
}

func TestClaimTakesTurns(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	a1 := create(t, s, "alice", "a1")
	a2 := create(t, s, "alice", "a2")
	a3 := create(t, s, "alice", "a3")
	b1 := create(t, s, "bob", "b1")

	want := []int64{a1.ID, b1.ID, a2.ID, a3.ID}
	for i, id := range want {
		j, err := s.Claim(ctx)
		if err != nil {
			t.Fatalf("claim %d: %v", i, err)
		}
		if j.ID != id {
			t.Fatalf("claim %d took %q, want the recording %d", i, j.Name, id)
		}
		if j.State != StateRunning {
			t.Errorf("claim %d: state = %q, want %q", i, j.State, StateRunning)
		}
		if j.StartedAt.IsZero() {
			t.Errorf("claim %d: the recording has no start time", i)
		}
		if j.Attempts != 1 {
			t.Errorf("claim %d: attempts = %d, want 1", i, j.Attempts)
		}
	}
}

func TestClaimSkipsPaused(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	a1 := create(t, s, "alice", "a1")
	a2 := create(t, s, "alice", "a2")
	if err := s.SetPaused(ctx, "alice", a1.ID, true); err != nil {
		t.Fatal(err)
	}
	j, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if j.ID != a2.ID {
		t.Fatalf("the claim took %q, want %q", j.Name, a2.Name)
	}
}

func TestClaimAtomic(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	create(t, s, "alice", "only")

	var (
		wg    sync.WaitGroup
		mutex sync.Mutex
		won   int
	)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Claim(ctx)
			mutex.Lock()
			defer mutex.Unlock()
			switch {
			case err == nil:
				won++
			case errors.Is(err, ErrEmpty):
			default:
				t.Errorf("claim: err = %v, want ErrEmpty", err)
			}
		}()
	}
	wg.Wait()
	if won != 1 {
		t.Errorf("%d of 20 claims took the recording, want 1", won)
	}
}

// A cancel of a recording that waits is one write, and it does not touch a
// recording that a worker took in the meantime.
func TestCancelWaiting(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	taken := create(t, s, "alice", "taken")
	if _, err := s.Claim(ctx); err != nil {
		t.Fatalf("claim: %v", err)
	}
	waiting := create(t, s, "alice", "waiting")

	// The recording that waits is canceled.
	canceled, err := s.CancelWaiting(ctx, waiting.ID)
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if !canceled {
		t.Error("the waiting recording was not canceled")
	}
	if got, err := s.Job(ctx, waiting.ID); err != nil {
		t.Fatal(err)
	} else if got.State != StateCanceled {
		t.Errorf("the state of the waiting recording is %q, want %q", got.State, StateCanceled)
	}

	// The recording that a worker took is not: it is at the engine.
	canceled, err = s.CancelWaiting(ctx, taken.ID)
	if err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if canceled {
		t.Error("the recording at the engine was canceled")
	}
	if got, err := s.Job(ctx, taken.ID); err != nil {
		t.Fatal(err)
	} else if got.State != StateRunning {
		t.Errorf("the state of the recording at the engine is %q, want %q", got.State, StateRunning)
	}
}

func TestRequeue(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	a := create(t, s, "alice", "a")
	create(t, s, "alice", "b")

	claimed, err := s.Claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if claimed.ID != a.ID {
		t.Fatalf("the claim took %q, want %q", claimed.Name, a.Name)
	}

	// The attempt is kept.
	if err := s.Requeue(ctx, a.ID, true); err != nil {
		t.Fatal(err)
	}
	j, err := s.Job(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if j.State != StateQueued {
		t.Errorf("state = %q, want %q", j.State, StateQueued)
	}
	if j.Attempts != 1 {
		t.Errorf("attempts = %d, want 1", j.Attempts)
	}
	if j.Position != a.Position {
		t.Errorf("position = %d, want %d", j.Position, a.Position)
	}
	if !j.StartedAt.IsZero() {
		t.Errorf("the recording still has the start time %v", j.StartedAt)
	}

	// The attempt is taken back: the second claim counted one more, and the
	// requeue gives that one back.
	if _, err := s.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Requeue(ctx, a.ID, false); err != nil {
		t.Fatal(err)
	}
	j, err = s.Job(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if j.State != StateQueued {
		t.Errorf("state = %q, want %q", j.State, StateQueued)
	}
	if j.Attempts != 1 {
		t.Errorf("attempts = %d, want 1", j.Attempts)
	}
	if j.Position != a.Position {
		t.Errorf("position = %d, want %d", j.Position, a.Position)
	}
	if !j.StartedAt.IsZero() {
		t.Errorf("the recording still has the start time %v", j.StartedAt)
	}
}

func TestRecover(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	create(t, s, "alice", "a")
	create(t, s, "alice", "a2")
	create(t, s, "bob", "b")

	// One recording of each person is at the engine.
	if _, err := s.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx); err != nil {
		t.Fatal(err)
	}

	recovered, err := s.Recover(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(recovered) != 2 {
		t.Fatalf("%d recordings came back, want 2", len(recovered))
	}
	for _, j := range recovered {
		if j.State != StateQueued {
			t.Errorf("%q: state = %q, want %q", j.Name, j.State, StateQueued)
		}
		if !j.StartedAt.IsZero() {
			t.Errorf("%q: the recording still has the start time %v", j.Name, j.StartedAt)
		}
		if j.Attempts != 0 {
			t.Errorf("%q: attempts = %d, want 0", j.Name, j.Attempts)
		}
	}
	// They are at the front of the queue of their own person.
	if got := names(t, s, "alice"); !slices.Equal(got, []string{"a", "a2"}) {
		t.Errorf("the queue of alice = %v, want a a2", got)
	}
	if got := names(t, s, "bob"); !slices.Equal(got, []string{"b"}) {
		t.Errorf("the queue of bob = %v, want b", got)
	}
}

func TestAttention(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	failed := create(t, s, "alice", "f")
	if err := s.Fail(ctx, failed.ID, "the engine refused the file: boom"); err != nil {
		t.Fatal(err)
	}
	done := create(t, s, "alice", "d")
	// The store has no transition to "done" yet: it comes with the
	// transcript, and the audio state with the archive.
	if _, err := s.w.Exec(`UPDATE job SET state = ?, audio_state = ? WHERE id = ?`, StateDone, AudioPending, done.ID); err != nil {
		t.Fatal(err)
	}

	count, first, err := s.Attention(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Errorf("count = %d, want 2", count)
	}
	if first != failed.ID {
		t.Errorf("first = %d, want %d", first, failed.ID)
	}
}

// TestRequeueRefusesAJobThatIsNotRunning checks that a stale panel cannot put
// a job back into the queue that a worker does not hold: a second worker
// would transcribe it again.
func TestRequeueRefusesAJobThatIsNotRunning(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	queued := create(t, s, "alice", "queued")
	finished := create(t, s, "alice", "finished")
	if err := s.SaveTranscript(ctx, finished.ID, TranscriptRow{Language: "german", Duration: 2, Words: 1}, nil, 1); err != nil {
		t.Fatal(err)
	}

	for _, j := range []Job{queued, finished} {
		before, err := s.Job(ctx, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, count := range []bool{true, false} {
			if err := s.Requeue(ctx, j.ID, count); !errors.Is(err, ErrState) {
				t.Errorf("requeue of %q (count %v): err = %v, want ErrState", j.Name, count, err)
			}
		}
		after, err := s.Job(ctx, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		if after.State != before.State || after.Attempts != before.Attempts {
			t.Errorf("the job %q changed: %q/%d to %q/%d", j.Name,
				before.State, before.Attempts, after.State, after.Attempts)
		}
	}
}

// ADeletedNumberIsNotGivenAgain checks that the number of a deleted
// recording goes to nobody else: an old link to it, or a late write of the
// archive for it, must not reach the next person's recording.
func TestADeletedNumberIsNotGivenAgain(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	create(t, s, "alice", "first.wav")
	newest := create(t, s, "alice", "newest.wav")
	if _, err := s.Delete(ctx, "alice", newest.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	next := create(t, s, "bob", "next.wav")
	if next.ID <= newest.ID {
		t.Errorf("the next recording took the number %d, want above %d", next.ID, newest.ID)
	}

	// Every recording gone does not start the count again either.
	if _, _, err := s.DeleteAll(ctx, "alice"); err != nil {
		t.Fatalf("delete all: %v", err)
	}
	if _, _, err := s.DeleteAll(ctx, "bob"); err != nil {
		t.Fatalf("delete all: %v", err)
	}
	after := create(t, s, "carol", "after.wav")
	if after.ID <= next.ID {
		t.Errorf("the recording after an empty table took the number %d, want above %d", after.ID, next.ID)
	}

	// A recording that does not take its number from the count is refused,
	// so that no later INSERT can go back to the largest number plus one.
	if _, err := s.w.ExecContext(ctx, `INSERT INTO job (owner, name, state, position, bytes, upload_path, audio_seconds, created_at)
		VALUES ('carol', 'x.wav', 'queued', 9, 0, '/u/x', 0, '2026-11-17T09:00:00.000000000Z')`); err == nil {
		t.Error("a recording without a number from the count was taken in")
	}
}

// TestUploadPathsAreCleaned checks that the paths of the recordings come
// back cleaned the way filepath.Clean cleans them. The sweep at the start
// moves aside every upload file whose cleaned path is not in the set, so a
// path stored with a doubled slash or a dot must still name its file.
func TestUploadPathsAreCleaned(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	for _, n := range []NewJob{
		{Owner: "alice", Name: "a.wav", UploadPath: "/state/uploads/alice//a.wav"},
		{Owner: "bob", Name: "b.wav", UploadPath: "/state/uploads/./bob/../bob/b.wav"},
		{Owner: "carol", Name: "c.wav", UploadPath: "/state/uploads/carol/c.wav"},
	} {
		if _, err := s.CreateJob(ctx, n); err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.UploadPaths(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"/state/uploads/alice/a.wav": true,
		"/state/uploads/bob/b.wav":   true,
		"/state/uploads/carol/c.wav": true,
	}
	if !maps.Equal(got, want) {
		t.Errorf("the upload paths are %v, want %v", got, want)
	}
}
