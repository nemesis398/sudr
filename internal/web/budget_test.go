// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nemesis398/sudr/internal/store"
	"github.com/nemesis398/sudr/internal/transcript"
)

// The budgets of the service (spec §7). Each one is a test, and each one is
// measured in the process, around ServeHTTP, the way skrá measures its own.
//
// The shapes are the ones of the spec, because a p95 without a shape is not a
// number: a page with ten rows in the queue and twenty transcripts in the
// list, a transcript of a one-hour recording with 9,000 words, a search over
// 128 transcripts, the PDF of the same one-hour transcript and an upload of a
// 500 MB file.

// percentile is the p-th percentile of the measurements: the time that p
// percent of the requests were at or below.
func percentile(d []time.Duration, p int) time.Duration {
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	at := (len(s)*p+99)/100 - 1
	if at < 0 {
		at = 0
	}
	return s[at]
}

// within checks the measurements against a budget of the spec and says what
// was measured.
func within(t *testing.T, what string, d []time.Duration, p int, budget time.Duration) {
	t.Helper()
	got := percentile(d, p)
	t.Logf("%s: p%d = %v over %d requests", what, p, got, len(d))
	if got >= budget {
		t.Errorf("%s: p%d = %v, budget %v", what, p, got, budget)
	}
}

// measureOne runs one request and returns how long the answer took.
//
// The clock is around ServeHTTP and around nothing else, so that the number
// is the server's and not the test's.
func measureOne(t *testing.T, h http.Handler, req *http.Request, want int) time.Duration {
	t.Helper()
	rec := httptest.NewRecorder()
	start := time.Now()
	h.ServeHTTP(rec, req)
	d := time.Since(start)
	if rec.Code != want {
		t.Fatalf("%s %s answered %d, want %d: %s",
			req.Method, req.URL.Path, rec.Code, want, rec.Body.String())
	}
	return d
}

// measure runs the request n times and returns how long each answer took.
func measure(t *testing.T, n int, h http.Handler, req func() *http.Request) []time.Duration {
	t.Helper()
	d := make([]time.Duration, 0, n)
	for range n {
		d = append(d, measureOne(t, h, req(), http.StatusOK))
	}
	return d
}

// engineWord and engineSegment are the parts of the answer of the engine that
// the test writes. The shape is the one of the fixture of the repository.
type engineWord struct {
	Word        string  `json:"word"`
	Start       float64 `json:"start"`
	End         float64 `json:"end"`
	Probability float64 `json:"probability"`
}

type engineSegment struct {
	ID    int          `json:"id"`
	Text  string       `json:"text"`
	Start float64      `json:"start"`
	End   float64      `json:"end"`
	Words []engineWord `json:"words"`
}

// oneHourAnswer is the answer of the engine for a one-hour recording: 900
// segments of ten words, 9,000 words in all. It is the shape the budgets of
// the transcript and of the export are measured on (spec §7).
func oneHourAnswer(t *testing.T) []byte {
	t.Helper()
	segments := make([]engineSegment, 0, 900)
	lines := make([]string, 0, 900)
	for i := range 900 {
		start := float64(i) * 4
		seg := engineSegment{ID: i, Start: start, End: start + 3.5}
		words := make([]engineWord, 0, 10)
		line := make([]string, 0, 10)
		for w := range 10 {
			word := fmt.Sprintf("Wort%d", w)
			words = append(words, engineWord{
				Word:        " " + word,
				Start:       start + float64(w)*0.3,
				End:         start + float64(w)*0.3 + 0.3,
				Probability: 0.98,
			})
			line = append(line, word)
		}
		seg.Words = words
		seg.Text = " " + strings.Join(line, " ")
		segments = append(segments, seg)
		lines = append(lines, seg.Text)
	}
	answer := struct {
		Task     string          `json:"task"`
		Language string          `json:"language"`
		Duration float64         `json:"duration"`
		Text     string          `json:"text"`
		Segments []engineSegment `json:"segments"`
	}{
		Task:     "transcribe",
		Language: "german",
		Duration: 3600,
		Text:     strings.Join(lines, "\n"),
		Segments: segments,
	}
	b, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// oneHourJob puts a recording with a one-hour transcript into the world: it
// is done and its answer lies where the queue writes it.
func oneHourJob(t *testing.T, w *world, owner, name string, answer []byte) int64 {
	t.Helper()
	id := createJob(t, w, owner, name, 3600)
	err := w.store.SaveTranscript(context.Background(), id,
		store.TranscriptRow{Language: "german", Duration: 3600, Words: 9000},
		[]store.Segment{{Start: 0, Text: "Wort0"}}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := transcript.WriteGz(transcript.Path(w.state, owner, id), answer); err != nil {
		t.Fatal(err)
	}
	return id
}

// bigWav is the file of the upload budget: 500 MB of WAV, made once with
// ffmpeg (spec §7).
func bigWav(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not installed, so there is no file to upload")
	}
	path := filepath.Join(t.TempDir(), "big.wav")
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "sine=sample_rate=48000:duration=2700",
		"-ac", "2", "-c:a", "pcm_s16le", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg could not make the file: %v: %s", err, out)
	}
	return path
}

