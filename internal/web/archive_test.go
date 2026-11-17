// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/nemesis398/sudr/internal/archive"
	"github.com/nemesis398/sudr/internal/archive/davtest"
	"github.com/nemesis398/sudr/internal/store"
)

// davLog writes down the methods that reach a WebDAV server, so that a test
// can see that a place was really written in and written on again.
type davLog struct {
	mu      sync.Mutex
	methods []string
}

// record writes down one method.
func (l *davLog) record(method string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.methods = append(l.methods, method)
}

// seen says whether a method came in.
func (l *davLog) seen(method string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, m := range l.methods {
		if m == method {
			return true
		}
	}
	return false
}

// davServer is a WebDAV server that wants a name and a password and that
// writes down what it was asked to do.
func davServer(t *testing.T, user, password string) (*httptest.Server, *davLog) {
	t.Helper()
	dav := davtest.New(user, password)
	log := &davLog{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		log.record(r.Method)
		dav.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, log
}

// The archive is checked before it is saved, the file holds the password of
// the person, and the page never shows the password again.
func TestArchiveSave(t *testing.T) {
	w := newWorld(t, "alice")
	dav, log := davServer(t, "alice", "s3cret")

	rec := w.post(t, "/profile/archive", url.Values{
		"kind":     {"webdav"},
		"address":  {dav.URL},
		"user":     {"alice"},
		"password": {"s3cret"},
	}.Encode())
	if rec.Code != http.StatusOK {
		t.Fatalf("the save answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if want := archiveSavedText; !strings.Contains(rec.Body.String(), want) {
		t.Errorf("the answer is %q, want it to hold %q", rec.Body.String(), want)
	}

	// The check ran: the place was written in and the file was taken away
	// again.
	if !log.seen(http.MethodPut) {
		t.Error("the check did not write into the place")
	}
	if !log.seen(http.MethodDelete) {
		t.Error("the check did not take the file away again")
	}

	path := filepath.Join(w.state, "archive", "alice.conf")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("the archive file has mode %04o, want 0600", mode)
	}

	// The page shows the kind, the address and the user, and the password is
	// never shown again.
	body := w.get(t, "/profile").Body.String()
	for _, want := range []string{
		`<option value="webdav" selected>webdav</option>`,
		`<input class="f" id="archive-address" name="address" value="` + dav.URL + `"`,
		`<input class="f" id="archive-user" name="user" value="alice"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page does not hold %q", want)
		}
	}
	if strings.Contains(body, "s3cret") {
		t.Error("the page shows the password")
	}
}

// A place that does not answer is refused, and nothing is written.
func TestArchiveRefused(t *testing.T) {
	w := newWorld(t, "alice")
	dav, _ := davServer(t, "alice", "s3cret")

	rec := w.post(t, "/profile/archive", url.Values{
		"kind":     {"webdav"},
		"address":  {dav.URL},
		"user":     {"alice"},
		"password": {"wrong"},
	}.Encode())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("the save answered %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != archiveNoAnswerText {
		t.Errorf("the answer is %q, want %q", got, archiveNoAnswerText)
	}
	path := filepath.Join(w.state, "archive", "alice.conf")
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the file %s is there after a refused save: %v", path, err)
	}
}

// A save with an empty password and the same place keeps the password that
// is stored: the field on the page is always empty.
func TestArchiveKeepsPassword(t *testing.T) {
	w := newWorld(t, "alice")
	dav, _ := davServer(t, "alice", "s3cret")

	// The two saves are two sets of values: the second one carries no
	// password at all, like the form of the page does.
	withPassword := url.Values{
		"kind":     {"webdav"},
		"address":  {dav.URL},
		"user":     {"alice"},
		"password": {"s3cret"},
	}
	if rec := w.post(t, "/profile/archive", withPassword.Encode()); rec.Code != http.StatusOK {
		t.Fatalf("the first save answered %d, want 200: %s", rec.Code, rec.Body.String())
	}

	withoutPassword := url.Values{
		"kind":    {"webdav"},
		"address": {dav.URL},
		"user":    {"alice"},
	}
	rec := w.post(t, "/profile/archive", withoutPassword.Encode())
	if rec.Code != http.StatusOK {
		t.Fatalf("the second save answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	c, ok, err := archive.Load(w.state, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("the archive is not there after the second save")
	}
	if c.Password != "s3cret" {
		t.Errorf("the stored password is %q, want the one of the first save", c.Password)
	}
}

// The stored password is kept for the place it belongs to and for no other:
// another address does not get it.
func TestArchiveKeepsPasswordForTheSamePlaceOnly(t *testing.T) {
	w := newWorld(t, "alice")
	dav, _ := davServer(t, "alice", "s3cret")
	// A second place, which wants no password at all.
	other, _ := davServer(t, "alice", "")

	withPassword := url.Values{
		"kind":     {"webdav"},
		"address":  {dav.URL},
		"user":     {"alice"},
		"password": {"s3cret"},
	}
	if rec := w.post(t, "/profile/archive", withPassword.Encode()); rec.Code != http.StatusOK {
		t.Fatalf("the first save answered %d, want 200: %s", rec.Code, rec.Body.String())
	}

	// The second save goes to another place and carries no password: the
	// stored one belongs to the first place, so it is not used. The second
	// place takes the save without a password.
	elsewhere := url.Values{
		"kind":    {"webdav"},
		"address": {other.URL},
		"user":    {"alice"},
	}
	if rec := w.post(t, "/profile/archive", elsewhere.Encode()); rec.Code != http.StatusOK {
		t.Fatalf("the second save answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	c, ok, err := archive.Load(w.state, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("the archive is not there after the second save")
	}
	if c.Password != "" {
		t.Errorf("the stored password is %q, want none: the place is another one", c.Password)
	}
}

// The button that takes the archive away says what waits for it, and the
// post takes the recordings and the configuration away.
func TestArchiveRemove(t *testing.T) {
	w := newWorld(t, "alice")
	w.server.deps.Mover = &archive.Mover{Store: w.store, StateDir: w.state}

	dav, _ := davServer(t, "alice", "s3cret")
	if err := archive.Save(w.state, "alice", archive.Config{
		Kind: "webdav", Address: dav.URL, User: "alice", Password: "s3cret",
	}); err != nil {
		t.Fatal(err)
	}

	// Two recordings wait for the archive.
	for i := range 2 {
		id := createJob(t, w, "alice", fmt.Sprintf("waiting%d.wav", i), 10)
		saveTranscript(t, w, id, 10, 100)
		if err := w.store.SetAudio(context.Background(), id, store.AudioPending, "", ""); err != nil {
			t.Fatal(err)
		}
	}

	body := w.get(t, "/profile").Body.String()
	// The words are in the confirmation of the button that takes the
	// archive away, not somewhere else on the page.
	want := fmt.Sprintf(removeArchiveText, 2)
	button := regexp.MustCompile(`(?s)data-post="/profile/archive/remove".*?data-confirm="` + regexp.QuoteMeta(want) + `"`)
	if !button.MatchString(body) {
		t.Errorf("the remove button does not carry %q in its data-confirm", want)
	}

	rec := w.post(t, "/profile/archive/remove", "")
	if rec.Code != http.StatusNoContent {
		t.Fatalf("the removal answered %d, want 204: %s", rec.Code, rec.Body.String())
	}

	// The recordings that waited are gone.
	list, err := w.store.PendingFor(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Errorf("%d recordings still wait for the archive", len(list))
	}
	// The configuration is gone.
	if _, ok, err := archive.Load(w.state, "alice"); err != nil {
		t.Fatal(err)
	} else if ok {
		t.Error("the archive of the person is still there")
	}
}

// A configuration that cannot be read does not take the page away: the page
// says why, and the archive may still be taken away.
func TestArchivePageSaysWhy(t *testing.T) {
	w := newWorld(t, "alice")
	path := filepath.Join(w.state, "archive", "alice.conf")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	body := w.get(t, "/profile").Body.String()
	// The sentence is an error, so it is red.
	if !strings.Contains(body, `<p class="msg bad">`+archiveUnreadableText) {
		t.Errorf("the page does not say %q in red", archiveUnreadableText)
	}
	// The error holds the path of the file, which stays in the log.
	if strings.Contains(body, "alice.conf") || strings.Contains(body, w.state) {
		t.Error("the page shows the path of the configuration file")
	}
	// The broken archive may be taken away.
	if !strings.Contains(body, `data-post="/profile/archive/remove"`) {
		t.Error("the page has no button that takes the broken archive away")
	}
}

// A configuration that cannot be read does not keep the stored password
// silently: the save is refused and the answer says why.
func TestArchiveSaveRefusesWhenTheStoredOneCannotBeRead(t *testing.T) {
	w := newWorld(t, "alice")
	dav, _ := davServer(t, "alice", "s3cret")

	path := filepath.Join(w.state, "archive", "alice.conf")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	// The save carries no password, so the stored one would be used: it
	// cannot be read, so the save is refused and the answer says why.
	rec := w.post(t, "/profile/archive", url.Values{
		"kind":    {"webdav"},
		"address": {dav.URL},
		"user":    {"alice"},
	}.Encode())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("the save answered %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != archiveUnreadableText {
		t.Errorf("the answer is %q, want %q", got, archiveUnreadableText)
	}
}

// The configuration goes first: when it cannot be taken away, the recordings
// that wait for it are still there.
func TestArchiveRemoveKeepsTheRecordingsWhenItFails(t *testing.T) {
	w := newWorld(t, "alice")
	w.server.deps.Mover = &archive.Mover{Store: w.store, StateDir: w.state}

	// The configuration is a directory with something in it: it cannot be
	// taken away.
	dir := filepath.Join(w.state, "archive", "alice.conf")
	if err := os.MkdirAll(filepath.Join(dir, "blocker"), 0o700); err != nil {
		t.Fatal(err)
	}

	// One recording waits for the archive.
	id := createJob(t, w, "alice", "waiting.wav", 10)
	saveTranscript(t, w, id, 10, 100)
	if err := w.store.SetAudio(context.Background(), id, store.AudioPending, "", ""); err != nil {
		t.Fatal(err)
	}

	rec := w.post(t, "/profile/archive/remove", "")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("the removal answered %d, want 500: %s", rec.Code, rec.Body.String())
	}
	// The recording is still there: the archive that it waits for is still
	// there too.
	list, err := w.store.PendingFor(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Errorf("%d recordings wait for the archive, want the one that was there", len(list))
	}
}

// logged runs f and gives back what the service logged meanwhile.
func logged(t *testing.T, f func()) string {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)
	f()
	return buf.String()
}

// The person gets a sentence when the archive does not answer, and the log
// gets the detail: the raw error of a connection carries addresses that let
// a person probe the network.
func TestTheArchiveErrorIsPlainForThePerson(t *testing.T) {
	w := newWorld(t, "alice")
	dav, _ := davServer(t, "alice", "s3cret")

	var rec *httptest.ResponseRecorder
	logs := logged(t, func() {
		rec = w.post(t, "/profile/archive", url.Values{
			"kind":     {"webdav"},
			"address":  {dav.URL},
			"user":     {"alice"},
			"password": {"wrong"},
		}.Encode())
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("the save answered %d, want 400: %s", rec.Code, rec.Body.String())
	}
	if got := strings.TrimSpace(rec.Body.String()); got != archiveNoAnswerText {
		t.Errorf("the answer is %q, want %q", got, archiveNoAnswerText)
	}
	if strings.Contains(rec.Body.String(), "%") {
		t.Errorf("the answer holds a format verb: %q", rec.Body.String())
	}
	for _, leak := range []string{"401", dav.URL, "127.0.0.1"} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Errorf("the answer holds %q: %q", leak, rec.Body.String())
		}
	}
	if !strings.Contains(logs, "401") {
		t.Errorf("the log holds no detail: %q", logs)
	}
}

// An address that names an engine or the service is refused with one
// sentence that does not say which of them it was, and nothing is written.
func TestTheSaveRefusesTheEnginesAndTheService(t *testing.T) {
	w := newWorld(t, "alice")
	for _, address := range []string{
		w.server.cfg.Instances[0],
		strings.Replace(w.server.cfg.Instances[1], "127.0.0.1", "localhost", 1),
		"https://192.0.2.10:8090/",
	} {
		rec := w.post(t, "/profile/archive", url.Values{
			"kind":    {"webdav"},
			"address": {address},
			"user":    {"alice"},
		}.Encode())
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: the save answered %d, want 400: %s", address, rec.Code, rec.Body.String())
		}
		if got := strings.TrimSpace(rec.Body.String()); got != archiveForbiddenText {
			t.Errorf("%s: the answer is %q, want %q", address, got, archiveForbiddenText)
		}
	}
	path := filepath.Join(w.state, "archive", "alice.conf")
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the file %s is there after refused saves: %v", path, err)
	}
}
