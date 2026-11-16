// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
)

// MarkOpen and MarkClose are the two characters that mark the word that
// matched in a search line. They are private-use characters, so that a
// transcript cannot bring them in, and the server turns them into <mark>
// and </mark> only after it has escaped the line (spec §4.8).
const (
	MarkOpen  = "\uE000"
	MarkClose = "\uE001"
)

// maxLines is how many lines a hit shows under a transcript (spec §4.8).
const maxLines = 3

// Line is one line of a hit: the seconds it begins at, and its text with the
// word that matched marked.
type Line struct {
	Start  float64
	Marked string
}

// Hit is one transcript that matches a search, with up to three of its lines
// under it.
type Hit struct {
	Listed Listed
	Lines  []Line
}

// FTSQuery turns what a person typed into a query for the index. Every term
// is quoted, so that what a person types is never FTS5 syntax and never
// answers with an error (spec §4.8).
func FTSQuery(q string) string {
	terms := strings.Fields(q)
	if len(terms) == 0 {
		return `""`
	}
	quoted := make([]string, 0, len(terms))
	for _, t := range terms {
		// A quote inside a term is written twice, which is how FTS5 reads
		// one as text.
		quoted = append(quoted, `"`+strings.ReplaceAll(t, `"`, `""`)+`"`)
	}
	return strings.Join(quoted, " ")
}

// Search finds the transcripts the viewer may see that hold the query, in the
// text of the recording and in its name. Every transcript comes once, the
// newest first, with up to three lines under it (spec §4.8).
func (s *Store) Search(ctx context.Context, viewer string, household bool, q string) ([]Hit, error) {
	query := strings.TrimSpace(q)
	if query == "" {
		// There is nothing to search for, and the caller treats that as no
		// search at all.
		return nil, nil
	}

	segs, err := s.searchSegments(ctx, viewer, household, FTSQuery(query))
	if err != nil {
		return nil, err
	}
	names, err := s.searchNames(ctx, viewer, household, query)
	if err != nil {
		return nil, err
	}

	out, err := s.hitsOf(ctx, segs, names)
	if err != nil {
		return nil, err
	}
	// The newest first.
	slices.SortFunc(out, func(a, b Hit) int {
		if c := b.Listed.Job.FinishedAt.Compare(a.Listed.Job.FinishedAt); c != 0 {
			return c
		}
		return cmp.Compare(b.Listed.Job.ID, a.Listed.Job.ID)
	})
	return out, nil
}

// hitsOf are the hits of a search: the recordings the two lists found, with
// their transcripts and the lines of their text.
func (s *Store) hitsOf(ctx context.Context, segs []segment, names []int64) ([]Hit, error) {
	// The two lists are merged by recording: a recording that is found by
	// its name and by its text comes once, with the lines of its text.
	byJob := map[int64]*Hit{}
	for _, seg := range segs {
		h, ok := byJob[seg.job]
		if !ok {
			h = &Hit{}
			byJob[seg.job] = h
		}
		if len(h.Lines) < maxLines {
			h.Lines = append(h.Lines, Line{Start: seg.start, Marked: seg.marked})
		}
	}
	for _, id := range names {
		if _, ok := byJob[id]; !ok {
			byJob[id] = &Hit{}
		}
	}

	// The recordings that the two lists found.
	ids := make([]int64, 0, len(byJob))
	for id := range byJob {
		ids = append(ids, id)
	}
	found, err := s.listedOf(ctx, ids)
	if err != nil {
		return nil, err
	}

	out := make([]Hit, 0, len(byJob))
	for id, h := range byJob {
		l, ok := found[id]
		if !ok {
			// The recording is gone between the search and the reading of
			// it, and a recording that is not there is nothing to show.
			continue
		}
		h.Listed = l
		out = append(out, *h)
	}
	return out, nil
}

// segment is one row of the segment search: the recording it belongs to, the
// seconds it begins at and its text with the word that matched marked.
type segment struct {
	job    int64
	start  float64
	marked string
}

// searchSegments are the segments that hold the query. The index marks the
// word that matched with the two private-use characters, and the server turns
// them into <mark> and </mark> later (spec §4.8).
func (s *Store) searchSegments(ctx context.Context, viewer string, household bool, query string) ([]segment, error) {
	args := append([]any{query}, searchScope(viewer, household)...)
	rows, err := s.segments.QueryContext(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("store: search the transcripts: %w", err)
	}
	defer rows.Close()
	var out []segment
	for rows.Next() {
		var seg segment
		if err := rows.Scan(&seg.job, &seg.start, &seg.marked); err != nil {
			return nil, fmt.Errorf("store: search the transcripts: %w", err)
		}
		out = append(out, seg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: search the transcripts: %w", err)
	}
	return out, nil
}

// searchNames are the recordings whose name holds the query. The name is
// searched as text, so the characters that LIKE reads as syntax are escaped
// (spec §4.8).
func (s *Store) searchNames(ctx context.Context, viewer string, household bool, query string) ([]int64, error) {
	rows, err := s.names.QueryContext(ctx, append(searchScope(viewer, household), likeEscape(query))...)
	if err != nil {
		return nil, fmt.Errorf("store: search the names: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: search the names: %w", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: search the names: %w", err)
	}
	return out, nil
}

// listedOf are the recordings with these numbers, with their transcripts.
func (s *Store) listedOf(ctx context.Context, ids []int64) (map[int64]Listed, error) {
	out := map[int64]Listed{}
	if len(ids) == 0 {
		return out, nil
	}
	// One question mark per number, so that the numbers are bound and not
	// written into the query.
	placeholders, args := boundIDs(ids)
	rows, err := s.r.QueryContext(ctx,
		`SELECT `+jobColumns+`, t.language, t.duration, t.words
		 FROM job j LEFT JOIN transcript t ON t.job_id = j.id
		 WHERE j.id IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read the recordings: %w", err)
	}
	defer rows.Close()
	reader := newListedReader()
	for rows.Next() {
		l, err := scanListed(reader, rows)
		if err != nil {
			return nil, fmt.Errorf("store: read the recordings: %w", err)
		}
		out[l.Job.ID] = l
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read the recordings: %w", err)
	}
	return out, nil
}

// likeReplacer escapes the characters that LIKE reads as syntax. It is built
// once, because a search asks it for every name it reads.
var likeReplacer = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// likeEscape escapes the characters that LIKE reads as syntax, so that a
// name with a percent or an underscore is searched for as text.
func likeEscape(s string) string {
	return likeReplacer.Replace(s)
}

// markReplacer takes the two characters that mark a hit away. It is built
// once, because every segment of a transcript goes through it.
var markReplacer = strings.NewReplacer(MarkOpen, "", MarkClose, "")

// stripMarks removes the two characters that mark a hit. They belong to the
// search, and a transcript that holds one of them would show a <mark> in the
// results (spec §4.8).
func stripMarks(s string) string {
	return markReplacer.Replace(s)
}

// searchScope is the scope of a search: the viewer, the states of the scope,
// the household and the state of a shared recording.
//
// The scope binds three states, so that one statement serves the lists and the
// searches, and a scope of one state binds it three times.
func searchScope(viewer string, household bool) []any {
	return []any{viewer, StateDone, StateDone, StateDone, householdFlag(household), StateDone}
}

// householdFlag is the household of a query as a number, so that one
// statement serves both views.
func householdFlag(household bool) int {
	if household {
		return 1
	}
	return 0
}
