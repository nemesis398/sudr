// SPDX-License-Identifier: AGPL-3.0-or-later

// Package davtest is a small WebDAV server for the tests.
//
// It knows the three methods súðr uses: MKCOL to make the folder, PUT to
// write a file and DELETE to take it away. The files stay in memory, so a
// test can look at what the archive holds.
package davtest

import (
	"io"
	"net/http"
	"strings"
	"sync"
)

// Server is a WebDAV server in memory. It is an http.Handler, so a test
// puts it behind an httptest server.
type Server struct {
	user string
	pass string

	mu      sync.Mutex
	files   map[string][]byte
	folders map[string]bool
	fail    int
	failPut int
}

// New makes a server that wants the given name and password.
func New(user, password string) *Server {
	return &Server{
		user:    user,
		pass:    password,
		files:   map[string][]byte{},
		folders: map[string]bool{},
	}
}

// ServeHTTP answers MKCOL, PUT and DELETE. Every other method is refused.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	fail := s.fail
	s.mu.Unlock()
	if fail != 0 {
		// The server is broken on purpose: every request gets the same
		// answer, whatever it is.
		w.WriteHeader(fail)
		return
	}

	user, pass, ok := r.BasicAuth()
	if !ok || user != s.user || pass != s.pass {
		w.Header().Set("WWW-Authenticate", `Basic realm="sudr"`)
		http.Error(w, "the name or the password is wrong", http.StatusUnauthorized)
		return
	}

	s.mu.Lock()
	failPut := s.failPut
	s.mu.Unlock()
	if failPut != 0 && r.Method == http.MethodPut {
		// Only the write is refused, the way a full disk or a quota does
		// it. The other methods keep working.
		w.WriteHeader(failPut)
		return
	}

	switch r.Method {
	case "MKCOL":
		s.mkcol(w, r)
	case http.MethodPut:
		s.put(w, r)
	case http.MethodDelete:
		s.remove(w, r)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// place gives the path of a request in the place, without the slashes at
// both ends.
func place(r *http.Request) string {
	return strings.Trim(r.URL.Path, "/")
}

// mkcol makes a folder. A folder that is there answers 405, which says the
// same thing as 201: the folder is there.
func (s *Server) mkcol(w http.ResponseWriter, r *http.Request) {
	path := place(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.folders[path] {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	s.folders[path] = true
	w.WriteHeader(http.StatusCreated)
}

// put writes a file. The file may not be there already: the request has to
// carry If-None-Match: *, and a name that is taken answers 412.
func (s *Server) put(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("If-None-Match") != "*" {
		http.Error(w, "the request needs If-None-Match: *", http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "the body could not be read", http.StatusBadRequest)
		return
	}
	// The length the request says has to be the length of the body.
	if r.ContentLength != int64(len(body)) {
		http.Error(w, "the length is wrong", http.StatusBadRequest)
		return
	}

	path := place(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	folder, _, _ := strings.Cut(path, "/")
	if !s.folders[folder] {
		http.Error(w, "the folder is not there", http.StatusConflict)
		return
	}
	if _, ok := s.files[path]; ok {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	s.files[path] = body
	w.WriteHeader(http.StatusCreated)
}

// remove takes a file away.
func (s *Server) remove(w http.ResponseWriter, r *http.Request) {
	path := place(r)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.files[path]; !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	delete(s.files, path)
	w.WriteHeader(http.StatusNoContent)
}

// Files gives the files the server holds, by their path in the place. The
// folders are not in it: they hold no bytes.
func (s *Server) Files() map[string][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string][]byte, len(s.files))
	for path, body := range s.files {
		out[path] = append([]byte(nil), body...)
	}
	return out
}

// Fail makes the server answer every request with the given status, until it
// is called with 0.
func (s *Server) Fail(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = status
}

// FailPut makes the server answer every PUT with the given status and leave
// the other methods alone, until it is called with 0. Fail hides what a
// refused write does to the other requests, because it breaks them all.
func (s *Server) FailPut(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failPut = status
}
