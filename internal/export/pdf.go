// SPDX-License-Identifier: AGPL-3.0-or-later

package export

import (
	"fmt"
	"io"
	"strings"

	"codeberg.org/go-pdf/fpdf"

	"github.com/nemesis398/sudr/internal/transcript"
)

// The colours of the printed page. The paper is white and the
// text is dark, because a dark PDF comes out of the printer blank unless
// "print backgrounds" is switched on, and that is not a document anybody
// wants. The times are in Latte Mauve, the accent made for a white page.
const (
	baseR, baseG, baseB    = 0x1e, 0x1e, 0x2e
	mutedR, mutedG, mutedB = 0x6c, 0x70, 0x86
	mauveR, mauveG, mauveB = 0x88, 0x39, 0xef
)

// The measures of the page, in millimetres: an A4 page with a margin of 20
// all around, a column of 28 mm for the times and the rest for the text.
const (
	pageWidth = 210.0
	margin    = 20.0
	timeWidth = 28.0
	textWidth = pageWidth - 2*margin - timeWidth
	lineHigh  = 4.5
	// titleHigh is the height of a line of the title. The title wraps, so a
	// long name takes more than one line.
	titleHigh = 8.0
)

// PDF writes the transcript as a PDF page: a title, a line of metadata, a
// rule and the timed lines.
//
// The lines are in Courier, the typewriter face the family already uses, and
// the library's core fonts need no font files, so the repository carries
// none.
//
// The document carries the title and the source file in its properties, the
// way the Markdown carries them in its front matter.
//
// compress says whether the pages are packed. The browser gets the packed
// one; a packed page cannot be read as text, which is why the test of the
// colours and of the encoding looks at the plain one.
func PDF(w io.Writer, m Model, compress bool) error {
	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetCompression(compress)
	pdf.SetMargins(margin, margin, margin)
	pdf.SetAutoPageBreak(true, margin)
	pdf.AddPage()

	// The translator of the library turns a text into cp1252, the encoding
	// the core fonts read.
	tr := pdf.UnicodeTranslatorFromDescriptor("")

	// The document carries the title and the source file, so that a reader
	// names the file and not "untitled".
	pdf.SetTitle(m.Title, true)
	pdf.SetSubject(m.Source, true)

	// The title wraps inside the column of the page: a phone names its
	// recordings long, and a name that runs off the page is a name that is
	// not on the page.
	pdf.SetFont("Helvetica", "B", 14)
	pdf.SetTextColor(baseR, baseG, baseB)
	pdf.SetXY(margin, margin)
	pdf.MultiCell(pageWidth-2*margin, titleHigh, cp1252(tr, m.Title), "", "L", false)

	// The metadata line and the rule sit below the title, wherever the
	// title ends.
	metaY := pdf.GetY() + 1
	pdf.SetFont("Helvetica", "", 9)
	pdf.SetTextColor(mutedR, mutedG, mutedB)
	pdf.SetXY(margin, metaY)
	pdf.CellFormat(0, 5, cp1252(tr, metadata(m)), "", 0, "L", false, 0, "")

	ruleY := metaY + 7
	pdf.SetDrawColor(mutedR, mutedG, mutedB)
	pdf.SetLineWidth(0.2)
	pdf.Line(margin, ruleY, pageWidth-margin, ruleY)

	pdf.SetFont("Courier", "", 9)
	pdf.SetXY(margin, ruleY)
	for _, s := range m.Segments {
		// The time sits in its own column, in Latte Mauve, and the text
		// takes the rest of the width, in Base.
		pdf.SetX(margin)
		pdf.SetTextColor(mauveR, mauveG, mauveB)
		pdf.CellFormat(timeWidth, lineHigh, "["+transcript.Time(s.Start)+"]", "", 0, "L", false, 0, "")
		pdf.SetTextColor(baseR, baseG, baseB)
		pdf.MultiCell(textWidth, lineHigh, cp1252(tr, strings.TrimSpace(s.Text)), "", "L", false)
	}

	if err := pdf.Output(w); err != nil {
		return fmt.Errorf("export: write the PDF: %w", err)
	}
	return nil
}

// metadata is the line under the title: the language, the length of the
// recording as h:mm:ss, the number of words and the moment it was transcribed.
// The times of the lines themselves carry hundredths and come from
// transcript.Time.
func metadata(m Model) string {
	s := int(m.Duration)
	words := "words"
	if m.Words == 1 {
		words = "word"
	}
	return fmt.Sprintf("%s · %d:%02d:%02d · %d %s · %s",
		m.Language, s/3600, s%3600/60, s%60, m.Words, words, m.Transcribed.Format("2 Jan 2006, 15:04"))
}

// cp1252 turns a text into the bytes the core fonts of the PDF read.
//
// The translator of the library knows cp1252 and writes a '.' for a rune it
// does not know. The map of cp1252 holds only the codes from 0x80 on, so no
// rune of it maps to a '.', and a '.' means the rune is outside cp1252 and
// becomes a '?'.
func cp1252(tr func(string) string, s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x80 {
			b.WriteByte(byte(r))
			continue
		}
		out := tr(string(r))
		if len(out) != 1 || out == "." {
			b.WriteByte('?')
			continue
		}
		b.WriteString(out)
	}
	return b.String()
}
