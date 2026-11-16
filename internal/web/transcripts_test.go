// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/nemesis398/sudr/internal/say"
	"github.com/nemesis398/sudr/internal/store"
)

// transcribed gives a recording of a person its transcript, with the
// segments of its text.
func transcribed(t *testing.T, w *world, owner, name string, segs ...store.Segment) int64 {
	t.Helper()
	id := createJob(t, w, owner, name, 120)
	saveTranscript(t, w, id, 120, 12, segs...)
	return id
}

// The line of a hit is escaped before it is marked, so that a transcript
// that holds markup can never inject it (spec §4.8, Review Focus 5).
func TestMarkEscapesFirst(t *testing.T) {
	got := string(markHTML("a <b> \uE000c\uE001 & d"))
	want := "a &lt;b&gt; <mark>c</mark> &amp; d"
	if got != want {
		t.Errorf("markHTML = %q, want %q", got, want)
	}
}

// The transcripts page lists the transcripts the reader may see, the newest
// first. The household view adds the ones that others shared, with the name
// of their owner.
func TestTranscriptsList(t *testing.T) {
	w := newWorld(t, "alice")

	transcribed(t, w, "alice", "first.wav", store.Segment{Start: 0, Text: " Guten Tag"})
	transcribed(t, w, "alice", "second.wav", store.Segment{Start: 0, Text: " Guten Tag"})
	transcribed(t, w, "alice", "third.wav", store.Segment{Start: 0, Text: " Guten Tag"})

	// A transcript of bob that she shared, and one that she did not.
	shared := transcribed(t, w, "bob", "shared.wav", store.Segment{Start: 0, Text: " Guten Tag"})
	if err := w.store.SetShared(context.Background(), "bob", shared, true); err != nil {
		t.Fatal(err)
	}
	transcribed(t, w, "bob", "private.wav", store.Segment{Start: 0, Text: " Guten Tag"})

	rec := w.get(t, "/transcripts")
	if rec.Code != http.StatusOK {
		t.Fatalf("the transcripts page answered %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "transcripts · 3") {
		t.Errorf("the page does not head with the count of the transcripts")
	}
	for _, want := range []string{"first.wav", "second.wav", "third.wav"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page does not list %q", want)
		}
	}
	// The newest first.
	if strings.Index(body, "third.wav") > strings.Index(body, "first.wav") {
		t.Error("the list does not show the newest transcript first")
	}
	// The transcript of bob is not the reader's, and it is not shared with
	// the reader's own space.
	if strings.Contains(body, "shared.wav") || strings.Contains(body, "private.wav") {
		t.Error("the own view shows the transcript of another person")
	}

	// The household view adds the shared one, with the name of its owner.
	rec = w.get(t, "/transcripts?space=household")
	if rec.Code != http.StatusOK {
		t.Fatalf("the household view answered %d, want 200", rec.Code)
	}
	body = rec.Body.String()
	if !strings.Contains(body, "transcripts · 4") {
		t.Errorf("the household view does not head with the count of the transcripts")
	}
	if !strings.Contains(body, "shared.wav") {
		t.Error("the household view does not show the transcript bob shared")
	}
	if !strings.Contains(body, `data-owner="bob"`) {
		t.Error("the shared transcript does not show who it belongs to")
	}
	if strings.Contains(body, "private.wav") {
		t.Error("the household view shows the transcript bob did not share")
	}
}

