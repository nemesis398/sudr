// SPDX-License-Identifier: AGPL-3.0-or-later

package archive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"
)

// folder is the folder the recordings go into, inside the place.
const folder = "sudr"

// maxNames is how many names a recording may try before the place gives up:
// the name of the recording, then the name with a number, and so on.
const maxNames = 100

// checkTimeout is how long a check may take. A check says whether the place
// can be written in, and it does not wait for a slow place (spec §5.7).
const checkTimeout = 20 * time.Second

// removeTimeout is how long the taking away of a file may take. It is the
// last thing that happens after a write that failed.
const removeTimeout = 10 * time.Second

// webdav is a place on a WebDAV server.
type webdav struct {
	base   *url.URL
	user   string
	pass   string
	client *http.Client
}

// openWebDAV opens a WebDAV place.
//
// The place has to be reached over HTTPS, because the password of a person
// goes over the wire. The only exception is a host on the machine itself,
// where the traffic never leaves it. That is where the tests keep their
// server.
//
// The address may not carry a name and a password: they have fields of
// their own, and the address is shown on the page of a person. So none of
// the refusals quotes the address back: it may carry the password of a
// person, and the page would show it.
func openWebDAV(c Config) (Store, error) {
	u, err := url.Parse(c.Address)
	if err != nil {
		// The reason is kept, the address is not: it may carry a
		// password.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err
		}
		return nil, fmt.Errorf("the address could not be read: %w", err)
	}
	if u.User != nil {
		return nil, errors.New("the address may not carry a name and a password, which have fields of their own")
	}
	if u.Host == "" {
		return nil, errors.New("the address names no host")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !loopback(u.Hostname()) {
			return nil, errors.New("the address has to be reached over https")
		}
	default:
		return nil, errors.New("the address is not the address of a webdav place")
	}
	return &webdav{
		base: u,
		user: c.User,
		pass: c.Password,
		client: &http.Client{
			// A redirect may not take the password of a person from
			// https to plain http.
			CheckRedirect: noDowngrade,
		},
	}, nil
}

// noDowngrade refuses a redirect that leads from https to plain http: the
// password of a person would go over the wire in clear text.
func noDowngrade(req *http.Request, via []*http.Request) error {
	if len(via) == 0 {
		return nil
	}
	if via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
		return fmt.Errorf("the archive redirected to plain http, which may not carry the password")
	}
	return nil
}

// Describe is what the interface calls this place.
func (w *webdav) Describe() string {
	return strings.TrimSuffix(w.base.String(), "/")
}

// Check says whether the place is reachable and writable: it writes a small
// file and takes it away again, so that the answer is about writing and not
// only about answering.
func (w *webdav) Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	where, err := w.Put(ctx, "check", strings.NewReader("ok\n"), 3)
	if err != nil {
		return err
	}
	return w.remove(ctx, where)
}

// Put writes the recording under name in the folder sudr/ of the place.
//
// A name that is taken gets the next number, so that nothing is ever
// written over (spec §5.7). The body is read again for the next name, so a
// body that cannot be rewound is kept in a temporary file first.
func (w *webdav) Put(ctx context.Context, name string, r io.Reader, size int64) (string, error) {
	// The whole way into the place is bounded: a place that answers
	// nothing may not hold the caller.
	ctx, cancel := context.WithTimeout(ctx, writeBudget(size))
	defer cancel()

	if err := w.mkcol(ctx); err != nil {
		return "", err
	}
	body, cleanup, err := rewindable(r, size)
	if err != nil {
		return "", err
	}
	defer cleanup()

	for n := 1; n <= maxNames; n++ {
		file := numbered(safeName(name), n)
		where := folder + "/" + file
		code, err := w.do(ctx, http.MethodPut, where, body, size)
		if err != nil {
			// The file may be half written: it goes, so that the name is
			// free again and the retry does not leave a second copy of it.
			w.discard(where)
			return "", err
		}
		switch code {
		case http.StatusCreated, http.StatusOK:
			return where, nil
		case http.StatusPreconditionFailed:
			// The name is taken: the next one.
			if err := rewind(body); err != nil {
				return "", err
			}
		default:
			// The place refused the recording. The file may be half
			// written as well, so it goes too.
			w.discard(where)
			return "", fmt.Errorf("the archive answered %d for %s", code, where)
		}
	}
	return "", fmt.Errorf("the name %s is taken %d times over", name, maxNames)
}

