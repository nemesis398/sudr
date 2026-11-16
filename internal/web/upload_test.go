// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nemesis398/sudr/internal/media/mediatest"
	"github.com/nemesis398/sudr/internal/say"
	"github.com/nemesis398/sudr/internal/store"
)

// upload sends a file to the upload route. The name the file has on the disk
// is the name it is sent under.
func (w *world) upload(t *testing.T, path, mode, language string) *httptest.ResponseRecorder {
	t.Helper()
	body, contentType := multipartFile(t, path)
	return w.uploadBody(t, body, contentType, mode, language)
}

// uploadBody sends a body to the upload route.
func (w *world) uploadBody(t *testing.T, body io.Reader, contentType, mode, language string) *httptest.ResponseRecorder {
	t.Helper()
	return w.uploadBodyCtx(t, context.Background(), body, contentType, mode, language)
}

// uploadBodyCtx sends a body to the upload route with a context of its own:
// the request ends when the context ends.
func (w *world) uploadBodyCtx(t *testing.T, ctx context.Context, body io.Reader, contentType, mode, language string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/jobs?mode="+mode+"&language="+language, body).WithContext(ctx)
	req.Host = testHost
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("X-Sudr-Token", testToken)
	rec := httptest.NewRecorder()
	w.handler(t).ServeHTTP(rec, req)
	return rec
}

