// SPDX-License-Identifier: AGPL-3.0-or-later

package export

import (
	"bytes"
	"flag"
	"mime"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"codeberg.org/go-pdf/fpdf"

	"github.com/nemesis398/sudr/internal/transcript"
)

// writePDF is where TestPDFCompressed writes its PDF, so that the file can
// be opened and looked at. It is empty in an ordinary run.
var writePDF = flag.String("write", "", "write the PDF of TestPDFCompressed to this path")

// fixture is the engine's answer that the tests export: the shape of
// verbose_json in server.cpp v1.9.5.
const fixture = "../../testdata/answer.json"

// model is the transcript the tests export: the segments of the answer in
// testdata/answer.json, with a title, a source and a language.
//
// The times are shown in Europe/Berlin, so the test sets it there.
func model(t *testing.T) Model {
	t.Helper()
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatalf("the times of the exports are shown in Europe/Berlin: %v", err)
	}
	time.Local = loc
	b, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	a, err := transcript.Parse(b)
	if err != nil {
		t.Fatalf("parse the fixture: %v", err)
	}
	return Model{
		Title:       "interview.wav",
		Source:      "interview.wav",
		Language:    "german",
		Duration:    3730,
		Words:       20,
		Transcribed: time.Date(2026, 11, 15, 9, 12, 0, 0, time.Local),
		Segments:    a.Segments,
	}
}

func TestMarkdown(t *testing.T) {
	var buf bytes.Buffer
	if err := Markdown(&buf, model(t)); err != nil {
		t.Fatalf("write the markdown: %v", err)
	}
	want := `---
title: "interview.wav"
source: "interview.wav"
language: german
duration: 3730.0
words: 20
transcribed: 2026-11-15T09:12:00+01:00
---

[00:00.00] Guten Tag, das ist ein Test für die Oberfläche.
[00:05.00] Wir prüfen die Selbstwirksamkeitserwartung.
[00:08.40] Und <b>das</b> ist alles.
[1:02:05.50] Nach einer Stunde.
`
	if buf.String() != want {
		t.Errorf("the markdown is\n%q\nwant\n%q", buf.String(), want)
	}
}

func TestMarkdownQuotes(t *testing.T) {
	m := model(t)
	m.Title = `a: "b"`
	var buf bytes.Buffer
	if err := Markdown(&buf, m); err != nil {
		t.Fatalf("write the markdown: %v", err)
	}
	if !strings.Contains(buf.String(), `title: "a: \"b\""`) {
		t.Errorf("a name with a colon stays valid YAML, got\n%s", buf.String())
	}
}

func TestPDF(t *testing.T) {
	var buf bytes.Buffer
	if err := PDF(&buf, model(t), false); err != nil {
		t.Fatalf("write the PDF: %v", err)
	}
	b := buf.Bytes()
	if !bytes.HasPrefix(b, []byte("%PDF-1.")) {
		t.Errorf("the file begins with %q", b[:min(len(b), 16)])
	}
	if !bytes.Contains(b, []byte("%%EOF")) {
		t.Error("the file has no end marker")
	}
	// Latte Mauve #8839ef: 136/255, 57/255 and 239/255.
	if !bytes.Contains(b, []byte("0.533 0.224 0.937 rg")) {
		t.Error("the times are not in Latte Mauve")
	}
	// Base #1e1e2e: 30/255, 30/255 and 46/255.
	if !bytes.Contains(b, []byte("0.118 0.118 0.180 rg")) {
		t.Error("the text is not in Base")
	}
	if !bytes.Contains(b, []byte("Oberfl\xe4che")) {
		t.Error("the text is not written in cp1252")
	}
	for _, tm := range []string{"00:00.00", "00:05.00", "00:08.40", "1:02:05.50"} {
		if n := bytes.Count(b, []byte(tm)); n != 1 {
			t.Errorf("the time %s is in the file %d times", tm, n)
		}
	}
}

// TestPDFTitleFits writes a PDF with a long recording name and looks at the
// page: the title has to wrap inside the column, every word of it has to be
// on the page, and the head below it has to follow.
func TestPDFTitleFits(t *testing.T) {
	m := model(t)
	m.Title = strings.Repeat("TITEL ", 24)
	var buf bytes.Buffer
	if err := PDF(&buf, m, false); err != nil {
		t.Fatalf("write the PDF: %v", err)
	}
	title := linesWith(t, buf.Bytes(), "TITEL")
	if len(title) < 2 {
		t.Fatalf("the title is in %d line(s), want it wrapped into more than one", len(title))
	}
	if got := strings.Count(joinedText(title), "TITEL"); got != 24 {
		t.Errorf("the title holds %d words, want 24", got)
	}
	measure := fpdf.New("P", "mm", "A4", "")
	measure.AddPage()
	measure.SetFont("Helvetica", "B", 14)
	for _, l := range title {
		x := l.x * 25.4 / 72
		w := measure.GetStringWidth(l.text)
		if x+w > pageWidth-margin {
			t.Errorf("a line of the title ends at %v mm, the page ends at %v mm", x+w, pageWidth-margin)
		}
	}
	// The metadata line sits below the title, and not on it.
	head := linesWith(t, buf.Bytes(), "words")
	if len(head) != 1 {
		t.Fatalf("the metadata line is %d times in the file, want once", len(head))
	}
	if head[0].y >= title[len(title)-1].y {
		t.Errorf("the metadata line is at %v, the title ends at %v", head[0].y, title[len(title)-1].y)
	}
}

