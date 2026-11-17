// SPDX-License-Identifier: AGPL-3.0-or-later

package archive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nemesis398/sudr/internal/archive/davtest"
)

// day is the day the recordings of the tests were uploaded on.
var day = time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)

// httptestServer puts a handler behind a server and gives its address back.
func httptestServer(t *testing.T, h http.Handler) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// TestFileName checks the name a recording gets in an archive: the day and
// the name of the recording.
func TestFileName(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{"interview.m4a", "2026-11-15 interview.m4a"},
		{"a:b?.m4a", "2026-11-15 a-b-.m4a"},
		{"noext", "2026-11-15 noext"},
		// Every character that a file system or SMB forbids becomes a dash.
		{`a\b/c:d*e?f"g<h>i|j.m4a`, "2026-11-15 a-b-c-d-e-f-g-h-i-j.m4a"},
	}
	for _, c := range cases {
		got := FileName(day, c.name)
		if got != c.want {
			t.Errorf("FileName(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestNumbered checks the number a taken name gets: it goes in front of the
// extension, and the first try has none.
func TestNumbered(t *testing.T) {
	cases := []struct {
		name string
		n    int
		want string
	}{
		{"2026-11-15 interview.m4a", 1, "2026-11-15 interview.m4a"},
		{"2026-11-15 interview.m4a", 2, "2026-11-15 interview (2).m4a"},
		{"2026-11-15 noext", 3, "2026-11-15 noext (3)"},
	}
	for _, c := range cases {
		if got := numbered(c.name, c.n); got != c.want {
			t.Errorf("numbered(%q, %d) = %q, want %q", c.name, c.n, got, c.want)
		}
	}
}

// TestParseUNC checks the address of a share.
func TestParseUNC(t *testing.T) {
	host, port, share, err := ParseUNC(`\\192.0.2.20\personal_folder`)
	if err != nil {
		t.Fatal(err)
	}
	if host != "192.0.2.20" || port != 445 || share != "personal_folder" {
		t.Errorf("got %s %d %s, want 192.0.2.20 445 personal_folder", host, port, share)
	}

	host, port, share, err = ParseUNC("//127.0.0.1:1445/personal_folder")
	if err != nil {
		t.Fatal(err)
	}
	if host != "127.0.0.1" || port != 1445 || share != "personal_folder" {
		t.Errorf("got %s %d %s, want 127.0.0.1 1445 personal_folder", host, port, share)
	}

	for _, bad := range []string{`\\host`, "http://x"} {
		if _, _, _, err := ParseUNC(bad); err == nil {
			t.Errorf("ParseUNC(%q) did not fail", bad)
		}
	}
}

// TestOpenRefuses checks that a place that is not safe is not opened: a
// WebDAV place over plain http carries the password of a person over the
// wire, and a kind nobody knows is no place at all.
func TestOpenRefuses(t *testing.T) {
	if _, err := Open(Config{Kind: "webdav", Address: "http://cloud.example/"}, nil); err == nil {
		t.Error("a webdav place over http was opened")
	}
	if _, err := Open(Config{}, nil); err == nil {
		t.Error("an archive without a kind was opened")
	}
}

// TestWebDAV checks the WebDAV place: it makes the folder, it never writes
// over a file, and a wrong password is refused.
func TestWebDAV(t *testing.T) {
	ctx := context.Background()
	dav := davtest.New("alice", "alice-pass-1")
	srv := httptestServer(t, dav)

	st, err := Open(Config{Kind: "webdav", Address: srv, User: "alice", Password: "alice-pass-1"}, nil)
	if err != nil {
		t.Fatal(err)
	}

	body := "the sound of the recording"
	where, err := st.Put(ctx, "2026-11-15 interview.m4a", strings.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if where != "sudr/2026-11-15 interview.m4a" {
		t.Errorf("where = %q, want sudr/2026-11-15 interview.m4a", where)
	}
	files := dav.Files()
	got, ok := files["sudr/2026-11-15 interview.m4a"]
	if !ok {
		t.Fatalf("the archive holds %v, want the recording", files)
	}
	if string(got) != body {
		t.Errorf("the archive holds %q, want %q", got, body)
	}

	// The same name a second time gets the next number, so that nothing is
	// ever written over.
	where, err = st.Put(ctx, "2026-11-15 interview.m4a", strings.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if where != "sudr/2026-11-15 interview (2).m4a" {
		t.Errorf("where = %q, want sudr/2026-11-15 interview (2).m4a", where)
	}

	// A check says whether the place can be written in, and it leaves
	// nothing behind.
	if err := st.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if files := dav.Files(); len(files) != 2 {
		t.Errorf("the archive holds %v, want the two recordings", files)
	}

	// A wrong password is refused, and the answer names the status.
	wrong, err := Open(Config{Kind: "webdav", Address: srv, User: "alice", Password: "wrong"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = wrong.Put(ctx, "2026-11-15 x.m4a", strings.NewReader("x"), 1)
	if err == nil {
		t.Fatal("the archive took a wrong password")
	}
	if !strings.Contains(err.Error(), "401") {
		t.Errorf("the error does not name the status: %v", err)
	}
}

// TestConfigFile checks the file a person's archive is in: it holds the
// password, so it is written with mode 0600, and a person without an archive
// has no file.
func TestConfigFile(t *testing.T) {
	dir := t.TempDir()
	c := Config{Kind: "webdav", Address: "https://cloud.example/dav", User: "carol", Password: "a-secret"}

	if err := Save(dir, "carol", c); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "archive", "carol.conf")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("mode = %o, want 600", mode)
	}

	got, ok, err := Load(dir, "carol")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("the archive of carol is not there")
	}
	if got != c {
		t.Errorf("got %+v, want %+v", got, c)
	}

	// A person without an archive has no file, and that is not an error.
	if _, ok, err := Load(dir, "bob"); err != nil {
		t.Fatal(err)
	} else if ok {
		t.Error("bob has an archive")
	}

	if err := Remove(dir, "carol"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := Load(dir, "carol"); err != nil {
		t.Fatal(err)
	} else if ok {
		t.Error("the archive of carol is still there")
	}
}

// TestAFailedPutKeepsTheOldFile checks that a place which refuses the write
// does not lose the recording that is already archived under that name.
func TestAFailedPutKeepsTheOldFile(t *testing.T) {
	ctx := context.Background()
	dav := davtest.New("alice", "alice-pass-1")
	srv := httptestServer(t, dav)

	st, err := Open(Config{Kind: "webdav", Address: srv, User: "alice", Password: "alice-pass-1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	old := "the older recording"
	if _, err := st.Put(ctx, "2026-11-15 interview.m4a", strings.NewReader(old), int64(len(old))); err != nil {
		t.Fatal(err)
	}

	// The place is full: it refuses the write with 507.
	dav.FailPut(http.StatusInsufficientStorage)
	body := "the newer recording"
	_, err = st.Put(ctx, "2026-11-15 interview.m4a", strings.NewReader(body), int64(len(body)))
	if err == nil {
		t.Fatal("the put of a full place went through")
	}
	if !strings.Contains(err.Error(), "507") {
		t.Errorf("the error does not name the status: %v", err)
	}

	files := dav.Files()
	got, ok := files["sudr/2026-11-15 interview.m4a"]
	if !ok {
		t.Fatalf("the archive holds %v, the older recording is gone", files)
	}
	if string(got) != old {
		t.Errorf("the archive holds %q, want %q", got, old)
	}
}

// TestA204PutIsSuccess checks that a server which answers a PUT with 204
// counts as written: every 2xx says the file is there.
func TestA204PutIsSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "MKCOL" {
			w.WriteHeader(http.StatusCreated)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)

	st, err := Open(Config{Kind: "webdav", Address: srv.URL, User: "alice", Password: "alice-pass-1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	where, err := st.Put(context.Background(), "x.m4a", strings.NewReader("hello"), 5)
	if err != nil {
		t.Fatalf("a 204 was taken for a failure: %v", err)
	}
	if where != "sudr/x.m4a" {
		t.Errorf("where = %q, want sudr/x.m4a", where)
	}
}

// TestWebDAVPutIsBounded checks that a place which answers nothing does not
// hold the caller: the put gives up.
func TestWebDAVPutIsBounded(t *testing.T) {
	old := writeBudgetMin
	writeBudgetMin = 200 * time.Millisecond
	t.Cleanup(func() { writeBudgetMin = old })

	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block
	}))
	t.Cleanup(func() {
		close(block)
		srv.Close()
	})

	st, err := Open(Config{Kind: "webdav", Address: srv.URL, User: "alice", Password: "alice-pass-1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := st.Put(context.Background(), "x.m4a", strings.NewReader("hello"), 5); err == nil {
		t.Fatal("the put did not give up")
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("the put took %s, want it to give up", d)
	}
}

// TestWebDAVNeverDeletesAfterARefusedPut checks that a place which falls
// over during a write is never asked to delete the file: the name may hold
// an older recording, and nothing shows that this request made the file.
func TestWebDAVNeverDeletesAfterARefusedPut(t *testing.T) {
	var deleted atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "MKCOL":
			w.WriteHeader(http.StatusCreated)
		case http.MethodPut:
			_, _ = io.Copy(io.Discard, r.Body)
			// The place falls over after it has written the file.
			w.WriteHeader(http.StatusInternalServerError)
		case http.MethodDelete:
			deleted.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(srv.Close)

	st, err := Open(Config{Kind: "webdav", Address: srv.URL, User: "alice", Password: "alice-pass-1"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put(context.Background(), "2026-11-15 interview.m4a", strings.NewReader("hello"), 5); err == nil {
		t.Fatal("the put did not fail")
	}
	if deleted.Load() != 0 {
		t.Errorf("the place was asked to delete the file %d times, want never", deleted.Load())
	}
}

// TestWebDAVRefusesPlainRedirect checks that the password of a person does
// not go over the wire in clear text: a redirect from https to plain http
// is refused.
func TestWebDAVRefusesPlainRedirect(t *testing.T) {
	var got atomic.Value
	got.Store("")
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(plain.Close)

	front := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+"/dav", http.StatusFound)
	}))
	t.Cleanup(front.Close)

	client := front.Client()
	client.CheckRedirect = checkRedirect
	u, err := url.Parse(front.URL)
	if err != nil {
		t.Fatal(err)
	}
	st := &webdav{base: u, user: "alice", pass: "alice-pass-1", client: client}

	if _, err := st.Put(context.Background(), "x.m4a", strings.NewReader("hello"), 5); err == nil {
		t.Fatal("the put followed the redirect to plain http")
	}
	if auth, _ := got.Load().(string); auth != "" {
		t.Errorf("the password went over plain http: %q", auth)
	}
}

// TestWebDAVDoesNotFollowARedirectedPut checks that a PUT which meets a
// 301, 302 or 303 is not followed. The client would follow it as a GET, a
// 2xx to that GET would count as written, and the mover would delete the
// only copy of a recording the archive does not hold.
func TestWebDAVDoesNotFollowARedirectedPut(t *testing.T) {
	for _, code := range []int{http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			dav := davtest.New("alice", "alice-pass-1")
			var followed atomic.Int64
			srv := httptestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodPut:
					_, _ = io.Copy(io.Discard, r.Body)
					http.Redirect(w, r, "/elsewhere", code)
				case http.MethodGet:
					followed.Add(1)
					w.WriteHeader(http.StatusOK)
				default:
					dav.ServeHTTP(w, r)
				}
			}))

			st, err := Open(Config{Kind: "webdav", Address: srv, User: "alice", Password: "alice-pass-1"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = st.Put(context.Background(), "x.m4a", strings.NewReader("hello"), 5)
			if err == nil {
				t.Fatal("a redirected put counts as written")
			}
			if want := fmt.Sprintf("answered %d", code); !strings.Contains(err.Error(), want) {
				t.Errorf("the error is %q, want it to say %q", err, want)
			}
			if n := followed.Load(); n != 0 {
				t.Errorf("the redirect was followed %d times, want never", n)
			}
			if files := dav.Files(); len(files) != 0 {
				t.Errorf("the archive holds %v, want nothing", files)
			}
		})
	}
}

