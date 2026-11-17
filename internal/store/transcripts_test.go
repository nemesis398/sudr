// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// transcribed puts a recording into the state it has after the engine
// answered: a transcript and the segments of its text.
func transcribed(t *testing.T, s *Store, owner, name string, segs ...Segment) Job {
	t.Helper()
	j := create(t, s, owner, name)
	row := TranscriptRow{Language: "german", Duration: 12.5, Words: 7}
	if err := s.SaveTranscript(context.Background(), j.ID, row, segs, 3.5); err != nil {
		t.Fatalf("save the transcript of %s: %v", name, err)
	}
	return j
}

// listed are the names of the recordings in a list, in the order of the list.
func listed(t *testing.T, list []Listed) []string {
	t.Helper()
	out := make([]string, 0, len(list))
	for _, l := range list {
		out = append(out, l.Job.Name)
	}
	return out
}

func TestSaveTranscript(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	j := create(t, s, "alice", "interview")
	segs := []Segment{
		{Start: 0, Text: " Guten Tag."},
		{Start: 2.5, Text: " Wie geht es Ihnen?"},
		{Start: 5, Text: " Bis bald."},
	}
	row := TranscriptRow{Language: "german", Duration: 6.5, Words: 9}
	if err := s.SaveTranscript(ctx, j.ID, row, segs, 4.25); err != nil {
		t.Fatalf("save the transcript: %v", err)
	}

	// The recording is done, and the moment it finished is there.
	got, err := s.Job(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateDone {
		t.Errorf("state = %q, want %q", got.State, StateDone)
	}
	if got.FinishedAt.IsZero() {
		t.Error("the recording has no moment it finished")
	}
	if got.Elapsed != 4.25 {
		t.Errorf("elapsed = %v, want 4.25", got.Elapsed)
	}

	// The transcript row holds what a list needs.
	tr, err := s.Transcript(ctx, j.ID)
	if err != nil {
		t.Fatalf("read the transcript: %v", err)
	}
	if tr != row {
		t.Errorf("transcript = %+v, want %+v", tr, row)
	}

	// Every segment has a row in the index.
	var n int
	if err := s.r.QueryRow(`SELECT COUNT(*) FROM segment_fts WHERE job_id = ?`, j.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Errorf("index rows = %d, want 3", n)
	}

	// The two characters that mark a hit are the search's own, so a
	// transcript that holds one of them does not get one into the index.
	marked := create(t, s, "alice", "marked")
	if err := s.SaveTranscript(ctx, marked.ID, row,
		[]Segment{{Start: 0, Text: " ein " + MarkOpen + "Wort" + MarkClose + " Text"}}, 1); err != nil {
		t.Fatalf("save the transcript: %v", err)
	}
	var text string
	if err := s.r.QueryRow(`SELECT text FROM segment_fts WHERE job_id = ?`, marked.ID).Scan(&text); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, MarkOpen) || strings.Contains(text, MarkClose) {
		t.Errorf("the index holds %q, want it without the marks", text)
	}
	if !strings.Contains(text, "Wort") {
		t.Errorf("the index holds %q, want the text of the segment", text)
	}
}

func TestSaveTranscriptTwice(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	j := create(t, s, "alice", "interview")
	row := TranscriptRow{Language: "german", Duration: 6.5, Words: 9}
	if err := s.SaveTranscript(ctx, j.ID, row, []Segment{{Start: 0, Text: " Guten Tag."}}, 4.25); err != nil {
		t.Fatalf("save the transcript: %v", err)
	}

	// A recording that is saved again gets the answer of the second time:
	// the transcript row is written again and the index rows of the first
	// time go away.
	row = TranscriptRow{Language: "german", Duration: 8.5, Words: 11}
	if err := s.SaveTranscript(ctx, j.ID, row,
		[]Segment{{Start: 0, Text: " Guten Tag."}, {Start: 2, Text: " Noch mehr."}}, 5.5); err != nil {
		t.Fatalf("save the transcript again: %v", err)
	}

	tr, err := s.Transcript(ctx, j.ID)
	if err != nil {
		t.Fatalf("read the transcript: %v", err)
	}
	if tr != row {
		t.Errorf("transcript = %+v, want %+v", tr, row)
	}
	var n int
	if err := s.r.QueryRow(`SELECT COUNT(*) FROM segment_fts WHERE job_id = ?`, j.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("index rows = %d, want 2", n)
	}

	// The search finds the recording once, with the lines of the new text.
	hits, err := s.Search(ctx, "alice", "mehr")
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("hits = %d, want 1", len(hits))
	}
	if len(hits[0].Lines) != 1 {
		t.Errorf("lines = %d, want 1", len(hits[0].Lines))
	}
}

func TestNameHasNoMarks(t *testing.T) {
	s := newStore(t)

	// The two characters that mark a hit are the search's own, so a name
	// that holds one of them does not get one into the database.
	j := create(t, s, "alice", "aufnahme"+MarkOpen+"x"+MarkClose+".m4a")
	if strings.Contains(j.Name, MarkOpen) || strings.Contains(j.Name, MarkClose) {
		t.Errorf("the name is %q, want it without the marks", j.Name)
	}
}