func TestPDFCodepage(t *testing.T) {
	m := model(t)
	m.Segments = []transcript.Segment{{Start: 0, End: 1, Text: "Grüße € ł 中"}}
	var buf bytes.Buffer
	if err := PDF(&buf, m, false); err != nil {
		t.Fatalf("write the PDF: %v", err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("Gr\xfc\xdfe \x80 ? ?")) {
		t.Errorf("a rune outside cp1252 becomes a question mark, got\n%q", buf.Bytes())
	}
}

func TestPDFCompressed(t *testing.T) {
	var plain, packed bytes.Buffer
	if err := PDF(&plain, model(t), false); err != nil {
		t.Fatalf("write the PDF: %v", err)
	}
	if err := PDF(&packed, model(t), true); err != nil {
		t.Fatalf("write the PDF: %v", err)
	}
	if !bytes.HasPrefix(packed.Bytes(), []byte("%PDF-1.")) {
		t.Errorf("the file begins with %q", packed.Bytes()[:min(len(packed.Bytes()), 16)])
	}
	if packed.Len() >= plain.Len() {
		t.Errorf("the compressed file is %d bytes, the plain one %d", packed.Len(), plain.Len())
	}
	if *writePDF != "" {
		if err := os.WriteFile(*writePDF, packed.Bytes(), 0o600); err != nil {
			t.Fatalf("write %s: %v", *writePDF, err)
		}
	}
}

func TestFileName(t *testing.T) {
	if got := FileName("interview.wav", "md"); got != "interview.md" {
		t.Errorf("FileName(\"interview.wav\", \"md\") is %q", got)
	}
	if got := FileName("noext", "pdf"); got != "noext.pdf" {
		t.Errorf("FileName(\"noext\", \"pdf\") is %q", got)
	}
}

func TestDisposition(t *testing.T) {
	mt, params, err := mime.ParseMediaType(Disposition("Grüße.md"))
	if err != nil {
		t.Fatalf("the disposition is not a media type: %v", err)
	}
	if mt != "attachment" {
		t.Errorf("the disposition is %q", mt)
	}
	if params["filename"] != "Grüße.md" {
		t.Errorf("the filename is %q", params["filename"])
	}
}

// placed is a text on the page: where it stands and what it says.
type placed struct {
	x    float64
	y    float64
	text string
}

// streamRe finds the content of the streams of a PDF.
var streamRe = regexp.MustCompile(`(?s)stream\r?\n(.*?)endstream`)

// placedRe finds the texts of a content stream with the place where they
// stand.
var placedRe = regexp.MustCompile(`BT (\d+\.\d+) (\d+\.\d+) Td \((.*)\)Tj`)

// linesWith gives the texts of a PDF that hold a word, with the place where
// they stand, in the order they are written.
func linesWith(t *testing.T, pdf []byte, word string) []placed {
	t.Helper()
	var out []placed
	for _, stream := range streamRe.FindAllStringSubmatch(string(pdf), -1) {
		for _, m := range placedRe.FindAllStringSubmatch(stream[1], -1) {
			if !strings.Contains(m[3], word) {
				continue
			}
			x, err := strconv.ParseFloat(m[1], 64)
			if err != nil {
				t.Fatalf("the place %q is not a number: %v", m[1], err)
			}
			y, err := strconv.ParseFloat(m[2], 64)
			if err != nil {
				t.Fatalf("the place %q is not a number: %v", m[2], err)
			}
			out = append(out, placed{x: x, y: y, text: m[3]})
		}
	}
	return out
}

// joinedText gives the texts of the placed texts as one string.
func joinedText(lines []placed) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.text)
	}
	return b.String()
}

// The line under the title counts the words, and one word is not "1 words".
func TestMetadataCountsTheWords(t *testing.T) {
	for _, tc := range []struct {
		words int
		want  string
	}{
		{1, " · 1 word · "},
		{2, " · 2 words · "},
	} {
		if got := metadata(Model{Language: "german", Words: tc.words}); !strings.Contains(got, tc.want) {
			t.Errorf("metadata of %d words = %q, want it to hold %q", tc.words, got, tc.want)
		}
	}
}
