// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/config"
	"github.com/nemesis398/sudr/internal/media/mediatest"
	"github.com/nemesis398/sudr/internal/queue"
	"github.com/nemesis398/sudr/internal/say"
	"github.com/nemesis398/sudr/internal/store"
	"github.com/nemesis398/sudr/internal/whisper/fakeengine"
)

// world is the world a test works in: a real store, a queue with two fake
// engines, a hub and the pages of the service. The person is put into the
// context of every request, so that a test does not have to sign in through
// the provider.
type world struct {
	store  *store.Store
	queue  *queue.Queue
	hub    *Hub
	server *Server
	state  string
	person string
}

// newWorld builds the world for a test.
func newWorld(t *testing.T, person string) *world {
	t.Helper()
	return newWorldWith(t, person, testLimits())
}

// testLimits are the limits of the spec, with a file system that has room
// for everything: the tests must not depend on how much space the machine
// has.
func testLimits() Limits {
	l := DefaultLimits()
	l.Free = func(string) (int64, error) { return 100 << 30, nil }
	return l
}

// newWorldWith builds the world with limits of its own, for the tests that
// need other limits than the ones of the spec.
func newWorldWith(t *testing.T, person string, limits Limits) *world {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "db"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	// The two engines of the queue are fakes: they answer like a
	// whisper-server, so that the queue has something to talk to.
	answer, err := os.ReadFile(filepath.Join("..", "..", "testdata", "answer.json"))
	if err != nil {
		t.Fatal(err)
	}
	var instances []string
	for range 2 {
		fake := httptest.NewServer(fakeengine.New(fakeengine.Options{Answer: answer}))
		t.Cleanup(fake.Close)
		instances = append(instances, fake.URL)
	}

	hub := NewHub()
	q := queue.New(queue.Options{
		Store:     st,
		Instances: instances,
		StateDir:  dir,
		Notify:    hub.Notify,
	})

	srv := New(config.Config{
		Listen:    "192.0.2.10:8090",
		PublicURL: "https://transcribe.example.com",
		StateDir:  dir,
		Instances: instances,
	}, Deps{
		Store:    st,
		Queue:    q,
		Hub:      hub,
		Token:    testToken,
		StateDir: dir,
		Limits:   limits,
	})

	// The person comes from the context: the gate of the service asks for
	// a session, and a test has none.
	srv.gate = func(next http.Handler) http.Handler { return next }

	return &world{
		store:  st,
		queue:  q,
		hub:    hub,
		server: srv,
		state:  dir,
		person: person,
	}
}

// handler is the service behind the request guard, with the person in the
// context.
func (w *world) handler(t *testing.T) http.Handler {
	t.Helper()
	return w.as(t, w.person)
}

// as is the service behind the request guard, with another person in the
// context.
func (w *world) as(t *testing.T, person string) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	w.server.routes(mux)
	return asPerson(Guard(staticFirst(mux), testHost, testOrigin, testToken), person)
}

// asPerson puts a person into the context of every request.
func asPerson(next http.Handler, person string) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(rw, r.WithContext(auth.WithPerson(r.Context(), person)))
	})
}

// get asks the world for a page.
func (w *world) get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	req.Host = testHost
	req.Header.Set("Accept", "text/html")
	rec := httptest.NewRecorder()
	w.handler(t).ServeHTTP(rec, req)
	return rec
}

// createJob puts a recording into the queue of a person.
func createJob(t *testing.T, w *world, owner, name string, seconds float64) int64 {
	t.Helper()
	j, err := w.store.CreateJob(context.Background(), store.NewJob{
		Owner:        owner,
		Name:         name,
		UploadPath:   filepath.Join(w.state, "uploads", owner, name),
		Language:     "auto",
		AudioSeconds: seconds,
	})
	if err != nil {
		t.Fatal(err)
	}
	return j.ID
}

// saveTranscript gives a recording its transcript, so that it is done.
//
// The segments are the text of the transcript. A recording that gets none
// gets the text of the test, so that the pages have something to show.
func saveTranscript(t *testing.T, w *world, id int64, seconds float64, words int, segs ...store.Segment) {
	t.Helper()
	if len(segs) == 0 {
		segs = []store.Segment{{Start: 0, Text: "Guten Tag"}}
	}
	err := w.store.SaveTranscript(context.Background(), id,
		store.TranscriptRow{Language: "german", Duration: seconds, Words: words},
		segs, 1)
	if err != nil {
		t.Fatal(err)
	}
}

