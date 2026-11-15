// SPDX-License-Identifier: AGPL-3.0-or-later

package export

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/nemesis398/sudr/internal/transcript"
)

// Markdown writes the transcript as Markdown with a YAML front matter, so
// that the file can go into the vault and keeps its values.
//
// The title and the source are quoted, so a name with a colon stays valid
// YAML. The rest of the front matter holds plain values. The times of the
// lines come from transcript.Time, the same way the browser shows them.
func Markdown(w io.Writer, m Model) error {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "title: %s\n", strconv.Quote(m.Title))
	fmt.Fprintf(&b, "source: %s\n", strconv.Quote(m.Source))
	fmt.Fprintf(&b, "language: %s\n", m.Language)
	fmt.Fprintf(&b, "duration: %.1f\n", m.Duration)
	fmt.Fprintf(&b, "words: %d\n", m.Words)
	fmt.Fprintf(&b, "transcribed: %s\n", m.Transcribed.Format(time.RFC3339))
	b.WriteString("---\n\n")
	for _, s := range m.Segments {
		fmt.Fprintf(&b, "[%s] %s\n", transcript.Time(s.Start), strings.TrimSpace(s.Text))
	}
	if _, err := w.Write([]byte(b.String())); err != nil {
		return fmt.Errorf("export: write the markdown: %w", err)
	}
	return nil
}
