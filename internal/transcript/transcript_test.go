// SPDX-License-Identifier: AGPL-3.0-or-later

package transcript

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// fixture is the answer of the engine that the Go and the browser tests
// share: the shape of verbose_json in server.cpp v1.9.5.
const fixture = "../../testdata/answer.json"

func TestParseFixture(t *testing.T) {
	b, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	a, err := Parse(b)
	if err != nil {
		t.Fatalf("parse the fixture: %v", err)
	}
	if a.Language != "german" {
		t.Errorf("language %q, want %q", a.Language, "german")
	}
	if a.Duration != 3730 {
		t.Errorf("duration %v, want %v", a.Duration, 3730.0)
	}
	if len(a.Segments) != 4 {
		t.Fatalf("%d segments, want 4", len(a.Segments))
	}
	for i, want := range []float64{0, 5, 8.4, 3725.5} {
		if a.Segments[i].Start != want {
			t.Errorf("segment %d starts at %v, want %v", i, a.Segments[i].Start, want)
		}
	}
	if want := " Guten Tag, das ist ein Test für die Oberfläche."; a.Segments[0].Text != want {
		t.Errorf("the first segment reads %q, want %q", a.Segments[0].Text, want)
	}
	if got := a.Words(); got != 20 {
		t.Errorf("%d words, want 20", got)
	}
}

// TestParseNoSpeech reads the answer of a recording in which nothing was
// said: no segment and no word.
func TestParseNoSpeech(t *testing.T) {
	a, err := Parse([]byte(`{"language":"german","duration":12.0,"text":"","segments":[]}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(a.Segments) != 0 {
		t.Errorf("%d segments, want none", len(a.Segments))
	}
	if got := a.Words(); got != 0 {
		t.Errorf("%d words, want 0", got)
	}
}

// TestParseRefuses reads answers that are no answers: broken JSON and a
// segment list that is not a list.
func TestParseRefuses(t *testing.T) {
	for _, b := range []string{"not json", `{"segments":"x"}`} {
		if _, err := Parse([]byte(b)); err == nil {
			t.Errorf("%s parsed, want an error", b)
		}
	}
}

func TestTime(t *testing.T) {
	for _, tc := range []struct {
		seconds float64
		want    string
	}{
		{0, "00:00.00"},
		{4.12, "00:04.12"},
		{59.999, "01:00.00"},
		{3599.99, "59:59.99"},
		{3600, "1:00:00.00"},
		{3725.5, "1:02:05.50"},
		{10800.5, "3:00:00.50"},
		{-0.5, "00:00.00"},
		{-1, "00:00.00"},
		{-3600, "00:00.00"},
	} {
		if got := Time(tc.seconds); got != tc.want {
			t.Errorf("Time(%v) is %q, want %q", tc.seconds, got, tc.want)
		}
	}
}

// TestCentiseconds are the hundredths of a second that name a line of a
// transcript. A time below zero is zero, so that a broken answer does not
// put a minus into the link of the line.
func TestCentiseconds(t *testing.T) {
	for _, tc := range []struct {
		seconds float64
		want    int64
	}{
		{0, 0},
		{4.12, 412},
		{12.5, 1250},
		{59.999, 6000},
		{-0.5, 0},
		{-1, 0},
	} {
		if got := Centiseconds(tc.seconds); got != tc.want {
			t.Errorf("Centiseconds(%v) = %d, want %d", tc.seconds, got, tc.want)
		}
	}
}

// TestGzRoundTrip writes an answer, reads it back and reads it with a plain
// gzip reader, the way the browser does.
func TestGzRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "12.json.gz")
	want := []byte(`{"language":"german","text":" Guten Tag."}`)
	if err := WriteGz(path, want); err != nil {
		t.Fatalf("write: %v", err)
	}
	got, err := ReadGz(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("read %q, want %q", got, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("mode %04o, want 0600", mode)
	}
	if got := gunzip(t, path); !bytes.Equal(got, want) {
		t.Errorf("unpacked %q, want %q", got, want)
	}
}

// TestGzMakesTheDirectory writes an answer into a directory that is not there,
// the way the worker writes it into the folder of the person who recorded it.
func TestGzMakesTheDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "transcripts", "alice")
	path := filepath.Join(dir, "12.json.gz")
	want := []byte(`{"language":"german","text":" Guten Tag."}`)
	if err := WriteGz(path, want); err != nil {
		t.Fatalf("write: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat the directory: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Errorf("the directory has mode %04o, want 0700", mode)
	}
	got, err := ReadGz(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("read %q, want %q", got, want)
	}
}

// TestGzReplacesTheAnswer writes an answer twice and looks at the directory:
// only the answer may be in it, the temporary file of the write may not stay,
// and the second write has to replace the first one.
func TestGzReplacesTheAnswer(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "12.json.gz")
	if err := WriteGz(path, []byte(`{"text":" one"}`)); err != nil {
		t.Fatalf("write: %v", err)
	}
	want := []byte(`{"text":" two"}`)
	if err := WriteGz(path, want); err != nil {
		t.Fatalf("write again: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read the directory: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 1 || names[0] != "12.json.gz" {
		t.Errorf("the directory holds %v, want only 12.json.gz", names)
	}
	got, err := ReadGz(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("read %q, want %q", got, want)
	}
}

// gunzip reads a file with a plain gzip reader.
func gunzip(t *testing.T, path string) []byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer f.Close()
	r, err := gzip.NewReader(f)
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("unpack: %v", err)
	}
	return b
}

// The answer of the engine of a recording lies where the queue writes it and
// where the web reads it and deletes it (spec §5.4).
func TestPath(t *testing.T) {
	want := filepath.Join("/var/lib/sudr", "transcripts", "alice", "12.json.gz")
	if got := Path("/var/lib/sudr", "alice", 12); got != want {
		t.Errorf("the path is %q, want %q", got, want)
	}
}