// The overview shows the queue of the person, the counter and the last
// transcripts. The transcripts that others shared are among them, marked
// with whose they are, and under them the household: every account, with
// how many recordings it has waiting.
func TestOverview(t *testing.T) {
	w := newWorld(t, "alice")
	ctx := context.Background()

	// The accounts of the household. Carol has no recording at all, and
	// he is in the household all the same.
	for _, a := range []store.Account{
		{Username: "alice", DisplayName: "Alice Example"},
		{Username: "bob", DisplayName: "Bob"},
		{Username: "carol", DisplayName: "Carol"},
	} {
		if _, err := w.store.MakeAccount(ctx, a); err != nil {
			t.Fatal(err)
		}
	}

	// Three recordings of the person, one of them at the engine.
	for _, name := range []string{"meeting.m4a", "lecture.mp4", "interview.wav"} {
		createJob(t, w, "alice", name, 2520)
	}
	if _, err := w.store.Claim(ctx); err != nil {
		t.Fatal(err)
	}
	// A recording of the person that is done.
	done := createJob(t, w, "alice", "greetings.wav", 144)
	saveTranscript(t, w, done, 144, 412)

	// Bob has two recordings waiting and one that she shared.
	createJob(t, w, "bob", "bob-secret.wav", 60)
	createJob(t, w, "bob", "bob-other.wav", 60)
	shared := createJob(t, w, "bob", "shared.wav", 144)
	saveTranscript(t, w, shared, 144, 412)
	if err := w.store.SetShared(ctx, "bob", shared, true); err != nil {
		t.Fatal(err)
	}

	own := w.get(t, "/")
	if own.Code != http.StatusOK {
		t.Fatalf("the overview answered %d, want 200", own.Code)
	}
	body := own.Body.String()
	for _, want := range []string{
		"meeting.m4a", "lecture.mp4", "interview.wav",
		"queued", "running", "42 min",
		"greetings.wav", "done",
		"queue · 3 jobs", "2 queued · 1 running",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the overview does not hold %q", want)
		}
	}
	if strings.Contains(body, "bob-secret.wav") {
		t.Error("the own view shows the recording of another person")
	}
	// The page fills in every word it shows: the pattern of the upload is
	// the only one that keeps its placeholders.
	main := body[strings.Index(body, "<main"):strings.Index(body, "</main>")]
	if strings.Contains(main, "%d") || strings.Contains(main, "%s") {
		t.Errorf("the own view shows a word that was not filled in: %s", main)
	}

	// The household: every account, with how many recordings it has
	// waiting, and the transcripts that others shared.
	if !strings.Contains(body, "Bob · 2 waiting") {
		t.Error("the overview does not say how many recordings bob has waiting")
	}
	if !strings.Contains(body, "Carol · 0 waiting") {
		t.Error("the overview does not hold an account without a recording")
	}
	if strings.Contains(body, "bob-secret.wav") || strings.Contains(body, "bob-other.wav") {
		t.Error("the overview shows the name of another person's recording")
	}
	if !strings.Contains(body, "shared.wav") {
		t.Error("the overview does not show the transcript bob shared")
	}
	if !strings.Contains(body, `data-owner="bob"`) {
		t.Error("the shared transcript does not show who it belongs to")
	}
}

// The overview lists the twenty most recent transcripts: the newest first and
// the oldest of many left out.
func TestOverviewListsTwenty(t *testing.T) {
	w := newWorld(t, "alice")
	for i := range 21 {
		id := createJob(t, w, "alice", fmt.Sprintf("recording%02d.wav", i), 10)
		saveTranscript(t, w, id, 10, 100)
	}

	body := w.get(t, "/").Body.String()
	if got := strings.Count(body, `data-transcript="`); got != 20 {
		t.Errorf("the overview lists %d transcripts, want 20", got)
	}
	if !strings.Contains(body, "recording20.wav") {
		t.Error("the overview does not show the newest transcript")
	}
	if strings.Contains(body, "recording00.wav") {
		t.Error("the overview shows the oldest of the transcripts")
	}
}

