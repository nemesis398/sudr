// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nemesis398/sudr/internal/queue"
)

// A count takes the singular for one and the plural for the rest, zero
// included, in every sentence that prints one.
func TestCountsTakeTheSingularForOne(t *testing.T) {
	for _, tc := range []struct {
		n         int
		one, many string
		want      string
	}{
		{0, "job", "jobs", "0 jobs"},
		{1, "job", "jobs", "1 job"},
		{2, "job", "jobs", "2 jobs"},
	} {
		if got := count(tc.n, tc.one, tc.many); got != tc.want {
			t.Errorf("count(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
	if got := numbersOf(1, 1, 1); got != "1 recording · 1 word · 1 minute" {
		t.Errorf("the numbers of one of each: %q", got)
	}
	if got := numbersOf(2, 0, 3); got != "2 recordings · 0 words · 3 minutes" {
		t.Errorf("the numbers: %q", got)
	}
	if got := queueCountOf(1); got != "1 job" {
		t.Errorf("the queue of one: %q", got)
	}
	if got := vocabCountOf(1); got != "1 word" {
		t.Errorf("the vocabulary of one: %q", got)
	}
	if got := count(1, "word", "words"); got != "1 word" {
		t.Errorf("the words of a transcript, one: %q", got)
	}
	if got := fmt.Sprintf(enginesAskedText, count(1, "engine", "engines")); got != "Asked 1 engine." {
		t.Errorf("the engines asked, one: %q", got)
	}
	if got, _ := footText([]queue.InstanceStatus{{Base: "http://127.0.0.1:8081"}}, time.Now()); got != "the engine answers · 0 of 1 worker busy" {
		t.Errorf("the footer with one engine: %q", got)
	}
	if got := vocabSavedOf(1); got != "Saved the vocabulary with 1 word." {
		t.Errorf("the saved vocabulary of one: %q", got)
	}
}

// The confirmation of the archive's removal says how many waiting recordings
// go with it: nothing about them for none, the singular for one.
func TestTheArchiveRemovalCountsItsRecordings(t *testing.T) {
	for _, tc := range []struct {
		n    int
		want string
	}{
		{0, "No recording is waiting for it, so none is deleted."},
		{1, "Its waiting recording is deleted with it."},
		{2, "Its 2 waiting recordings are deleted with it."},
	} {
		if got := removeArchiveWords(tc.n); got != tc.want {
			t.Errorf("removeArchiveWords(%d) = %q, want %q", tc.n, got, tc.want)
		}
	}
}

// A reason that ends with a full stop does not double it, and a failure
// without a detail ends the sentence after what failed.
func TestSentencesKeepOneFullStop(t *testing.T) {
	for _, reason := range []string{"the share is full", "the share is full."} {
		want := "The archive refused the recording: the share is full. It stays on the server."
		if got := archiveRefusal(reason); got != want {
			t.Errorf("archiveRefusal(%q) = %q", reason, got)
		}
	}
	if got := archiveRefusal(""); got != "" {
		t.Errorf("archiveRefusal of no reason = %q, want nothing", got)
	}
	for stored, want := range map[string]string{
		queue.FailEngine:               "The engine refused the file.",
		queue.FailEngine + ": ":        "The engine refused the file.",
		queue.FailEngine + ": boom.":   "The engine refused the file: boom.",
		queue.FailExtract:              "The sound could not be extracted.",
		queue.FailExtract + ": exit 1": "The sound could not be extracted: exit 1.",
	} {
		got := failText(stored)
		if got != want {
			t.Errorf("failText(%q) = %q, want %q", stored, got, want)
		}
		if strings.Contains(got, ": .") || strings.Contains(got, "..") {
			t.Errorf("failText(%q) = %q has a stray full stop", stored, got)
		}
	}
}
