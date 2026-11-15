// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"strings"
	"testing"
)

func TestFTSQuery(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Muller Kurs", `"Muller" "Kurs"`},
		{`a"b`, `"a""b"`},
		{"", `""`},
		{"   ", `""`},
	}
	for _, c := range cases {
		if got := FTSQuery(c.in); got != c.want {
			t.Errorf("FTSQuery(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSearchFolds(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	transcribed(t, s, "alice", "interview", Segment{Start: 0, Text: " Der Müller kam."})

	// The tokenizer folds the umlaut away, so "Muller" finds "Müller".
	hits, err := s.Search(ctx, "alice", false, "Muller")
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("hits = %d, want 1", len(hits))
	}
	if len(hits[0].Lines) != 1 {
		t.Fatalf("lines = %d, want 1", len(hits[0].Lines))
	}
	if !strings.Contains(hits[0].Lines[0].Marked, MarkOpen+"Müller"+MarkClose) {
		t.Errorf("the line = %q, want the word marked", hits[0].Lines[0].Marked)
	}
}

func TestSearchOddInput(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	transcribed(t, s, "alice", "interview", Segment{Start: 0, Text: " Guten Tag."})

	// What a person types is never FTS5 syntax, so nothing of this answers
	// with an error.
	for _, q := range []string{`"`, "*", "-x", "NEAR(a b)", "a OR", ")"} {
		if _, err := s.Search(ctx, "alice", false, q); err != nil {
			t.Errorf("search %q: %v", q, err)
		}
	}
}

func TestSearchScope(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	shared := transcribed(t, s, "a", "shared", Segment{Start: 0, Text: " Ein Wort."})
	if err := s.SetShared(ctx, "a", shared.ID, true); err != nil {
		t.Fatalf("share the recording: %v", err)
	}
	transcribed(t, s, "a", "private", Segment{Start: 0, Text: " Ein Wort."})

	// The own view of b holds nothing of a.
	hits, err := s.Search(ctx, "b", false, "Wort")
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(hits) != 0 {
		t.Errorf("hits = %d, want 0", len(hits))
	}

	// The household view of b holds the shared one, and not the private one.
	hits, err = s.Search(ctx, "b", true, "Wort")
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("hits = %d, want 1", len(hits))
	}
	if hits[0].Listed.Job.ID != shared.ID {
		t.Errorf("the hit is the recording %d, want %d", hits[0].Listed.Job.ID, shared.ID)
	}
}

func TestSearchByName(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	j := transcribed(t, s, "alice", "Elternabend.m4a", Segment{Start: 0, Text: " Guten Tag."})

	// The name of the recording is searched too.
	hits, err := s.Search(ctx, "alice", false, "elternabend")
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("hits = %d, want 1", len(hits))
	}
	if hits[0].Listed.Job.ID != j.ID {
		t.Errorf("the hit is the recording %d, want %d", hits[0].Listed.Job.ID, j.ID)
	}
	// The name says nothing about the text, so there are no lines.
	if len(hits[0].Lines) != 0 {
		t.Errorf("lines = %d, want 0", len(hits[0].Lines))
	}
}

func TestSearchNameEscapes(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	first := transcribed(t, s, "alice", "100%_x.m4a", Segment{Start: 0, Text: " Guten Tag."})
	second := transcribed(t, s, "alice", "axb.m4a", Segment{Start: 0, Text: " Guten Tag."})
	third := transcribed(t, s, "alice", `a\b.m4a`, Segment{Start: 0, Text: " Guten Tag."})

	// The characters that LIKE reads as syntax are searched for as text, so
	// that the name of a file does not become a pattern that finds other
	// names.
	for _, c := range []struct {
		query string
		want  int64
	}{
		{"100%", first.ID},
		{"%", first.ID},
		{"_", first.ID},
		{`\`, third.ID},
		{"axb", second.ID},
	} {
		hits, err := s.Search(ctx, "alice", false, c.query)
		if err != nil {
			t.Fatalf("search %q: %v", c.query, err)
		}
		if len(hits) != 1 {
			t.Fatalf("search %q: hits = %d, want 1", c.query, len(hits))
		}
		if hits[0].Listed.Job.ID != c.want {
			t.Errorf("search %q: the hit is the recording %d, want %d", c.query, hits[0].Listed.Job.ID, c.want)
		}
	}
}

func TestSearchSkipsGoneRecording(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	j := transcribed(t, s, "alice", "interview", Segment{Start: 0, Text: " Ein Wort."})

	segs, err := s.searchSegments(ctx, "alice", false, FTSQuery("Wort"))
	if err != nil {
		t.Fatalf("search the segments: %v", err)
	}
	if len(segs) != 1 {
		t.Fatalf("segments = %d, want 1", len(segs))
	}
	// The recording goes away between the search and the reading of it.
	if _, err := s.Delete(ctx, "alice", j.ID); err != nil {
		t.Fatalf("delete the recording: %v", err)
	}

	// A recording that is not there is nothing to show.
	hits, err := s.hitsOf(ctx, segs, nil)
	if err != nil {
		t.Fatalf("the hits: %v", err)
	}
	if len(hits) != 0 {
		t.Errorf("hits = %d, want 0", len(hits))
	}
}

func TestSearchLines(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	j := transcribed(t, s, "alice", "interview",
		Segment{Start: 10, Text: " ein Wort"},
		Segment{Start: 1, Text: " zwei Wort"},
		Segment{Start: 5, Text: " drei Wort"},
		Segment{Start: 2, Text: " vier Wort"},
		Segment{Start: 7, Text: " funf Wort"},
	)

	hits, err := s.Search(ctx, "alice", false, "Wort")
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("hits = %d, want 1", len(hits))
	}
	h := hits[0]
	if h.Listed.Job.ID != j.ID {
		t.Errorf("the hit is the recording %d, want %d", h.Listed.Job.ID, j.ID)
	}
	// Three lines are shown under a transcript, and they are the first ones.
	if len(h.Lines) != 3 {
		t.Fatalf("lines = %d, want 3", len(h.Lines))
	}
	want := []float64{1, 2, 5}
	for i, line := range h.Lines {
		if line.Start != want[i] {
			t.Errorf("line %d starts at %v, want %v", i, line.Start, want[i])
		}
		if !strings.Contains(line.Marked, MarkOpen+"Wort"+MarkClose) {
			t.Errorf("line %d = %q, want the word marked", i, line.Marked)
		}
	}

	// The newest hit comes first.
	newer := transcribed(t, s, "alice", "neu", Segment{Start: 0, Text: " ein Wort"})
	hits, err = s.Search(ctx, "alice", false, "Wort")
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(hits) != 2 {
		t.Fatalf("hits = %d, want 2", len(hits))
	}
	if hits[0].Listed.Job.ID != newer.ID {
		t.Errorf("the first hit is the recording %d, want %d", hits[0].Listed.Job.ID, newer.ID)
	}
}