// The queue runs beside the pages: a recording that is uploaded is taken by a
// worker, the engine answers and the transcript lands in the overview.
func TestOverviewWithAWorker(t *testing.T) {
	files := mediatest.Files(t)
	w := newWorld(t, "alice")

	// The workers run as long as the test does.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.queue.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	rec := w.upload(t, files.Tone, "queue", "auto")
	if rec.Code != http.StatusCreated {
		t.Fatalf("the upload answered %d, want 201: %s", rec.Code, rec.Body.String())
	}

	// The worker takes the recording, the engine answers, and the transcript
	// is in the list of the last transcripts.
	deadline := time.Now().Add(30 * time.Second)
	for {
		body := w.get(t, "/").Body.String()
		at := strings.Index(body, `data-transcript="`)
		if at >= 0 && strings.Contains(body[at:], "tone.wav") {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the recording was not transcribed: %s", body)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// The body of every page carries the three sentences the browser writes
// itself.
func TestLayoutCarriesCopy(t *testing.T) {
	w := newWorld(t, "alice")
	rec := w.get(t, "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("the page answered %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, tc := range []struct{ attr, want string }{
		{"data-uploading", "uploading %s · %d %"},
		{"data-lost", "lost the connection to súðr · reconnecting"},
		{"data-unsure", "the model was unsure"},
	} {
		m := regexp.MustCompile(tc.attr + `="([^"]*)"`).FindStringSubmatch(body)
		if m == nil {
			t.Fatalf("the body does not carry %s", tc.attr)
		}
		if m[1] != tc.want {
			t.Errorf("%s is %q, want %q", tc.attr, m[1], tc.want)
		}
	}
}

// The overview draws the words of say and holds no sentence of its own.
func TestOverviewUsesSay(t *testing.T) {
	w := newWorld(t, "alice")
	body := w.get(t, "/").Body.String()
	for _, want := range []string{say.SecDrop, say.SecDropHint, say.SecRecent} {
		if !strings.Contains(body, want) {
			t.Errorf("the overview does not hold %q", want)
		}
	}
}

// The footer says what the engines do.
func TestOverviewShowsTheFoot(t *testing.T) {
	w := newWorld(t, "alice")
	body := w.get(t, "/").Body.String()
	if !strings.Contains(body, "the engine answers · 0 of 2 workers busy") {
		t.Errorf("the footer does not say that the engines answer")
	}
}

// TestPageCarriesNoIDTwice checks that no id of the page is used twice.
//
// A button and a fragment of the page with the same id are a trap for the
// page script: it finds the first one in the document and puts the fragment
// there, so the button loses its text and the fragment appears twice.
func TestPageCarriesNoIDTwice(t *testing.T) {
	w := newWorld(t, "alice")
	id, _ := doneJob(t, w, "alice", "interview.wav", 412)
	for _, path := range []string{"/", "/transcript/" + strconv.FormatInt(id, 10), "/vocabulary", "/profile"} {
		rec := w.get(t, path)
		if rec.Code != 200 {
			t.Fatalf("GET %s: status %d", path, rec.Code)
		}
		seen := map[string]bool{}
		for _, m := range regexp.MustCompile(`\bid="([^"]+)"`).FindAllStringSubmatch(rec.Body.String(), -1) {
			if seen[m[1]] {
				t.Errorf("the page %s carries the id %q twice", path, m[1])
			}
			seen[m[1]] = true
		}
	}
}

// TestOverviewSaysWhenNothingWaits checks that an empty queue and an empty
// list of transcripts say so, instead of showing a table with no rows under
// it. The queue is empty most of the time, so this is the usual page.
func TestOverviewSaysWhenNothingWaits(t *testing.T) {
	w := newWorld(t, "alice")
	rec := w.get(t, "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("the overview answered %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{say.SecQueueEmpty, say.SecRecentEmpty} {
		if !strings.Contains(body, want) {
			t.Errorf("the overview does not say %q", want)
		}
	}

	// A queue that holds something shows the rows, not the empty line.
	createJob(t, w, "alice", "meeting.m4a", 2520)
	rec = w.get(t, "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("the overview answered %d, want 200", rec.Code)
	}
	body = rec.Body.String()
	if strings.Contains(body, say.SecQueueEmpty) {
		t.Errorf("the overview says %q while the queue holds a recording", say.SecQueueEmpty)
	}
	if !strings.Contains(body, "meeting.m4a") {
		t.Error("the overview does not hold the recording of the queue")
	}
}

// The pieces of a page without a queue are the counter and the footer: the
// pages that show no recording do not draw the queue (spec §7).
func TestFragmentsOfAPageWithoutAQueue(t *testing.T) {
	w := newWorld(t, "alice")
	createJob(t, w, "alice", "waiting.wav", 10)
	pieces := w.server.fragments("alice", "other", "")
	for _, name := range []string{"need", "foot"} {
		if _, ok := pieces[name]; !ok {
			t.Errorf("the pieces of the page lack %q", name)
		}
	}
	if _, ok := pieces["queue"]; ok {
		t.Error("the pieces of a page without a queue carry the queue")
	}
}

// A failed recording is red and a stopped one is grey, and the word is
// always there as well (spec §5.1). A state is never a colour alone.
func TestTheStateOfARecordingHasItsColour(t *testing.T) {
	w := newWorld(t, "alice")
	ctx := context.Background()

	failed := createJob(t, w, "alice", "broken.m4a", 10)
	if err := w.store.Fail(ctx, failed, "the engine refused the file"); err != nil {
		t.Fatal(err)
	}
	stopped := createJob(t, w, "alice", "stopped.m4a", 10)
	if _, err := w.store.CancelWaiting(ctx, stopped); err != nil {
		t.Fatal(err)
	}

	rec := w.get(t, "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("the overview answered %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{`class="st bad"`, "failed", `class="st away"`, "canceled"} {
		if !strings.Contains(body, want) {
			t.Errorf("the overview does not show %q", want)
		}
	}

	// The word is there with the colour, never the colour alone.
	if !strings.Contains(body, `class="st bad">failed`) {
		t.Error("the failed recording does not carry its word with its colour")
	}
	if !strings.Contains(body, `class="st away">canceled`) {
		t.Error("the stopped recording does not carry its word with its colour")
	}
}