// mkcol makes the folder sudr/, if it is not there yet. A folder that is
// there answers 405, which says the same thing as 201: the folder is there.
func (w *webdav) mkcol(ctx context.Context) error {
	code, err := w.do(ctx, "MKCOL", folder+"/", nil, 0)
	if err != nil {
		return err
	}
	switch code {
	case http.StatusCreated, http.StatusMethodNotAllowed:
		return nil
	default:
		return fmt.Errorf("the archive answered %d for %s", code, folder)
	}
}

// remove takes a file away from the place.
func (w *webdav) remove(ctx context.Context, where string) error {
	code, err := w.do(ctx, http.MethodDelete, where, nil, 0)
	if err != nil {
		return err
	}
	switch code {
	case http.StatusNoContent, http.StatusOK, http.StatusNotFound:
		return nil
	default:
		return fmt.Errorf("the archive answered %d for %s", code, where)
	}
}

// do sends a request to the place and gives the status back.
//
// The body belongs to the caller and is not closed by the transport: the
// caller may have to read it again for the next name.
func (w *webdav) do(ctx context.Context, method, where string, body io.Reader, size int64) (int, error) {
	var r io.Reader
	if body != nil {
		// The transport closes the body of a request, and this one is
		// not the transport's.
		r = io.NopCloser(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, w.url(where), r)
	if err != nil {
		return 0, fmt.Errorf("the request could not be made: %w", err)
	}
	if body != nil {
		// The length is known, so the request says how much it sends.
		req.ContentLength = size
		// The file may not be there already.
		req.Header.Set("If-None-Match", "*")
	}
	req.SetBasicAuth(w.user, w.pass)

	resp, err := w.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("the archive does not answer: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

// discard takes a file away that may be half written. It gets a context of
// its own: the context of the write may be over, and the file has to go
// anyway.
func (w *webdav) discard(where string) {
	ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
	defer cancel()
	_ = w.remove(ctx, where)
}

// url builds the address of a thing in the place.
//
// A collection keeps its trailing slash: the folder is made with it.
func (w *webdav) url(where string) string {
	u := *w.base
	u.Path = path.Join(u.Path, where)
	if strings.HasSuffix(where, "/") {
		u.Path += "/"
	}
	return u.String()
}

// rewindable makes a body that can be read a second time.
//
// A body that can be rewound is used as it is. Every other body is copied
// into a temporary file, which is read again for the next name.
func rewindable(r io.Reader, size int64) (io.Reader, func(), error) {
	if _, ok := r.(io.Seeker); ok {
		return r, func() {}, nil
	}
	f, err := os.CreateTemp("", "sudr-body-*")
	if err != nil {
		return nil, nil, fmt.Errorf("the body could not be kept: %w", err)
	}
	cleanup := func() {
		name := f.Name()
		f.Close()
		_ = os.Remove(name)
	}
	if _, err := io.Copy(f, io.LimitReader(r, size)); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("the body could not be kept: %w", err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		cleanup()
		return nil, nil, fmt.Errorf("the body could not be kept: %w", err)
	}
	return f, cleanup, nil
}

// rewind puts the body back to the start, so that the next name can be
// tried.
func rewind(r io.Reader) error {
	s, ok := r.(io.Seeker)
	if !ok {
		return fmt.Errorf("the body cannot be read twice")
	}
	if _, err := s.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("the body cannot be read twice: %w", err)
	}
	return nil
}
