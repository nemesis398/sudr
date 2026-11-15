// SPDX-License-Identifier: AGPL-3.0-or-later

// Package whisper talks to a whisper-server instance (spec §6).
//
// súðr is a client of the engine and not a fork of it: the engine takes a
// file and gives a transcript, and everything around it, the queue, the
// stores, the retries, is súðr's own business.
//
// The request is built as a multipart body of the fields the engine expects
// and the file itself. The file is on disk and its size is known, so the
// length of the body is computed and set by hand: Go's client cannot set a
// length for a streamed body, and the engine wants one.
package whisper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxContext is the context the engine gets with a vocabulary: how much of
// the prompt it keeps while it transcribes.
const MaxContext = 64

// MaxAnswer caps what the client reads of an answer. An hour of German is
// about a hundred kilobytes of text, so 128 MiB is far above anything real
// and still small enough to keep out of memory what a broken engine would
// send. A variable, so that a test can lower it.
var MaxAnswer int64 = 128 << 20

// ErrRefused says the connection was refused: nothing was sent and the
// engine never saw the recording.
var ErrRefused = errors.New("the engine refused the connection")

// ErrDropped says the connection closed after the request went out and
// before an answer came: the engine may have died on the recording.
var ErrDropped = errors.New("the connection to the engine broke")

// Request is what to ask the engine for.
type Request struct {
	// FLAC is the path of the file to transcribe.
	FLAC string
	// Language is what the engine should hear: "auto", "de" or "en".
	Language string
	// Prompt is the vocabulary. Empty means there is none, and then the
	// fields that belong to a vocabulary are left away.
	Prompt string
}

// EngineError is an answer of the engine that is not a transcript.
type EngineError struct {
	// Status is the status the engine answered with.
	Status int
	// Message is what the engine said about it.
	Message string
}

// Error makes the error readable.
func (e *EngineError) Error() string {
	return fmt.Sprintf("the engine answered %d: %s", e.Status, e.Message)
}

// Client talks to one whisper-server instance.
type Client struct {
	base string
	hc   *http.Client
}

// New returns a client for the instance at base, which is like
// "http://127.0.0.1:8081". The client asks it for "/inference".
//
// hc may be nil, and then the client has no timeout of its own: the request
// lives as long as its job, and closing the job is how a request ends.
func New(base string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{}
	}
	return &Client{base: strings.TrimSuffix(base, "/"), hc: hc}
}

// Transcribe sends the file of r to the engine and gives the answer as it
// came. The answer is the transcript, the bytes of it, and the caller reads
// them (spec §6).
//
// An answer that is not a transcript is an *EngineError. A connection that
// was refused is an ErrRefused, a connection that broke is an ErrDropped,
// and a context that ended is its own error, so that the caller can tell a
// cancelled job from a broken engine.
func (c *Client) Transcribe(ctx context.Context, r Request) ([]byte, error) {
	file, err := os.Open(r.FLAC)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", r.FLAC, err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", r.FLAC, err)
	}

	preamble, epilogue, contentType, err := parts(r)
	if err != nil {
		return nil, err
	}
	body := io.MultiReader(bytes.NewReader(preamble), file, bytes.NewReader(epilogue))
	length := int64(len(preamble)) + info.Size() + int64(len(epilogue))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/inference", body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	// The length is set by hand: the body is a reader of three parts, and
	// the client would not know its length.
	req.ContentLength = length

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, transportError(ctx, err)
	}
	defer resp.Body.Close()

	// One byte more than the cap, so that an answer that is too big is told
	// apart from one that is exactly as big.
	answer, err := io.ReadAll(io.LimitReader(resp.Body, MaxAnswer+1))
	if err != nil {
		return nil, transportError(ctx, err)
	}
	if int64(len(answer)) > MaxAnswer {
		return nil, &EngineError{Status: resp.StatusCode, Message: "the answer was too large"}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &EngineError{Status: resp.StatusCode, Message: message(answer)}
	}
	return answer, nil
}

// parts writes the fields of the request and the header of the file part
// into a buffer and gives the two halves of the body back: everything before
// the file, and the closing boundary after it. The file part goes last, so
// that the file can be streamed straight from the disk into the body.
//
// The error cannot happen here: the buffer never fails to write. It is kept
// all the same, because the writer of multipart.Writer can fail, and this is
// the place that would learn of it.
func parts(r Request) (preamble, epilogue []byte, contentType string, err error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	// field is one field of the request: its name and its value.
	type field struct{ name, value string }
	// The fields of the request, in the order they go out.
	fields := []field{
		{"response_format", "verbose_json"},
		{"language", r.Language},
		{"temperature", "0.0"},
	}
	// The three fields of a vocabulary go only with a vocabulary: without
	// one the engine has nothing to keep and nothing to carry on.
	if r.Prompt != "" {
		fields = append(fields,
			field{"prompt", r.Prompt},
			field{"carry_initial_prompt", "true"},
			field{"max_context", strconv.Itoa(MaxContext)},
		)
	}
	for _, f := range fields {
		if err := w.WriteField(f.name, f.value); err != nil {
			return nil, nil, "", err
		}
	}
	if _, err := w.CreateFormFile("file", filepath.Base(r.FLAC)); err != nil {
		return nil, nil, "", err
	}
	// Everything written so far is the preamble. Close writes the closing
	// boundary, which is the epilogue.
	before := buf.Len()
	if err := w.Close(); err != nil {
		return nil, nil, "", err
	}
	return buf.Bytes()[:before], buf.Bytes()[before:], w.FormDataContentType(), nil
}

// transportError says what kind of break it was: a connection that was
// refused before anything was sent, a connection that broke while the
// request was on its way, or a context that ended.
func transportError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return fmt.Errorf("%w: %v", ErrRefused, err)
	}
	return fmt.Errorf("%w: %v", ErrDropped, err)
}

// message is what the engine said about an answer that is not a transcript:
// the "error" field of a JSON answer, or the first 200 bytes of the answer.
func message(answer []byte) string {
	var failure struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(answer, &failure); err == nil && failure.Error != "" {
		return failure.Error
	}
	if len(answer) > 200 {
		return string(cut(answer, 200))
	}
	return string(answer)
}

// cut gives the first n bytes of b. The cut is at a byte boundary, and if
// it lands in the middle of a rune, that rune is left out, so that the
// message stays a text and does not end in a broken sign.
func cut(b []byte, n int) []byte {
	if n >= len(b) {
		return b
	}
	out := b[:n]
	if utf8.RuneStart(b[n]) {
		return out
	}
	// The cut landed inside a rune: back off to the byte the rune began at.
	for i := len(out) - 1; i >= 0; i-- {
		if utf8.RuneStart(out[i]) {
			return out[:i]
		}
	}
	return out[:0]
}