func TestVisible(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()

	// A recording of a, in every state that matters.
	own := create(t, s, "a", "own")
	unshared := transcribed(t, s, "a", "unshared", Segment{Start: 0, Text: " Ein Wort."})
	shared := transcribed(t, s, "a", "shared", Segment{Start: 0, Text: " Ein Wort."})
	if err := s.SetShared(ctx, "a", shared.ID, true); err != nil {
		t.Fatalf("share the recording: %v", err)
	}
	failed := create(t, s, "a", "failed")
	if err := s.Fail(ctx, failed.ID, "the engine refused the file"); err != nil {
		t.Fatalf("fail the recording: %v", err)
	}
	// The store never shares a failed recording, so the flag is set here.
	if _, err := s.w.Exec(`UPDATE job SET shared = 1 WHERE id = ?`, failed.ID); err != nil {
		t.Fatal(err)
	}

	// The owner sees its own recording in any state.
	if _, err := s.Visible(ctx, "a", own.ID); err != nil {
		t.Errorf("the owner sees its own recording: %v", err)
	}
	// Another person sees a done recording only when it is shared.
	if _, err := s.Visible(ctx, "b", unshared.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unshared recording: err = %v, want ErrNotFound", err)
	}
	if _, err := s.Visible(ctx, "b", shared.ID); err != nil {
		t.Errorf("a shared recording: %v", err)
	}
	// A failed recording is not a transcript, so it stays private.
	if _, err := s.Visible(ctx, "b", failed.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("a failed recording: err = %v, want ErrNotFound", err)
	}
	// A number that is not there.
	if _, err := s.Visible(ctx, "b", 9999); !errors.Is(err, ErrNotFound) {
		t.Errorf("a number that is not there: err = %v, want ErrNotFound", err)
	}
}

func TestRecentAndTranscripts(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()

	// The recordings of a: one done, one failed, one canceled, one that waits.
	aDone := transcribed(t, s, "a", "a-done", Segment{Start: 0, Text: " Ein Wort."})
	aFailed := create(t, s, "a", "a-failed")
	if err := s.Fail(ctx, aFailed.ID, "the engine refused the file"); err != nil {
		t.Fatal(err)
	}
	aCanceled := create(t, s, "a", "a-canceled")
	if err := s.MarkCanceled(ctx, aCanceled.ID); err != nil {
		t.Fatal(err)
	}
	create(t, s, "a", "a-waiting")

	// The recordings of b: one shared, one private, one failed.
	bShared := transcribed(t, s, "b", "b-shared", Segment{Start: 0, Text: " Ein Wort."})
	if err := s.SetShared(ctx, "b", bShared.ID, true); err != nil {
		t.Fatal(err)
	}
	transcribed(t, s, "b", "b-private", Segment{Start: 0, Text: " Ein Wort."})
	bFailed := create(t, s, "b", "b-failed")
	if err := s.Fail(ctx, bFailed.ID, "the engine refused the file"); err != nil {
		t.Fatal(err)
	}

	// The list of a holds its own recordings and the shared one of b, the
	// newest first, and the one that still waits is not among them.
	own, err := s.Recent(ctx, "a", 0)
	if err != nil {
		t.Fatalf("the list: %v", err)
	}
	if got := listed(t, own); !slices.Equal(got, []string{"b-shared", "a-canceled", "a-failed", "a-done"}) {
		t.Errorf("the list = %v, want b-shared a-canceled a-failed a-done", got)
	}

	// The number of rows is a limit.
	limited, err := s.Recent(ctx, "a", 2)
	if err != nil {
		t.Fatalf("the limited list: %v", err)
	}
	if got := listed(t, limited); !slices.Equal(got, []string{"b-shared", "a-canceled"}) {
		t.Errorf("the limited list = %v, want b-shared a-canceled", got)
	}

	// The transcripts are the done ones, and nothing else.
	trans, err := s.Transcripts(ctx, "a")
	if err != nil {
		t.Fatalf("the transcripts: %v", err)
	}
	if got := listed(t, trans); !slices.Equal(got, []string{"b-shared", "a-done"}) {
		t.Errorf("the transcripts = %v, want b-shared a-done", got)
	}

	// A list carries the transcript of the recording, when it has one.
	if trans[0].Transcript.Language != "german" {
		t.Errorf("language = %q, want german", trans[0].Transcript.Language)
	}
	if trans[0].Transcript.Words != 7 {
		t.Errorf("words = %d, want 7", trans[0].Transcript.Words)
	}
	if trans[0].Job.ID != aDone.ID && trans[0].Job.ID != bShared.ID {
		t.Errorf("the first transcript is the recording %d", trans[0].Job.ID)
	}
}