// TestTheDialRefusesAForbiddenPlace checks that a place may not reach an
// engine or the service by a way the address check cannot see: a name that
// resolves to loopback, such as x.localhost. The refusal comes when the
// connection is made, so no byte reaches the engine.
func TestTheDialRefusesAForbiddenPlace(t *testing.T) {
	var conns atomic.Int64
	engine := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	engine.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	engine.StartTLS()
	t.Cleanup(engine.Close)
	_, port, err := net.SplitHostPort(engine.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	forbidden := []string{"127.0.0.1:" + port}

	cases := []struct {
		name    string
		address string
	}{
		// The address itself names the engine. Check refuses it first; the
		// dial refuses it as well.
		{"literal", "http://127.0.0.1:" + port + "/"},
		// A name that resolves to the engine passes Check.
		{"name", "https://x.localhost:" + port + "/"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.name == "name" {
				ips, err := net.DefaultResolver.LookupIP(context.Background(), "ip", "x.localhost")
				if err != nil || len(ips) == 0 || !ips[0].IsLoopback() {
					t.Skipf("x.localhost does not resolve to loopback here: %v %v", ips, err)
				}
			}
			before := conns.Load()
			st, err := Open(Config{Kind: "webdav", Address: c.address, User: "alice", Password: "alice-pass-1"}, forbidden)
			if err != nil {
				t.Fatal(err)
			}
			_, err = st.Put(context.Background(), "x.m4a", strings.NewReader("hello"), 5)
			if !errors.Is(err, ErrForbidden) {
				t.Errorf("the put answered %v, want %v", err, ErrForbidden)
			}
			if n := conns.Load() - before; n != 0 {
				t.Errorf("the engine took %d connections, want none", n)
			}
		})
	}
}