// The search finds the transcripts that hold the term, and every hit links
// to the line it is on.
func TestSearchPage(t *testing.T) {
	w := newWorld(t, "alice")
	id := transcribed(t, w, "alice", "interview.wav",
		store.Segment{Start: 0, Text: " Guten Tag"},
		store.Segment{Start: 12.5, Text: " Der Müller kam."})

	rec := w.get(t, "/transcripts?q=Muller")
	if rec.Code != http.StatusOK {
		t.Fatalf("the search answered %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "<mark>Müller</mark>") {
		t.Errorf("the page does not mark the word that matched:\n%s", body)
	}
	// The link points at the line the hit is on, in hundredths of a second.
	want := fmt.Sprintf("/transcript/%d#t-1250", id)
	if !strings.Contains(body, want) {
		t.Errorf("the page does not link to %q", want)
	}
}

// The link of a hit names the line in hundredths of a second, the way the
// browser names the lines of the script. A broken answer with a time below
// zero names the line at zero and not with a minus (spec §4.6).
func TestHitLinkNamesTheLine(t *testing.T) {
	w := newWorld(t, "alice")
	id := transcribed(t, w, "alice", "interview.wav",
		store.Segment{Start: -0.5, Text: " Guten Tag"})

	rec := w.get(t, "/transcripts?q=Tag")
	body := rec.Body.String()
	want := fmt.Sprintf("/transcript/%d#t-0", id)
	if !strings.Contains(body, want) {
		t.Errorf("the page does not link to %q:\n%s", want, body)
	}
	if !strings.Contains(body, "00:00.00") {
		t.Errorf("the hit does not show the time of the line:\n%s", body)
	}
}

// What a person types is never FTS5 syntax, so the search answers with a
// page and not with an error.
func TestSearchOddInput(t *testing.T) {
	w := newWorld(t, "alice")
	transcribed(t, w, "alice", "interview.wav", store.Segment{Start: 0, Text: " Guten Tag"})

	for _, q := range []string{`"`, "*", "NEAR("} {
		rec := w.get(t, "/transcripts?q="+url.QueryEscape(q))
		if rec.Code != http.StatusOK {
			t.Errorf("the search %q answered %d, want 200", q, rec.Code)
			continue
		}
		// The page says that nothing was found, and not that something
		// went wrong.
		if !strings.Contains(rec.Body.String(), say.SecNoHits) {
			t.Errorf("the search %q does not say that nothing was found", q)
		}
	}

	// The search still finds the transcript that is there. A search that
	// found nothing at all would say nothing wrong above.
	rec := w.get(t, "/transcripts?q=Tag")
	body := rec.Body.String()
	if !strings.Contains(body, "interview.wav") {
		t.Errorf("the search does not find the transcript that is there:\n%s", body)
	}
	if !strings.Contains(body, "<mark>Tag</mark>") {
		t.Errorf("the search does not mark the word that matched:\n%s", body)
	}
}

// The transcript of another person is not in the list, neither in the own
// view nor in the household view, unless its owner shared it.
func TestSearchScope(t *testing.T) {
	w := newWorld(t, "alice")
	transcribed(t, w, "bob", "bob-private.wav", store.Segment{Start: 0, Text: " Ein Wort."})
	transcribed(t, w, "alice", "mine.wav", store.Segment{Start: 0, Text: " Ein Wort."})

	for _, path := range []string{"/transcripts?q=Wort", "/transcripts?q=Wort&space=household"} {
		rec := w.get(t, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s answered %d, want 200", path, rec.Code)
		}
		body := rec.Body.String()
		if strings.Contains(body, "bob-private.wav") {
			t.Errorf("%s shows the transcript of another person", path)
		}
		// The transcript of the reader is found in both views. A search
		// that found nothing at all would say nothing wrong above.
		if !strings.Contains(body, "mine.wav") {
			t.Errorf("%s does not find the transcript of the reader:\n%s", path, body)
		}
	}
}

// The search field of the bar keeps the query, so that the reader sees
// what they searched for.
func TestSearchKeepsTheQuery(t *testing.T) {
	w := newWorld(t, "alice")
	rec := w.get(t, "/transcripts?q=Muller")
	if rec.Code != http.StatusOK {
		t.Fatalf("the page answered %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `type="search" id="search" name="q" value="Muller"`) {
		t.Error("the search field does not keep the query")
	}
}

// The switch of the bar submits to the page the reader is on, so that
// picking the household does not carry them away from it.
func TestSpaceStaysOnThePage(t *testing.T) {
	w := newWorld(t, "alice")
	if !strings.Contains(w.get(t, "/").Body.String(), `<form class="space" method="get" action="/">`) {
		t.Error("the switch of the overview does not submit to the overview")
	}
	if !strings.Contains(w.get(t, "/transcripts").Body.String(), `<form class="space" method="get" action="/transcripts">`) {
		t.Error("the switch of the transcripts page does not submit to the transcripts page")
	}
	// A page that is not a tab keeps the reader on it as well.
	id := transcribed(t, w, "alice", "interview.wav", store.Segment{Start: 0, Text: " Guten Tag"})
	path := "/transcript/" + strconv.FormatInt(id, 10)
	if !strings.Contains(w.get(t, path).Body.String(), `<form class="space" method="get" action="`+path+`">`) {
		t.Error("the switch of the transcript page does not submit to the transcript page")
	}
}

// The page carries no id twice: the page script finds the first one in the
// document and puts the fragment there.
func TestTranscriptsCarriesNoIDTwice(t *testing.T) {
	w := newWorld(t, "alice")
	rec := w.get(t, "/transcripts")
	if rec.Code != http.StatusOK {
		t.Fatalf("the page answered %d, want 200", rec.Code)
	}
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(`\bid="([^"]+)"`).FindAllStringSubmatch(rec.Body.String(), -1) {
		if seen[m[1]] {
			t.Errorf("the page carries the id %q twice", m[1])
		}
		seen[m[1]] = true
	}
}

// The list of the transcripts page is a piece like every other, so that the
// event stream can push it when the hits change (spec §4.8). The query comes
// with the subscriber, because the hits depend on what was searched for.
func TestFragmentsOfTheTranscriptsPage(t *testing.T) {
	w := newWorld(t, "alice")
	transcribed(t, w, "alice", "interview.wav",
		store.Segment{Start: 0, Text: " Guten Tag"},
		store.Segment{Start: 12.5, Text: " Der Müller kam."})

	pieces := w.server.fragments("alice", "own", "transcripts", "Muller")
	html, ok := pieces["transcripts"]
	if !ok {
		t.Fatal("the pieces of the transcripts page lack the list")
	}
	if !strings.Contains(html, "<mark>Müller</mark>") {
		t.Errorf("the list of the pieces does not mark the word that matched:\n%s", html)
	}
	for _, name := range []string{"need", "foot"} {
		if _, ok := pieces[name]; !ok {
			t.Errorf("the pieces of the transcripts page lack %q", name)
		}
	}
	if _, ok := pieces["queue"]; ok {
		t.Error("the pieces of the transcripts page carry the queue")
	}
}