// A limit of zero lists all the recordings, as the comment of Recent says.
func TestAZeroLimitListsAll(t *testing.T) {
	s := newStore(t)
	for _, name := range []string{"one", "two", "three"} {
		transcribed(t, s, "alice", name, Segment{Start: 0, Text: " Ein Wort."})
	}
	list, err := s.Recent(context.Background(), "alice", 0)
	if err != nil {
		t.Fatalf("the list: %v", err)
	}
	if got := listed(t, list); !slices.Equal(got, []string{"three", "two", "one"}) {
		t.Errorf("the list = %v, want three two one", got)
	}
}

// A negative limit lists all the recordings too, and does not panic when the
// list is made ready for its rows.
func TestANegativeLimitListsAll(t *testing.T) {
	s := newStore(t)
	for _, name := range []string{"one", "two", "three"} {
		transcribed(t, s, "alice", name, Segment{Start: 0, Text: " Ein Wort."})
	}
	list, err := s.Recent(context.Background(), "alice", -1)
	if err != nil {
		t.Fatalf("the list: %v", err)
	}
	if got := listed(t, list); !slices.Equal(got, []string{"three", "two", "one"}) {
		t.Errorf("the list = %v, want three two one", got)
	}
}

func TestDelete(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	j := transcribed(t, s, "alice", "interview",
		Segment{Start: 0, Text: " Guten Tag."},
		Segment{Start: 2, Text: " Ein Wort."},
	)

	// The recording is found before it is deleted.
	hits, err := s.Search(ctx, "alice", "Wort")
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("hits = %d, want 1", len(hits))
	}

	// Another person cannot delete it.
	if _, err := s.Delete(ctx, "other", j.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("another person deletes it: err = %v, want ErrNotFound", err)
	}

	deleted, err := s.Delete(ctx, "alice", j.ID)
	if err != nil {
		t.Fatalf("delete the recording: %v", err)
	}
	if deleted.ID != j.ID {
		t.Errorf("the deleted recording is %d, want %d", deleted.ID, j.ID)
	}

	// The recording is gone.
	if _, err := s.Job(ctx, j.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("read the deleted recording: err = %v, want ErrNotFound", err)
	}
	// Its transcript is gone with it.
	if _, err := s.Transcript(ctx, j.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("read the deleted transcript: err = %v, want ErrNotFound", err)
	}
	// Its index rows are gone, so the search does not offer it any more.
	hits, err = s.Search(ctx, "alice", "Wort")
	if err != nil {
		t.Fatalf("search after the delete: %v", err)
	}
	if len(hits) != 0 {
		t.Errorf("hits = %d, want 0", len(hits))
	}

	// A recording that is at the engine is not deleted.
	running := create(t, s, "alice", "running")
	if _, err := s.Claim(ctx); err != nil {
		t.Fatalf("claim a recording: %v", err)
	}
	if _, err := s.Delete(ctx, "alice", running.ID); !errors.Is(err, ErrRunning) {
		t.Errorf("delete a running recording: err = %v, want ErrRunning", err)
	}
}

// DeleteAll holds the invariant of Delete on its own: a recording that is at
// the engine stays, and the caller is told how many stayed.
func TestDeleteAllKeepsARunningJob(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()

	running := create(t, s, "alice", "running")
	if _, err := s.Claim(ctx); err != nil {
		t.Fatalf("claim a recording: %v", err)
	}
	transcribed(t, s, "alice", "done", Segment{Start: 0, Text: " Ein Wort."})
	create(t, s, "alice", "waiting")
	other := create(t, s, "bob", "other")

	deleted, stayed, err := s.DeleteAll(ctx, "alice")
	if err != nil {
		t.Fatalf("delete all: %v", err)
	}
	if got := len(deleted); got != 2 {
		t.Errorf("deleted %d recordings, want 2", got)
	}
	for _, j := range deleted {
		if j.ID == running.ID {
			t.Errorf("the running recording %d was given back for deletion", j.ID)
		}
	}
	if stayed != 1 {
		t.Errorf("stayed = %d, want 1", stayed)
	}

	// The running recording is still there and still running; the others of
	// the person are gone, with their index rows.
	got, err := s.Job(ctx, running.ID)
	if err != nil {
		t.Fatalf("the running recording is gone: %v", err)
	}
	if got.State != StateRunning {
		t.Errorf("the running recording is %q, want %q", got.State, StateRunning)
	}
	jobs, err := s.JobsOf(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 {
		t.Errorf("alice has %d recordings left, want 1", len(jobs))
	}
	hits, err := s.Search(ctx, "alice", "Wort")
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 0 {
		t.Errorf("the search finds %d hits of a deleted recording, want 0", len(hits))
	}
	if _, err := s.Job(ctx, other.ID); err != nil {
		t.Errorf("the recording of somebody else is gone: %v", err)
	}

	// Once the recording is not running any more, the next call takes it.
	if err := s.Fail(ctx, running.ID, "the engine refused the file"); err != nil {
		t.Fatal(err)
	}
	deleted, stayed, err = s.DeleteAll(ctx, "alice")
	if err != nil {
		t.Fatalf("delete all again: %v", err)
	}
	if len(deleted) != 1 || stayed != 0 {
		t.Errorf("the second call deleted %d and left %d, want 1 and 0", len(deleted), stayed)
	}
}