// TestTheSMBDialRefusesAForbiddenPlace checks the same refusal for a share:
// the dial does not connect to a place the service uses itself.
func TestTheSMBDialRefusesAForbiddenPlace(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var conns atomic.Int64
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			conn.Close()
		}
	}()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	st, err := Open(Config{Kind: "smb", Address: `\\127.0.0.1:` + port + `\share`, User: "alice", Password: "alice-pass-1"}, []string{"localhost:" + port})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := st.Check(ctx); !errors.Is(err, ErrForbidden) {
		t.Errorf("the check answered %v, want %v", err, ErrForbidden)
	}
	if n := conns.Load(); n != 0 {
		t.Errorf("the place took %d connections, want none", n)
	}
}

// TestOpenRefusesCredentials checks that an address may not carry a name
// and a password: they have fields of their own, and the address is shown
// on the page of a person.
func TestOpenRefusesCredentials(t *testing.T) {
	_, err := Open(Config{
		Kind:     "webdav",
		Address:  "https://alice:secret@cloud.example/dav",
		User:     "alice",
		Password: "secret",
	}, nil)
	if err == nil {
		t.Fatal("an address with a password in it was opened")
	}
	// The refusal does not quote the address back: it may carry the
	// password of a person, and the page shows the refusal.
	if strings.Contains(err.Error(), "secret") {
		t.Errorf("the refusal quotes the address: %v", err)
	}
}

