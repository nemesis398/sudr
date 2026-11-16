// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"html"
	"html/template"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/nemesis398/sudr/internal/say"
	"github.com/nemesis398/sudr/internal/store"
	"github.com/nemesis398/sudr/internal/transcript"
)

// transcripts is what the transcripts page draws: the transcripts the reader
// may see, or the hits of a search (spec §4.8).
type transcripts struct {
	// Count is the heading of the list.
	Count string
	// Rows are the transcripts, the newest first.
	Rows []transcriptRow
	// Empty is what the list says when it holds nothing.
	Empty string
}

// transcriptRow is one transcript of the list.
type transcriptRow struct {
	ID       int64
	Name     string
	Owner    string
	Language string
	Words    int
	Length   string
	When     string
	// Lines are the lines that matched, under a transcript of a search.
	Lines []hitLine
}

// hitLine is one line of a hit: the time it begins at and its text with the
// word that matched marked.
type hitLine struct {
	// Href is the link to the line on the transcript page.
	Href string
	Time string
	Text template.HTML
}

// transcriptsOf draws the transcripts page: the transcripts the reader may
// see, or the hits of the search, with the lines that matched under them.
//
// The results are drawn here and not by the browser, because the index marks
// the hits and the marks have to be turned into HTML after the line is
// escaped (spec §4.8).
func (s *Server) transcriptsOf(ctx context.Context, viewer, sp, q string) transcripts {
	t := transcripts{
		Count: fmt.Sprintf(say.SecTranscripts, 0),
		Empty: say.SecRecentEmpty,
	}
	if s.deps.Store == nil {
		return t
	}
	house := sp == "household"
	now := time.Now()

	if strings.TrimSpace(q) == "" {
		listed, err := s.deps.Store.Transcripts(ctx, viewer, house)
		if err != nil {
			slog.Error("the transcripts could not be read", "error", err)
			return t
		}
		for _, l := range listed {
			t.Rows = append(t.Rows, transcriptRowOf(l, viewer, house, nil, now))
		}
	} else {
		// A search that finds nothing says so, and not that there is no
		// transcript yet.
		t.Empty = say.SecNoHits
		hits, err := s.deps.Store.Search(ctx, viewer, house, q)
		if err != nil {
			slog.Error("the transcripts could not be searched", "error", err)
			return t
		}
		for _, h := range hits {
			t.Rows = append(t.Rows, transcriptRowOf(h.Listed, viewer, house, h.Lines, now))
		}
	}
	t.Count = fmt.Sprintf(say.SecTranscripts, len(t.Rows))
	return t
}

// transcriptRowOf is one transcript of the list: the facts of the recording,
// the name of its owner in the household view, and the lines that matched
// under it.
func transcriptRowOf(l store.Listed, viewer string, house bool, lines []store.Line, now time.Time) transcriptRow {
	seconds := l.Transcript.Duration
	if seconds == 0 {
		seconds = l.Job.AudioSeconds
	}
	row := transcriptRow{
		ID:       l.Job.ID,
		Name:     l.Job.Name,
		Language: l.Transcript.Language,
		Words:    l.Transcript.Words,
		Length:   length(seconds),
		When:     when(l.Job.FinishedAt, now),
	}
	if house && l.Job.Owner != viewer {
		row.Owner = l.Job.Owner
	}
	for _, line := range lines {
		// The line is named in hundredths of a second, the way the
		// browser names the lines of the script, so that the link finds
		// the line (spec §4.6).
		cs := transcript.Centiseconds(line.Start)
		row.Lines = append(row.Lines, hitLine{
			Href: "/transcript/" + strconv.FormatInt(l.Job.ID, 10) + "#t-" + strconv.FormatInt(cs, 10),
			Time: transcript.Time(line.Start),
			Text: markHTML(line.Marked),
		})
	}
	return row
}

// markHTML turns a line of a hit into HTML: the text is escaped first, and
// only then do the two private-use characters become <mark> and </mark>, so
// that a transcript that holds markup can never inject it (spec §4.8).
func markHTML(s string) template.HTML {
	escaped := html.EscapeString(s)
	escaped = strings.ReplaceAll(escaped, store.MarkOpen, "<mark>")
	escaped = strings.ReplaceAll(escaped, store.MarkClose, "</mark>")
	return template.HTML(escaped)
}
