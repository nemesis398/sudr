// SPDX-License-Identifier: AGPL-3.0-or-later

// Package fakeengine is a whisper-server that answers as it is told to. It
// stands in for the real engine in the tests and in the development, so that
// neither needs a GPU to work.
//
// It is an http.Handler for POST /inference, the endpoint the client of the
// package whisper talks to.
package fakeengine

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// Options says what the fake does with a request.
type Options struct {
	// Answer is the body of a 200 answer.
	Answer []byte
	// Delay is the wait before the answer.
	Delay time.Duration
	// Status is the status of the answer. Zero is 200.
	Status int
	// Body is the body of the answer. Empty means Answer.
	Body string
	// Hold makes the fake read the request and never answer it.
	Hold bool
	// Drop makes the fake read the request and close the connection without
	// an answer, the way an engine that dies mid-request does.
	Drop bool
}

// Received is what the fake saw of the last request.
type Received struct {
	// Fields are the fields of the request. The file part is in there under
	// its name, with its file name as the value.
	Fields map[string]string
	// FileBytes are the bytes of the file part.
	FileBytes int64
	// ContentLength is the length the request declared.
	ContentLength int64
	// Closed says the client closed the connection before the answer came.
	Closed bool
}

// Engine is the fake engine.
type Engine struct {
	opt Options

	mu sync.Mutex
	// last is the state of the request that came last. Every request has a
	// state of its own, so that a request that ends late writes into its
	// own state and not into the state of a newer one.
	last     *Received
	requests int
}

// New returns an engine that answers as o says.
func New(o Options) *Engine {
	return &Engine{opt: o}
}

// Last gives what the fake saw of the last request.
func (e *Engine) Last() Received {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.last == nil {
		return Received{Fields: map[string]string{}}
	}
	seen := *e.last
	seen.Fields = make(map[string]string, len(e.last.Fields))
	for name, value := range e.last.Fields {
		seen.Fields[name] = value
	}
	return seen
}

// Requests gives how many requests the fake got.
func (e *Engine) Requests() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.requests
}

// ServeHTTP reads the request and answers it as the options say.
func (e *Engine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	e.requests++
	// The state of this request. It is the state of the last request from
	// here on, and it belongs to this request alone: a request that ends
	// late cannot write into the state of a newer one.
	state := &Received{Fields: map[string]string{}}
	e.last = state
	e.mu.Unlock()

	// The request context ends when the client closes the connection, and
	// that is how the fake learns that the client is gone. It ends when the
	// handler returns as well, so the flag only counts a close that came
	// before the answer.
	var answered atomic.Bool
	go func() {
		<-r.Context().Done()
		if answered.Load() {
			return
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		state.Closed = true
	}()

	// fail answers with an error. An error is an answer, so the end of the
	// request context is not read as the client giving up.
	fail := func(message string, status int) {
		answered.Store(true)
		http.Error(w, message, status)
	}

	if r.URL.Path != "/inference" {
		fail("no such path", http.StatusNotFound)
		return
	}
	if r.Method != http.MethodPost {
		fail("method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// The whole body is read into memory, so that the fake can count the
	// bytes that arrived and compare them with the length the request
	// declared. A client that lies about the length gets no answer.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		fail("the body did not arrive", http.StatusBadRequest)
		return
	}
	fields, fileBytes, err := parse(body, r.Header.Get("Content-Type"))
	if err != nil {
		fail(err.Error(), http.StatusBadRequest)
		return
	}
	e.mu.Lock()
	state.Fields = fields
	state.FileBytes = fileBytes
	state.ContentLength = r.ContentLength
	e.mu.Unlock()

	if r.ContentLength != int64(len(body)) {
		fail("the body length did not match", http.StatusBadRequest)
		return
	}

	switch {
	case e.opt.Drop:
		answered.Store(true)
		e.drop(w)
		return
	case e.opt.Hold:
		// The fake holds the connection open and waits for the client to
		// give up.
		<-r.Context().Done()
		return
	}

	if e.opt.Delay > 0 {
		select {
		case <-time.After(e.opt.Delay):
		case <-r.Context().Done():
			return
		}
	}
	answered.Store(true)
	e.answer(w)
}

// drop closes the connection without an answer.
func (e *Engine) drop(w http.ResponseWriter) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "the connection cannot be taken over", http.StatusInternalServerError)
		return
	}
	conn, _, err := hijacker.Hijack()
	if err != nil {
		// The connection is not taken over, so the handler answers instead.
		// It must not answer with 200: a drop that ends in an empty answer
		// would read as a recording without speech.
		http.Error(w, "the connection cannot be taken over", http.StatusInternalServerError)
		return
	}
	conn.Close()
}

// answer writes the answer the options ask for.
func (e *Engine) answer(w http.ResponseWriter) {
	status := e.opt.Status
	if status == 0 {
		status = http.StatusOK
	}
	body := []byte(e.opt.Body)
	if e.opt.Body == "" {
		body = e.opt.Answer
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(body)
}

// parse reads the fields of a multipart body. The file part is in the fields
// under its name, with its file name as the value, and its bytes are counted
// apart.
func parse(body []byte, contentType string) (map[string]string, int64, error) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return nil, 0, fmt.Errorf("the content type is not readable: %w", err)
	}
	if mediaType != "multipart/form-data" {
		return nil, 0, fmt.Errorf("the content type is %q, want multipart/form-data", mediaType)
	}
	boundary, ok := params["boundary"]
	if !ok {
		return nil, 0, errors.New("the content type has no boundary")
	}
	fields := map[string]string{}
	var fileBytes int64
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, 0, fmt.Errorf("the body is not a multipart body: %w", err)
		}
		name := part.FormName()
		fileName := part.FileName()
		data, err := io.ReadAll(part)
		part.Close()
		if err != nil {
			return nil, 0, fmt.Errorf("the part %q did not arrive: %w", name, err)
		}
		if fileName != "" {
			fields[name] = fileName
			fileBytes += int64(len(data))
			continue
		}
		fields[name] = string(data)
	}
	return fields, fileBytes, nil
}
