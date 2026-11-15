// SPDX-License-Identifier: AGPL-3.0-or-later

// Package export writes a transcript as Markdown and as PDF (spec §4.10).
//
// The three exports of the interface render the same model: the title, the
// source file, the language, the duration, the word count, the moment it was
// transcribed and the segments with their times. The JSON export is the
// answer of the engine as it is and is sent from the compressed file; this
// package writes the other two.
package export

import (
	"mime"
	"strings"
	"time"

	"github.com/nemesis398/sudr/internal/transcript"
)

// Model is a transcript, ready to be written out.
type Model struct {
	Title       string
	Source      string
	Language    string
	Duration    float64
	Words       int
	Transcribed time.Time
	Segments    []transcript.Segment
}

// FileName gives the name a browser saves an export under: the name of the
// recording without its extension, and the extension of the export.
//
// The extension of the recording is replaced, not kept: the Markdown export
// of interview.wav is interview.md and not interview.wav.md.
func FileName(name, ext string) string {
	base := name
	if i := strings.LastIndex(base, "."); i > 0 {
		base = base[:i]
	}
	return base + "." + ext
}

// Disposition gives the header that sends the export as a file, with the
// name the browser shows.
//
// The name is written as a media type, so a name with a space, a quote or an
// umlaut stays whole.
func Disposition(filename string) string {
	return mime.FormatMediaType("attachment", map[string]string{"filename": filename})
}
