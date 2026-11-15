// SPDX-License-Identifier: AGPL-3.0-or-later

package whisper

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nemesis398/sudr/internal/whisper/fakeengine"
)

// theFile writes a file of n bytes and gives its path back.
func theFile(t *testing.T, name string, n int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, bytes.Repeat([]byte("a"), n), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The request carries the fields of spec §6 and nothing else.
func TestFieldsWithoutPrompt(t *testing.T) {
	engine := fakeengine.New(fakeengine.Options{Answer: []byte("{}")})
	server := httptest.NewServer(engine)
	defer server.Close()

	path := theFile(t, "audio.flac", 1_000_000)
	client := New(server.URL, server.Client())
	if _, err := client.Transcribe(context.Background(), Request{FLAC: path, Language: "de"}); err != nil {
		t.Fatalf("Transcribe: %v", err)
	}

	got := engine.Last()
	want := map[string]string{
		"response_format": "verbose_json",
		"language":        "de",
		"temperature":     "0.0",
		"file":            "audio.flac",
	}
	if !reflect.DeepEqual(got.Fields, want) {
		t.Errorf("fields = %v, want %v", got.Fields, want)
	}
	for _, name := range []string{"prompt", "carry_initial_prompt", "max_context"} {
		if _, ok := got.Fields[name]; ok {
			t.Errorf("the field %q is there, want it absent", name)
		}
	}
	if got.FileBytes != 1_000_000 {
		t.Errorf("file bytes = %d, want 1000000", got.FileBytes)
	}
}

// A vocabulary adds the three fields of spec §6 and takes nothing away.
func TestFieldsWithPrompt(t *testing.T) {
	engine := fakeengine.New(fakeengine.Options{Answer: []byte("{}")})
	server := httptest.NewServer(engine)
	defer server.Close()

	path := theFile(t, "audio.flac", 1_000_000)
	client := New(server.URL, server.Client())
	request := Request{FLAC: path, Language: "de", Prompt: "CLAUDE.md, Huginn"}
	if _, err := client.Transcribe(context.Background(), request); err != nil {
		t.Fatalf("Transcribe: %v", err)
	}

	got := engine.Last()
	want := map[string]string{
		"response_format":      "verbose_json",
		"language":             "de",
		"temperature":          "0.0",
		"prompt":               "CLAUDE.md, Huginn",
		"carry_initial_prompt": "true",
		"max_context":          strconv.Itoa(MaxContext),
		"file":                 "audio.flac",
	}
	if !reflect.DeepEqual(got.Fields, want) {
		t.Errorf("fields = %v, want %v", got.Fields, want)
	}
}

// The request declares its length, and the length is the length of the body:
// more than the file, because the multipart framing is in there as well. The
// fake refuses a body whose length is not the one the request declared, so
// the call above proves that the two are the same number.
func TestContentLength(t *testing.T) {
	engine := fakeengine.New(fakeengine.Options{Answer: []byte("{}")})
	server := httptest.NewServer(engine)
	defer server.Close()

	path := theFile(t, "audio.flac", 1_000_000)
	client := New(server.URL, server.Client())
	if _, err := client.Transcribe(context.Background(), Request{FLAC: path, Language: "de"}); err != nil {
		t.Fatalf("Transcribe: %v", err)
	}

	got := engine.Last()
	if got.ContentLength <= got.FileBytes {
		t.Errorf("content length = %d, want more than the file's %d bytes", got.ContentLength, got.FileBytes)
	}
}

// The answer of the engine comes back as it came.
func TestAnswer(t *testing.T) {
	fixture := []byte(`{"task":"transcribe","language":"german","duration":3730,"text":"Hallo Welt"}`)
	engine := fakeengine.New(fakeengine.Options{Answer: fixture})
	server := httptest.NewServer(engine)
	defer server.Close()

	path := theFile(t, "audio.flac", 1000)
	client := New(server.URL, server.Client())
	answer, err := client.Transcribe(context.Background(), Request{FLAC: path, Language: "de"})
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	if !bytes.Equal(answer, fixture) {
		t.Errorf("answer = %q, want %q", answer, fixture)
	}
}

// A message that is cut for being too long keeps its signs whole: the cut
// is at the boundary of a sign, so that the message stays a text.
func TestEngineErrorCutKeepsTheSignWhole(t *testing.T) {
	// The 200th byte of the body is the second byte of a sign.
	body := "x" + strings.Repeat("ä", 300)
	engine := fakeengine.New(fakeengine.Options{Status: 400, Body: body})
	server := httptest.NewServer(engine)
	defer server.Close()

	path := theFile(t, "audio.flac", 1000)
	client := New(server.URL, server.Client())
	_, err := client.Transcribe(context.Background(), Request{FLAC: path, Language: "de"})
	var engineErr *EngineError
	if !errors.As(err, &engineErr) {
		t.Fatalf("error = %v, want an EngineError", err)
	}
	if !utf8.ValidString(engineErr.Message) {
		t.Errorf("the message is not a text: %q", engineErr.Message)
	}
	if want := "x" + strings.Repeat("ä", 99); engineErr.Message != want {
		t.Errorf("message = %q, want %q", engineErr.Message, want)
	}
}

// An answer that is not a transcript is an error with the status of the
// answer and the message of the engine.
func TestEngineError(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		message string
	}{
		{"json", 500, `{"error":"failed to process audio"}`, "failed to process audio"},
		{"plain", 400, "Invalid request", "Invalid request"},
		{"long", 400, strings.Repeat("x", 1000), strings.Repeat("x", 200)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			engine := fakeengine.New(fakeengine.Options{Status: c.status, Body: c.body})
			server := httptest.NewServer(engine)
			defer server.Close()

			path := theFile(t, "audio.flac", 1000)
			client := New(server.URL, server.Client())
			_, err := client.Transcribe(context.Background(), Request{FLAC: path, Language: "de"})
			var engineErr *EngineError
			if !errors.As(err, &engineErr) {
				t.Fatalf("error = %v, want an EngineError", err)
			}
			if engineErr.Status != c.status {
				t.Errorf("status = %d, want %d", engineErr.Status, c.status)
			}
			if engineErr.Message != c.message {
				t.Errorf("message = %q, want %q", engineErr.Message, c.message)
			}
		})
	}
}

