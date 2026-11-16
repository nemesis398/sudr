// SPDX-License-Identifier: AGPL-3.0-or-later

// Package transcript reads the answer of the engine and formats its times
// (spec §4.6 and §9).
//
// The answer itself is stored as it is, compressed, and the browser draws the
// transcript from that file. What is here is the part the server needs: the
// language, the length, the number of words and the times of the segments.
package transcript

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// Answer is what the engine answered: the language of the recording, how
// long it is, the whole text and the segments the text was cut into.
//
// The fields of the answer that súðr does not use (the token ids, the
// probabilities, the log probabilities) are not read here. The file that is
// stored keeps them, and the browser has them.
type Answer struct {
	Language string    `json:"language"`
	Duration float64   `json:"duration"`
	Text     string    `json:"text"`
	Segments []Segment `json:"segments"`
}

// Segment is one piece of the text, with the seconds it begins and ends at.
type Segment struct {
	Start float64 `json:"start"`
	End   float64 `json:"end"`
	Text  string  `json:"text"`
}

// Parse reads the answer of the engine. Bytes that are not JSON, or JSON of a
// shape that does not fit an answer, are refused with an error.
func Parse(b []byte) (Answer, error) {
	var a Answer
	if err := json.Unmarshal(b, &a); err != nil {
		return Answer{}, fmt.Errorf("read the engine's answer: %w", err)
	}
	return a, nil
}

// Words counts the words of the answer, split on spaces. This is the count
// the interface shows, and it is counted from the text, not from the tokens:
// the engine's words list holds pieces of words, not words.
func (a Answer) Words() int {
	return len(strings.Fields(a.Text))
}

// Centiseconds are the hundredths of a second a time is written in.
//
// The seconds are rounded to whole hundredths, so the last two digits do not
// flicker between two values. The browser rounds the same way, so both have
// to be changed together.
//
// A time below zero is zero, so a broken answer does not put a minus into a
// transcript.
func Centiseconds(seconds float64) int64 {
	if seconds < 0 {
		seconds = 0
	}
	return int64(math.Round(seconds * 100))
}

// Time formats seconds the way the script of a transcript is timed:
// mm:ss.dd under an hour, h:mm:ss.dd from an hour on.
//
// The seconds are rounded to whole hundredths first, so the last two digits
// do not flicker between two values.
//
// A time below zero is shown as zero, so a broken answer does not put a
// minus into a transcript.
func Time(seconds float64) string {
	cs := Centiseconds(seconds)
	if cs < 360000 {
		return fmt.Sprintf("%02d:%02d.%02d", cs/6000, cs/100%60, cs%100)
	}
	return fmt.Sprintf("%d:%02d:%02d.%02d", cs/360000, cs/6000%60, cs/100%60, cs%100)
}

// Path is where the answer of the engine of a recording is stored
// (spec §5.4): the transcripts of the person, the number of the recording
// and the .json.gz of the answer.
//
// The queue writes the file and the web reads it and deletes it, so the
// layout of the state directory is written in one place.
func Path(stateDir, owner string, id int64) string {
	return filepath.Join(stateDir, "transcripts", owner, fmt.Sprintf("%d.json.gz", id))
}

// WriteGz writes the answer of the engine compressed to path.
//
// The file is written to a temporary file in the same directory and renamed
// into place, so a reader never sees half an answer. It is 0600, because the
// transcript belongs to the person who recorded it.
//
// The directory of the file is made when it is not there, with mode 0700, so
// the caller does not have to know the layout of the state directory.
func WriteGz(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create the directory %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".answer-*.json.gz")
	if err != nil {
		return fmt.Errorf("create a temporary file in %s: %w", dir, err)
	}
	name := tmp.Name()
	// The temporary file goes away with any error; after a rename there is
	// nothing left to remove.
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("chmod %s: %w", name, err)
	}
	w := gzip.NewWriter(tmp)
	if _, err := w.Write(b); err != nil {
		w.Close()
		tmp.Close()
		return fmt.Errorf("compress the answer: %w", err)
	}
	if err := w.Close(); err != nil {
		tmp.Close()
		return fmt.Errorf("compress the answer: %w", err)
	}
	if err := errors.Join(tmp.Sync(), tmp.Close()); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// ReadGz reads the answer of the engine from its compressed file, byte for
// byte as it was written. The JSON export serves these bytes, so the file
// and the export are the same thing.
func ReadGz(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	defer f.Close()
	r, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	defer r.Close()
	b, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return b, nil
}