// uploadRequest is the request of an upload: the file of a path in the first
// part of the body, the way the browser sends it.
func uploadRequest(t *testing.T, path string) *http.Request {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if _, err := mw.CreateFormFile("file", filepath.Base(path)); err != nil {
		t.Fatal(err)
	}
	preamble := buf.Len()
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	epilogue := buf.Bytes()[preamble:]
	body := io.MultiReader(bytes.NewReader(buf.Bytes()[:preamble]), f, bytes.NewReader(epilogue))
	req := httptest.NewRequest("POST", "/jobs?mode=queue&language=auto", body)
	req.Host = testHost
	req.Header.Set("X-Sudr-Token", testToken)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.ContentLength = int64(preamble) + info.Size() + int64(len(epilogue))
	return req
}

// overview is the shape the budgets are measured on: the overview with ten
// rows in the queue and twenty transcripts in the list (spec §7).
//
// The transcripts come first, so that the queue of the person never holds
// more than the limit of ten waiting recordings.
func overview(t testing.TB) *world {
	t.Helper()
	w := newWorld(t, "alice")
	for i := range 20 {
		id := createJob(t, w, "alice", fmt.Sprintf("transcript%02d.wav", i), 2520)
		saveTranscript(t, w, id, 2520, 412)
	}
	for i := range 10 {
		createJob(t, w, "alice", fmt.Sprintf("waiting%02d.wav", i), 2520)
	}
	return w
}

// BenchmarkPage draws the overview in the shape of the page budget. It
// weighs what the pool of the page buffers and the reuse of the row reader
// of the store save, against the budget of TestBudgets.
func BenchmarkPage(b *testing.B) {
	w := overview(b)
	h := w.handler(b)
	b.ReportAllocs()
	for b.Loop() {
		req := httptest.NewRequest("GET", "/", nil)
		req.Host = testHost
		req.Header.Set("Accept", "text/html")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("the page answered %d", rec.Code)
		}
	}
}

// TestBudgets holds súðr to the budgets of the spec §7.
func TestBudgets(t *testing.T) {
	t.Run("page", func(t *testing.T) {
		w := overview(t)
		h := w.handler(t)
		d := measure(t, 200, h, func() *http.Request {
			req := httptest.NewRequest("GET", "/", nil)
			req.Host = testHost
			req.Header.Set("Accept", "text/html")
			return req
		})
		within(t, "GET /", d, 95, time.Millisecond)
		within(t, "GET /", d, 99, 5*time.Millisecond)

		// The same page through the session gate, which reads the account
		// on every request.
		if _, err := w.store.MakeAccount(context.Background(), store.Account{Username: "alice", DisplayName: "alice"}); err != nil {
			t.Fatal(err)
		}
		w.server.deps.Sessions = testSessions()
		w.server.gate = w.server.session
		mux := http.NewServeMux()
		w.server.routes(mux)
		gated := Guard(staticFirst(mux), testHost, testOrigin, testToken)
		rec := httptest.NewRecorder()
		testSessions().Issue(rec, "alice", 0)
		session := cookieOf(rec, "sudr")
		d = measure(t, 200, gated, func() *http.Request {
			req := httptest.NewRequest("GET", "/", nil)
			req.Host = testHost
			req.Header.Set("Accept", "text/html")
			req.AddCookie(session)
			return req
		})
		within(t, "GET / with a session", d, 95, time.Millisecond)
		within(t, "GET / with a session", d, 99, 5*time.Millisecond)
	})

	t.Run("action", func(t *testing.T) {
		w := newWorld(t, "alice")
		id := createJob(t, w, "alice", "waiting.wav", 60)
		h := w.handler(t)
		var d []time.Duration
		for range 50 {
			for _, act := range []string{"pause", "resume"} {
				d = append(d, measureOne(t, h, actionRequest(id, act), http.StatusOK))
			}
		}
		within(t, "a pause and a resume", d, 95, time.Millisecond)
		within(t, "a pause and a resume", d, 99, 5*time.Millisecond)
	})

	t.Run("transcript", func(t *testing.T) {
		w := newWorld(t, "alice")
		id := oneHourJob(t, w, "alice", "one-hour.wav", oneHourAnswer(t))
		h := w.handler(t)
		page := measure(t, 200, h, func() *http.Request {
			req := httptest.NewRequest("GET", "/transcript/"+strconv.FormatInt(id, 10), nil)
			req.Host = testHost
			req.Header.Set("Accept", "text/html")
			return req
		})
		within(t, "GET /transcript/"+strconv.FormatInt(id, 10), page, 95, time.Millisecond)
		within(t, "GET /transcript/"+strconv.FormatInt(id, 10), page, 99, 5*time.Millisecond)

		// The browser takes the answer as it is stored, compressed, and draws
		// the words itself (spec §4.6).
		data := measure(t, 200, h, func() *http.Request {
			req := httptest.NewRequest("GET", "/transcript/"+strconv.FormatInt(id, 10)+"/data", nil)
			req.Host = testHost
			req.Header.Set("Accept-Encoding", "gzip")
			return req
		})
		within(t, "GET /transcript/"+strconv.FormatInt(id, 10)+"/data", data, 95, time.Millisecond)
		within(t, "GET /transcript/"+strconv.FormatInt(id, 10)+"/data", data, 99, 5*time.Millisecond)
	})

	t.Run("search", func(t *testing.T) {
		w := newWorld(t, "alice")
		// The shape of the spec: a term that is found in 128 transcripts.
		for i := range 128 {
			id := createJob(t, w, "alice", fmt.Sprintf("talk%03d.wav", i), 2520)
			saveTranscript(t, w, id, 2520, 412,
				store.Segment{Start: 0, Text: "Die Vergangenheit ist lang"})
		}
		h := w.handler(t)
		d := measure(t, 200, h, func() *http.Request {
			req := httptest.NewRequest("GET", "/transcripts?q=Vergangenheit", nil)
			req.Host = testHost
			req.Header.Set("Accept", "text/html")
			return req
		})
		within(t, "GET /transcripts?q=Vergangenheit", d, 95, 5*time.Millisecond)
		within(t, "GET /transcripts?q=Vergangenheit", d, 99, 20*time.Millisecond)
	})

	t.Run("export", func(t *testing.T) {
		w := newWorld(t, "alice")
		id := oneHourJob(t, w, "alice", "one-hour.wav", oneHourAnswer(t))
		h := w.handler(t)
		d := measure(t, 50, h, func() *http.Request {
			req := httptest.NewRequest("GET", "/transcript/"+strconv.FormatInt(id, 10)+"/export/pdf", nil)
			req.Host = testHost
			return req
		})
		within(t, "GET /transcript/"+strconv.FormatInt(id, 10)+"/export/pdf", d, 95, 50*time.Millisecond)
		within(t, "GET /transcript/"+strconv.FormatInt(id, 10)+"/export/pdf", d, 99, 200*time.Millisecond)
	})

	t.Run("upload", func(t *testing.T) {
		w := newWorld(t, "alice")
		file := bigWav(t)
		h := w.handler(t)
		var d []time.Duration
		for range 5 {
			d = append(d, measureOne(t, h, uploadRequest(t, file), http.StatusCreated))
		}
		within(t, "POST /jobs", d, 95, 2*time.Second)
	})

	t.Run("weight", func(t *testing.T) {
		w := overview(t)
		h := w.handler(t)
		total := 0
		for _, p := range []string{"/", "/static/sudr.css", "/static/sudr.mjs", "/static/script.mjs"} {
			req := httptest.NewRequest("GET", p, nil)
			req.Host = testHost
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s answered %d", p, rec.Code)
			}
			total += rec.Body.Len()
		}
		t.Logf("page, style and script = %d bytes", total)
		if total >= 200*1024 {
			t.Errorf("the page, the style and the script are %d bytes, budget 200 KB", total)
		}
	})
}