// A closed port refuses the connection: nothing was sent, and the engine
// never saw a recording.
func TestRefused(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()

	path := theFile(t, "audio.flac", 1000)
	client := New("http://"+address, nil)
	_, err = client.Transcribe(context.Background(), Request{FLAC: path, Language: "de"})
	if !errors.Is(err, ErrRefused) {
		t.Errorf("error = %v, want ErrRefused", err)
	}
}

// A connection that closes after the request went out is a dropped one.
func TestDropped(t *testing.T) {
	engine := fakeengine.New(fakeengine.Options{Drop: true})
	server := httptest.NewServer(engine)
	defer server.Close()

	path := theFile(t, "audio.flac", 1000)
	client := New(server.URL, server.Client())
	_, err := client.Transcribe(context.Background(), Request{FLAC: path, Language: "de"})
	if !errors.Is(err, ErrDropped) {
		t.Errorf("error = %v, want ErrDropped", err)
	}
}

// Cancelling the request ends it at once, and the engine sees the
// connection go.
func TestCancelClosesConnection(t *testing.T) {
	engine := fakeengine.New(fakeengine.Options{Answer: []byte("{}"), Hold: true})
	server := httptest.NewServer(engine)
	defer server.Close()

	path := theFile(t, "audio.flac", 1000)
	client := New(server.URL, server.Client())

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := client.Transcribe(ctx, Request{FLAC: path, Language: "de"})
		done <- err
	}()

	time.Sleep(100 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Transcribe did not come back within a second")
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if engine.Last().Closed {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("the engine did not see the connection close within a second")
}

// The close of a request belongs to that request: a request that comes after
// it was never closed itself, even when the first one ended late.
func TestCloseBelongsToItsRequest(t *testing.T) {
	engine := fakeengine.New(fakeengine.Options{Answer: []byte("{}"), Delay: 50 * time.Millisecond})
	server := httptest.NewServer(engine)
	defer server.Close()

	path := theFile(t, "audio.flac", 1000)
	client := New(server.URL, server.Client())

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := client.Transcribe(ctx, Request{FLAC: path, Language: "de"})
		done <- err
	}()
	time.Sleep(10 * time.Millisecond)
	cancel()
	<-done

	// The next request goes through and is never closed.
	if _, err := client.Transcribe(context.Background(), Request{FLAC: path, Language: "de"}); err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	if engine.Last().Closed {
		t.Error("the engine saw a close in a request that was never closed")
	}
}

// An answer that is bigger than the client reads is refused.
func TestAnswerTooLarge(t *testing.T) {
	old := MaxAnswer
	MaxAnswer = 1 << 10
	defer func() { MaxAnswer = old }()

	engine := fakeengine.New(fakeengine.Options{Answer: make([]byte, 2<<10)})
	server := httptest.NewServer(engine)
	defer server.Close()

	path := theFile(t, "audio.flac", 1000)
	client := New(server.URL, server.Client())
	_, err := client.Transcribe(context.Background(), Request{FLAC: path, Language: "de"})
	var engineErr *EngineError
	if !errors.As(err, &engineErr) {
		t.Fatalf("error = %v, want an EngineError", err)
	}
	if engineErr.Message != "the answer was too large" {
		t.Errorf("message = %q, want %q", engineErr.Message, "the answer was too large")
	}
}