// multipartFile builds the body of an upload that carries one file.
func multipartFile(t *testing.T, path string) (io.Reader, string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("file", filepath.Base(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, w.FormDataContentType()
}

// unreadable is a body that fails the test when it is read: the upload has
// to be refused before any of it arrives.
type unreadable struct{ t *testing.T }

func (u unreadable) Read(p []byte) (int, error) {
	u.t.Error("the body was read")
	return 0, errors.New("the body must not be read")
}

// broken is a body that breaks off in the middle of the file.
type broken struct {
	head []byte
	pos  int
}

func (b *broken) Read(p []byte) (int, error) {
	if b.pos >= len(b.head) {
		return 0, errors.New("the connection broke off")
	}
	n := copy(p, b.head[b.pos:])
	b.pos += n
	return n, nil
}

// brokenFile builds a body that carries the first half of a file and then
// breaks off.
func brokenFile(t *testing.T, path string) (io.Reader, string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	if _, err := w.CreateFormFile("file", filepath.Base(path)); err != nil {
		t.Fatal(err)
	}
	head := append([]byte(buf.String()), data[:len(data)/2]...)
	return &broken{head: head}, w.FormDataContentType()
}

// nothingLeft says that no file was left behind and that the queue holds
// as many recordings as it held before the upload.
func nothingLeft(t *testing.T, w *world, waiting int) {
	t.Helper()
	dir := filepath.Join(w.state, "uploads", w.person)
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("%d files are left under uploads/%s", len(entries), w.person)
	}
	queue, err := w.store.Queue(context.Background(), w.person)
	if err != nil {
		t.Fatal(err)
	}
	if len(queue) != waiting {
		t.Errorf("the queue holds %d recordings, want %d", len(queue), waiting)
	}
}

// The upload answers with 201 and puts the recording into the queue of the
// person.
func TestUploadQueues(t *testing.T) {
	files := mediatest.Files(t)
	w := newWorld(t, "alice")
	ctx := context.Background()
	createJob(t, w, "alice", "first.wav", 10)

	rec := w.upload(t, files.Tone, "queue", "auto")
	if rec.Code != http.StatusCreated {
		t.Fatalf("the upload answered %d, want 201: %s", rec.Code, rec.Body.String())
	}

	queue, err := w.store.Queue(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(queue) != 2 {
		t.Fatalf("the queue holds %d recordings, want 2", len(queue))
	}
	last := queue[len(queue)-1]
	if last.Name != "tone.wav" {
		t.Errorf("the last recording is %q, want tone.wav", last.Name)
	}
	if last.AudioSeconds < 1.8 || last.AudioSeconds > 2.2 {
		t.Errorf("the recording is %v seconds long, want about 2", last.AudioSeconds)
	}

	// The file is under uploads/<person>/ and only the person may read it.
	dir := filepath.Join(w.state, "uploads", "alice")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("the upload directory holds %d files, want 1", len(entries))
	}
	info, err := entries[0].Info()
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("the file has the mode %o, want 600", mode)
	}

	// "transcribe now" puts the recording at the front.
	rec = w.upload(t, files.Tone, "now", "auto")
	if rec.Code != http.StatusCreated {
		t.Fatalf("the upload answered %d, want 201: %s", rec.Code, rec.Body.String())
	}
	queue, err = w.store.Queue(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if queue[0].Name != "tone.wav" {
		t.Errorf("the first recording is %q, want tone.wav", queue[0].Name)
	}
}

// Every refusal leaves nothing behind and says what happened.
func TestUploadRefuses(t *testing.T) {
	files := mediatest.Files(t)

	t.Run("a language that is not one", func(t *testing.T) {
		w := newWorld(t, "alice")
		rec := w.upload(t, files.Tone, "queue", "fr")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("the upload answered %d, want 400", rec.Code)
		}
		nothingLeft(t, w, 0)
	})

	t.Run("a mode that is not one", func(t *testing.T) {
		w := newWorld(t, "alice")
		rec := w.upload(t, files.Tone, "x", "auto")
		if rec.Code != http.StatusBadRequest {
			t.Errorf("the upload answered %d, want 400", rec.Code)
		}
		nothingLeft(t, w, 0)
	})

	t.Run("ten recordings waiting", func(t *testing.T) {
		w := newWorld(t, "alice")
		for range store.MaxWaiting {
			createJob(t, w, "alice", "waiting.wav", 10)
		}
		rec := w.uploadBody(t, unreadable{t}, "multipart/form-data; boundary=x", "queue", "auto")
		if rec.Code != http.StatusConflict {
			t.Errorf("the upload answered %d, want 409", rec.Code)
		}
		want := "you have 10 recordings waiting · the limit is 10"
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Errorf("the body is %q, want %q", got, want)
		}
		nothingLeft(t, w, store.MaxWaiting)
	})

	t.Run("a file that is not media", func(t *testing.T) {
		w := newWorld(t, "alice")
		rec := w.upload(t, files.Fake, "queue", "auto")
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("the upload answered %d, want 422", rec.Code)
		}
		want := "that is not an audio or a video file"
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Errorf("the body is %q, want %q", got, want)
		}
		nothingLeft(t, w, 0)
	})

	t.Run("a file without sound", func(t *testing.T) {
		w := newWorld(t, "alice")
		rec := w.upload(t, files.Silent, "queue", "auto")
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("the upload answered %d, want 422", rec.Code)
		}
		want := "that file has no sound"
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Errorf("the body is %q, want %q", got, want)
		}
		nothingLeft(t, w, 0)
	})

	t.Run("a recording that is too long", func(t *testing.T) {
		limits := testLimits()
		limits.MaxSeconds = 1
		w := newWorldWith(t, "alice", limits)
		rec := w.upload(t, files.Tone, "queue", "auto")
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("the upload answered %d, want 422", rec.Code)
		}
		if got := rec.Body.String(); !strings.HasPrefix(got, "that recording is") {
			t.Errorf("the body is %q, want it to start with %q", got, "that recording is")
		}
		nothingLeft(t, w, 0)
	})

	t.Run("a file that is too big", func(t *testing.T) {
		limits := testLimits()
		limits.MaxBytes = 1 << 20
		w := newWorldWith(t, "alice", limits)
		big := filepath.Join(t.TempDir(), "big.bin")
		if err := os.WriteFile(big, make([]byte, 2<<20), 0o600); err != nil {
			t.Fatal(err)
		}
		rec := w.upload(t, big, "queue", "auto")
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("the upload answered %d, want 413", rec.Code)
		}
		if got := rec.Body.String(); !strings.HasPrefix(got, "that file is 2 MB") {
			t.Errorf("the body is %q, want it to start with %q", got, "that file is 2 MB")
		}
		nothingLeft(t, w, 0)
	})

	t.Run("a disk that is nearly full", func(t *testing.T) {
		limits := testLimits()
		limits.Free = func(string) (int64, error) { return 4 << 30, nil }
		w := newWorldWith(t, "alice", limits)
		rec := w.upload(t, files.Tone, "queue", "auto")
		if rec.Code != http.StatusInsufficientStorage {
			t.Errorf("the upload answered %d, want 507", rec.Code)
		}
		want := "the server is nearly full · try again when the queue is shorter"
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Errorf("the body is %q, want %q", got, want)
		}
		nothingLeft(t, w, 0)
	})

	// A host without ffprobe is not the file's fault, and a probe that ran
	// out of time is not either: both have their own sentences.
	t.Run("a host without ffprobe", func(t *testing.T) {
		w := newWorld(t, "alice")
		t.Setenv("PATH", "")
		rec := w.upload(t, files.Tone, "queue", "auto")
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("the upload answered %d, want 500: %s", rec.Code, rec.Body.String())
		}
		want := "ffprobe is not installed"
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Errorf("the body is %q, want %q", got, want)
		}
		nothingLeft(t, w, 0)
	})

	t.Run("a probe that did not finish", func(t *testing.T) {
		w := newWorld(t, "alice")
		// A ffprobe that never answers. The sleep is found before the path
		// of the test is emptied.
		sleep, err := exec.LookPath("sleep")
		if err != nil {
			t.Fatal(err)
		}
		bin := t.TempDir()
		script := filepath.Join(bin, "ffprobe")
		if err := os.WriteFile(script, []byte("#!/bin/sh\nexec "+sleep+" 30\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)

		// The request ends before the probe does.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		body, contentType := multipartFile(t, files.Tone)
		rec := w.uploadBodyCtx(t, ctx, body, contentType, "queue", "auto")
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("the upload answered %d, want 500: %s", rec.Code, rec.Body.String())
		}
		want := "ffprobe did not finish"
		if got := strings.TrimSpace(rec.Body.String()); got != want {
			t.Errorf("the body is %q, want %q", got, want)
		}
		nothingLeft(t, w, 0)
	})
}

// An upload that breaks off leaves no file and no job behind.
func TestUploadCutShort(t *testing.T) {
	files := mediatest.Files(t)
	w := newWorld(t, "alice")

	body, contentType := brokenFile(t, files.Tone)
	rec := w.uploadBody(t, body, contentType, "queue", "auto")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("the upload answered %d, want 400: %s", rec.Code, rec.Body.String())
	}
	want := "the upload was cut short · try again"
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Errorf("the body is %q, want %q", got, want)
	}
	nothingLeft(t, w, 0)
}

// A server without a store answers with a sentence instead of falling over.
func TestUploadWithoutTheStore(t *testing.T) {
	h := serverWithoutDeps(t)
	req := httptest.NewRequest("POST", "/jobs?mode=queue&language=auto", strings.NewReader(""))
	req.Host = testHost
	req.Header.Set("X-Sudr-Token", testToken)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("the upload answered %d, want 500", rec.Code)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != say.ErrQueueUnreadable {
		t.Errorf("the body is %q, want %q", got, say.ErrQueueUnreadable)
	}
}