// TestWriteBudget checks that the budget of a write grows with the
// recording: a big recording needs more time than a small one.
func TestWriteBudget(t *testing.T) {
	if got := writeBudget(1024); got != writeBudgetMin {
		t.Errorf("the budget of a small recording = %s, want %s", got, writeBudgetMin)
	}
	big := writeBudget(4 << 30)
	if big <= writeBudgetMin {
		t.Errorf("the budget of four gigabytes = %s, want more than %s", big, writeBudgetMin)
	}
}

// TestAnArchiveCannotNameAnEngine checks that an archive may not be an
// engine instance, however its address is spelled: the engine would take the
// writes of the check and the moves for requests.
func TestAnArchiveCannotNameAnEngine(t *testing.T) {
	forbidden := []string{"127.0.0.1:8081", "127.0.0.1:8082", "192.0.2.10:8090"}
	for _, c := range []Config{
		{Kind: "webdav", Address: "http://127.0.0.1:8081/"},
		{Kind: "webdav", Address: "http://localhost:8082/dav"},
		{Kind: "webdav", Address: "http://LOCALHOST.:8081/"},
		{Kind: "webdav", Address: "http://[::1]:8081/"},
		{Kind: "webdav", Address: "http://[::ffff:127.0.0.1]:8081/"},
		{Kind: "smb", Address: `\\127.0.0.1:8081\share`},
		{Kind: "smb", Address: `//localhost:8082/share`},
		// A port with leading zeros reaches the same socket.
		{Kind: "webdav", Address: "http://127.0.0.1:08081/"},
		{Kind: "webdav", Address: "http://localhost:0008081/"},
		// The unspecified address connects to the machine itself.
		{Kind: "smb", Address: `\\0.0.0.0:8081\s`},
		{Kind: "smb", Address: `\\[::]:8081\s`},
		{Kind: "webdav", Address: "http://0.0.0.0:8081/"},
	} {
		if err := Check(c, forbidden); err == nil {
			t.Errorf("Check(%s %q) let an engine through", c.Kind, c.Address)
		}
	}
}