// actionRequest is the request of one of the things a row of the queue
// offers.
func actionRequest(id int64, act string) *http.Request {
	req := httptest.NewRequest("POST", "/jobs/"+strconv.FormatInt(id, 10)+"/"+act, nil)
	req.Host = testHost
	req.Header.Set("X-Sudr-Token", testToken)
	return req
}

// retained is the heap memory the process holds from the system, whether it
// is in use or not: what shows as resident.
func retained() int64 {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return int64(ms.HeapSys - ms.HeapReleased)
}

// TestTheIdleMemory holds the idle service to the memory budget of the spec
// §7.
//
// The service has worked before the measurement, so that the caches are warm
// and the number is of a service that has been used. The memory goes back to
// the system before the measurement, so that the number is what the service
// holds and not what it needed at its busiest.
func TestTheIdleMemory(t *testing.T) {
	w := newWorld(t, "alice")

	// The shape of the spec: the overview with ten rows in the queue and
	// twenty transcripts in the list, and a transcript of an hour.
	for i := range 20 {
		id := createJob(t, w, "alice", fmt.Sprintf("transcript%02d.wav", i), 2520)
		saveTranscript(t, w, id, 2520, 412)
	}
	id := oneHourJob(t, w, "alice", "one-hour.wav", oneHourAnswer(t))
	for i := range 10 {
		createJob(t, w, "alice", fmt.Sprintf("waiting%02d.wav", i), 2520)
	}
	h := w.handler(t)

	// The pages of the spec are served once: the overview, a transcript of
	// an hour and a search.
	for _, p := range []string{
		"/",
		"/transcript/" + strconv.FormatInt(id, 10),
		"/transcripts?q=Vergangenheit",
	} {
		req := httptest.NewRequest("GET", p, nil)
		req.Host = testHost
		req.Header.Set("Accept", "text/html")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s answered %d", p, rec.Code)
		}
	}

	debug.FreeOSMemory()
	kept := retained()
	t.Logf("the idle service holds %d MB", kept>>20)
	if kept >= 100<<20 {
		t.Errorf("the idle service holds %d MB, budget 100 MB", kept>>20)
	}
}