// TestAnArchiveCannotNameSudr checks that an archive may not be the service
// itself, with the default port of the scheme filled in.
func TestAnArchiveCannotNameSudr(t *testing.T) {
	forbidden := []string{"192.0.2.10:8090", "127.0.0.1:443", "127.0.0.1:445"}
	for _, c := range []Config{
		{Kind: "webdav", Address: "https://192.0.2.10:8090/"},
		{Kind: "webdav", Address: "https://localhost/"},
		{Kind: "smb", Address: `\\localhost\share`},
	} {
		if err := Check(c, forbidden); err == nil {
			t.Errorf("Check(%s %q) let the service through", c.Kind, c.Address)
		}
	}
}

// TestCheckLetsTheOtherPlacesThrough checks that the LAN stays open and that
// a loopback fake on another port is fine: only the engines and the service
// are refused.
func TestCheckLetsTheOtherPlacesThrough(t *testing.T) {
	forbidden := []string{"127.0.0.1:8081", "192.0.2.10:8090"}
	for _, c := range []Config{
		{Kind: "webdav", Address: "http://127.0.0.1:18500/"},
		{Kind: "webdav", Address: "https://192.0.2.20/dav"},
		{Kind: "webdav", Address: "https://192.0.2.10:8091/"},
		{Kind: "webdav", Address: "https://cloud.example.com/"},
		{Kind: "smb", Address: `\\192.0.2.20\personal_folder`},
		{Kind: "smb", Address: `\\192.0.2.10\share`},
		// Addresses that Open refuses on its own are none of Check's business.
		{Kind: "webdav", Address: "://"},
		{Kind: "ftp", Address: "x"},
	} {
		if err := Check(c, forbidden); err != nil {
			t.Errorf("Check(%s %q) = %v, want nil", c.Kind, c.Address, err)
		}
	}
	if err := Check(Config{Kind: "webdav", Address: "http://127.0.0.1:8081/"}, nil); err != nil {
		t.Errorf("Check with nothing forbidden = %v, want nil", err)
	}
}
