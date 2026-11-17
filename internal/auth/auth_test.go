// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nemesis398/sudr/internal/auth/fakeidp"
	"github.com/nemesis398/sudr/internal/say"
)

// testKey is the key the sessions of the tests are signed with.
var testKey = []byte("the key of the tests, 32 bytes long")

// testSessions are the sessions of the tests, with a clock that stands still.
func testSessions() Sessions {
	return Sessions{Key: testKey, Now: func() time.Time { return time.Unix(1700000000, 0) }}
}

// cookieOf gives the cookie of an answer by name.
func cookieOf(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// responseCookie gives the cookie of an answer by name.
func responseCookie(resp *http.Response, name string) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// The name of a person is the name of their space: lower case, and nothing
// but letters, digits and dashes in it. A name that is nothing, that is all
// dashes or that is too long is refused: it would name a space that cannot
// be used.
func TestPerson(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"alice", "alice"},
		{"T.Möller", "t-m--ller"},
		{"Bob", "bob"},
		{"a-b", "a-b"},
	} {
		got, err := Person(tc.in)
		if err != nil {
			t.Errorf("Person(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("Person(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	for _, in := range []string{"", "...", strings.Repeat("a", 65)} {
		got, err := Person(in)
		if err == nil {
			t.Errorf("Person(%q) = %q, want an error", in, got)
		}
	}
}

// The session cookie holds the person, the epoch and the time it runs out,
// behind a signature over the three.
func TestSessionRoundTrip(t *testing.T) {
	for _, secure := range []bool{false, true} {
		s := Sessions{Key: testKey, Secure: secure, Now: time.Now}
		rec := httptest.NewRecorder()
		s.Issue(rec, "alice", 7)

		name := "sudr"
		if secure {
			name = "__Host-sudr"
		}
		c := cookieOf(rec, name)
		if c == nil {
			t.Fatalf("the answer sets no cookie %q: %v", name, rec.Result().Cookies())
		}
		if !c.HttpOnly {
			t.Error("the cookie is not HttpOnly")
		}
		if c.SameSite != http.SameSiteLaxMode {
			t.Errorf("the cookie is SameSite %v, want Lax", c.SameSite)
		}
		if c.Path != "/" {
			t.Errorf("the cookie has the path %q, want /", c.Path)
		}
		if c.Secure != secure {
			t.Errorf("the cookie is Secure %v, want %v", c.Secure, secure)
		}

		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(c)
		person, epoch, ok := s.Read(req)
		if !ok {
			t.Fatalf("the session was refused: %v", req.Cookies())
		}
		if person != "alice" {
			t.Errorf("the session holds %q, want alice", person)
		}
		if epoch != 7 {
			t.Errorf("the session holds the epoch %d, want 7", epoch)
		}
	}
}

// The session value is the person, the epoch and the time the session runs
// out, behind a signature over its first part.
func TestSessionValueIsSignedOverItsFirstPart(t *testing.T) {
	s := Sessions{Key: testKey, Now: func() time.Time { return time.Unix(1700000000, 0) }}
	rec := httptest.NewRecorder()
	s.Issue(rec, "alice", 7)
	c := cookieOf(rec, "sudr")
	if c == nil {
		t.Fatal("the answer sets no cookie")
	}

	first, second, ok := strings.Cut(c.Value, ".")
	if !ok {
		t.Fatalf("the value %q is not two parts", c.Value)
	}
	payload, err := base64.RawURLEncoding.DecodeString(first)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(payload), "alice|7|1701209600"; got != want {
		t.Errorf("the payload is %q, want %q", got, want)
	}
	mac := hmac.New(sha256.New, testKey)
	mac.Write([]byte(first))
	if got, want := second, base64.RawURLEncoding.EncodeToString(mac.Sum(nil)); got != want {
		t.Errorf("the signature is %q, want %q", got, want)
	}
}

// The cookie of a sign-in follows the session cookie, so that the rule for
// the cookies of a secure site is written in one place.
func TestLoginCookieName(t *testing.T) {
	for _, tc := range []struct {
		secure bool
		want   string
	}{
		{false, "sudr-login"},
		{true, "__Host-sudr-login"},
	} {
		o := &OIDC{Sessions: Sessions{Key: testKey, Secure: tc.secure}}
		if got := o.loginCookieName(); got != tc.want {
			t.Errorf("with Secure %v the login cookie is named %q, want %q", tc.secure, got, tc.want)
		}
	}
}

// A session that was changed, that ran out or that was signed with another
// key is refused.
func TestSessionRefuses(t *testing.T) {
	issued := time.Unix(1700000000, 0)
	s := Sessions{Key: testKey, Now: func() time.Time { return issued }}
	rec := httptest.NewRecorder()
	s.Issue(rec, "alice", 0)
	c := cookieOf(rec, "sudr")
	if c == nil {
		t.Fatal("the answer sets no cookie")
	}

	t.Run("a changed byte", func(t *testing.T) {
		first, second, ok := strings.Cut(c.Value, ".")
		if !ok {
			t.Fatalf("the value %q is not two parts", c.Value)
		}
		signature := []byte(second)
		if signature[0] == 'A' {
			signature[0] = 'B'
		} else {
			signature[0] = 'A'
		}
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(&http.Cookie{Name: c.Name, Value: first + "." + string(signature)})
		if _, _, ok := s.Read(req); ok {
			t.Error("a session with a changed byte was accepted")
		}
	})

	t.Run("a session that ran out", func(t *testing.T) {
		later := Sessions{Key: testKey, Now: func() time.Time { return issued.Add(SessionAge + time.Second) }}
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(c)
		if _, _, ok := later.Read(req); ok {
			t.Error("a session that ran out was accepted")
		}
	})

	t.Run("another key", func(t *testing.T) {
		other := Sessions{Key: []byte("another key, 32 bytes long, yes"), Now: time.Now}
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(c)
		if _, _, ok := other.Read(req); ok {
			t.Error("a session of another key was accepted")
		}
	})

	t.Run("a session from before the epoch", func(t *testing.T) {
		end := issued.Add(SessionAge).Unix()
		value := sign(testKey, []byte("alice|"+strconv.FormatInt(end, 10)))
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(&http.Cookie{Name: c.Name, Value: value})
		if _, _, ok := s.Read(req); ok {
			t.Error("a session without an epoch was accepted")
		}
	})
}

// Without a session, a page sends the reader to the sign-in and everything
// else is told that the session ended. A session that the caller no longer
// counts as current is no session.
func TestRequire(t *testing.T) {
	s := testSessions()
	// The epoch of alice is 3, and every other account is gone.
	current := func(_ context.Context, person string, epoch int64) bool {
		return person == "alice" && epoch == 3
	}
	h := s.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(FromContext(r.Context())))
	}), current)

	t.Run("a page without a session", func(t *testing.T) {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Accept", "text/html")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusSeeOther {
			t.Errorf("status %d, want 303", rec.Code)
		}
		if got := rec.Header().Get("Location"); got != "/login?next=%2F" {
			t.Errorf("Location %q, want the login page with the path to come back to", got)
		}
	})

	t.Run("a write without a session", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/jobs", nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("status %d, want 401", rec.Code)
		}
		if got := strings.TrimSpace(rec.Body.String()); got != say.ErrSession {
			t.Errorf("body %q, want %q", got, say.ErrSession)
		}
	})

	t.Run("the event stream without a session", func(t *testing.T) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/events", nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("status %d, want 401", rec.Code)
		}
	})

	t.Run("a session of another epoch", func(t *testing.T) {
		for _, epoch := range []int64{2, 4} {
			rec := httptest.NewRecorder()
			s.Issue(rec, "alice", epoch)
			req := httptest.NewRequest("GET", "/", nil)
			req.Header.Set("Accept", "text/html")
			req.AddCookie(cookieOf(rec, "sudr"))
			out := httptest.NewRecorder()
			h.ServeHTTP(out, req)
			if out.Code != http.StatusSeeOther {
				t.Errorf("the epoch %d answered %d, want 303", epoch, out.Code)
			}
		}
	})

	t.Run("a session", func(t *testing.T) {
		rec := httptest.NewRecorder()
		s.Issue(rec, "alice", 3)
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(cookieOf(rec, "sudr"))
		out := httptest.NewRecorder()
		h.ServeHTTP(out, req)
		if out.Code != http.StatusOK {
			t.Fatalf("status %d, want 200", out.Code)
		}
		if got := out.Body.String(); got != "alice" {
			t.Errorf("the handler saw %q, want alice", got)
		}
	})
}

// The sign-in goes to the provider, comes back with a code and says who the
// provider says the person is.
func TestSignInFlow(t *testing.T) {
	f := newProvider(t, "dev", "dev-secret", "alice", "Alice Example")
	app, _ := newApp(t, f)
	client := noRedirect(app.Client())

	rec := doGet(t, client, app.URL+"/login/provider")
	if rec.StatusCode != http.StatusFound {
		t.Fatalf("the login answered %d, want 302", rec.StatusCode)
	}
	address, err := url.Parse(rec.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if address.Path != "/authorize" {
		t.Errorf("the login goes to %q, want /authorize", address.Path)
	}
	query := address.Query()
	for name, want := range map[string]string{
		"response_type":         "code",
		"client_id":             "dev",
		"redirect_uri":          app.URL + "/auth/callback",
		"scope":                 "openid profile",
		"code_challenge_method": "S256",
	} {
		if got := query.Get(name); got != want {
			t.Errorf("the login carries %s = %q, want %q", name, got, want)
		}
	}
	if query.Get("state") == "" {
		t.Error("the login carries no state")
	}
	if query.Get("code_challenge") == "" {
		t.Error("the login carries no code_challenge")
	}
	login := responseCookie(rec, "sudr-login")
	if login == nil {
		t.Fatalf("the login sets no cookie: %v", rec.Cookies())
	}

	back := doGet(t, client, rec.Header.Get("Location"))
	if back.StatusCode != http.StatusFound {
		t.Fatalf("the provider answered %d, want 302", back.StatusCode)
	}
	callback, err := url.Parse(back.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if callback.Path != "/auth/callback" {
		t.Errorf("the provider sends the browser to %q, want /auth/callback", callback.Path)
	}
	if callback.Query().Get("code") == "" {
		t.Error("the provider sends no code")
	}

	req, err := http.NewRequest("GET", back.Header.Get("Location"), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(login)
	answer, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if answer.StatusCode != http.StatusSeeOther {
		t.Fatalf("the callback answered %d, want 303", answer.StatusCode)
	}
	if got := answer.Header.Get("Location"); got != "/" {
		t.Errorf("the callback sends the browser to %q, want /", got)
	}
	// The cookie of the sign-in is used once and cleared.
	cleared := responseCookie(answer, "sudr-login")
	if cleared == nil {
		t.Fatalf("the callback clears no cookie: %v", answer.Cookies())
	}
	if cleared.Value != "" || cleared.MaxAge >= 0 {
		t.Errorf("the cookie of the sign-in is not cleared: %+v", cleared)
	}

	f.mu.Lock()
	auth, verifier, challenge := f.auth, f.verifier, f.challenge
	f.mu.Unlock()
	if !strings.HasPrefix(auth, "Basic ") {
		t.Errorf("the token request carried %q, want Basic authentication", auth)
	}
	id, secret, ok := parseBasic(auth)
	if !ok || id != "dev" || secret != "dev-secret" {
		t.Errorf("the client authentication is %q and %q, want dev and dev-secret", id, secret)
	}
	if verifier == "" {
		t.Fatal("the token request carried no code_verifier")
	}
	if got := challengeOf(verifier); got != challenge {
		t.Errorf("the code_verifier hashes to %q, want the challenge %q", got, challenge)
	}
}

// The dance says who the provider says the person is: the name is the
// identity, the display name is what the interface shows.
func TestTheSignInNamesThePerson(t *testing.T) {
	f := newProvider(t, "dev", "dev-secret", "alice", "Alice Example")
	app, oidc := newApp(t, f)
	client := noRedirect(app.Client())

	callback, login := signIn(t, client, app.URL)
	req, err := http.NewRequest("GET", callback, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(login)
	id, err := oidc.Finish(httptest.NewRecorder(), req)
	if err != nil {
		t.Fatalf("the dance did not finish: %v", err)
	}
	if id.Provider != "alice" {
		t.Errorf("the provider's name is %q, want alice", id.Provider)
	}
	if id.Display != "Alice Example" {
		t.Errorf("the display name is %q, want Alice Example", id.Display)
	}
	if id.Link {
		t.Error("the dance is a link")
	}
}

// A provider that sends no name claim sends no display name either.
func TestTheSignInWithoutAName(t *testing.T) {
	f := newProvider(t, "dev", "dev-secret", "alice", "")
	app, oidc := newApp(t, f)
	client := noRedirect(app.Client())

	callback, login := signIn(t, client, app.URL)
	req, err := http.NewRequest("GET", callback, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(login)
	rec := httptest.NewRecorder()
	id, err := oidc.Finish(rec, req)
	if err != nil {
		t.Fatalf("the dance did not finish: %v", err)
	}
	if id.Provider != "alice" {
		t.Errorf("the provider's name is %q, want alice", id.Provider)
	}
	if id.Display != "" {
		t.Errorf("the display name is %q, want none", id.Display)
	}
}

// The link of the house's sign-in rides in the cookie of the sign-in, so
// that the address the provider sends the browser back to does not change.
func TestTheLinkRidesInTheCookie(t *testing.T) {
	f := newProvider(t, "dev", "dev-secret", "alice", "Alice Example")
	app, oidc := newApp(t, f)
	client := noRedirect(app.Client())

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", app.URL+"/login/provider?next=/profile", nil)
	if err := oidc.Start(rec, req, true); err != nil {
		t.Fatalf("the dance could not begin: %v", err)
	}
	login := cookieOf(rec, "sudr-login")
	if login == nil {
		t.Fatalf("the login sets no cookie: %v", rec.Result().Cookies())
	}
	back := doGet(t, client, rec.Header().Get("Location"))
	callback, _ := url.Parse(back.Header.Get("Location"))

	call := httptest.NewRequest("GET", callback.String(), nil)
	call.AddCookie(login)
	id, err := oidc.Finish(httptest.NewRecorder(), call)
	if err != nil {
		t.Fatalf("the dance did not finish: %v", err)
	}
	if !id.Link {
		t.Error("the dance is not a link")
	}
	if id.Next != "/profile" {
		t.Errorf("the path to come back to is %q, want /profile", id.Next)
	}
}

// A sign-in that cannot be finished is an error, and the cookie of the
// sign-in is cleared all the same.
func TestSignInRefuses(t *testing.T) {
	f := newProvider(t, "dev", "dev-secret", "alice", "Alice Example")
	app, oidc := newApp(t, f)
	client := noRedirect(app.Client())

	t.Run("another state", func(t *testing.T) {
		callback, login := signIn(t, client, app.URL)
		other, err := url.Parse(callback)
		if err != nil {
			t.Fatal(err)
		}
		values := other.Query()
		values.Set("state", "a state of another sign-in")
		other.RawQuery = values.Encode()
		checkSignInRefused(t, oidc, other.String(), login)
	})

	t.Run("no login cookie", func(t *testing.T) {
		callback, _ := signIn(t, client, app.URL)
		checkSignInRefused(t, oidc, callback, nil)
	})

	t.Run("a token answer of 400", func(t *testing.T) {
		f.mu.Lock()
		f.failToken = true
		f.mu.Unlock()
		defer func() {
			f.mu.Lock()
			f.failToken = false
			f.mu.Unlock()
		}()
		callback, login := signIn(t, client, app.URL)
		checkSignInRefused(t, oidc, callback, login)
	})

	t.Run("a userinfo without a name", func(t *testing.T) {
		f.mu.Lock()
		f.noName = true
		f.mu.Unlock()
		defer func() {
			f.mu.Lock()
			f.noName = false
			f.mu.Unlock()
		}()
		callback, login := signIn(t, client, app.URL)
		checkSignInRefused(t, oidc, callback, login)
	})
}

// The path to come back to is only kept when it is a path of the site: a
// path that would send the browser to another site ends on the overview.
func TestSignInKeepsTheReturnPathInsideTheSite(t *testing.T) {
	f := newProvider(t, "dev", "dev-secret", "alice", "Alice Example")
	app, oidc := newApp(t, f)
	client := noRedirect(app.Client())

	for _, tc := range []struct {
		name, next, want string
	}{
		{"a path of the site", "/settings", "/settings"},
		{"another site", "//evil.example", "/"},
		{"a backslash", "/\\evil.example", "/"},
		{"a tab", "/%09/evil.example", "/"},
		{"a whole address", "https://evil.example/", "/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callback, login := signInAt(t, client, app.URL+"/login/provider?next="+tc.next)
			req, err := http.NewRequest("GET", callback, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(login)
			id, err := oidc.Finish(httptest.NewRecorder(), req)
			if err != nil {
				t.Fatalf("the dance did not finish: %v", err)
			}
			if id.Next != tc.want {
				t.Errorf("the path to come back to is %q, want %q", id.Next, tc.want)
			}
		})
	}
}

// checkSignInRefused holds the answer of a sign-in that could not be
// finished.
func checkSignInRefused(t *testing.T, oidc *OIDC, address string, login *http.Cookie) {
	t.Helper()
	req, err := http.NewRequest("GET", address, nil)
	if err != nil {
		t.Fatal(err)
	}
	if login != nil {
		req.AddCookie(login)
	}
	rec := httptest.NewRecorder()
	if _, err := oidc.Finish(rec, req); err == nil {
		t.Fatal("the sign-in was finished")
	}
	// The cookie of the sign-in is cleared all the same: the sign-in is
	// dead.
	c := cookieOf(rec, "sudr-login")
	if c == nil {
		t.Fatal("the sign-in clears no cookie")
	}
	if c.Value != "" || c.MaxAge >= 0 {
		t.Errorf("the cookie of the sign-in is not cleared: %+v", c)
	}
}

// signIn walks the sign-in as far as the callback and gives the address of the
// callback with the login cookie that belongs to it.
func signIn(t *testing.T, client *http.Client, base string) (string, *http.Cookie) {
	t.Helper()
	return signInAt(t, client, base+"/login/provider")
}

// signInAt walks the sign-in from the address of the login page and gives the
// address of the callback with the login cookie that belongs to it.
func signInAt(t *testing.T, client *http.Client, address string) (string, *http.Cookie) {
	t.Helper()
	rec := doGet(t, client, address)
	if rec.StatusCode != http.StatusFound {
		t.Fatalf("the login answered %d, want 302", rec.StatusCode)
	}
	login := responseCookie(rec, "sudr-login")
	if login == nil {
		t.Fatalf("the login sets no cookie: %v", rec.Cookies())
	}
	back := doGet(t, client, rec.Header.Get("Location"))
	if back.StatusCode != http.StatusFound {
		t.Fatalf("the provider answered %d, want 302", back.StatusCode)
	}
	return back.Header.Get("Location"), login
}

// callCallback calls the callback with the login cookie and gives the answer.
func callCallback(t *testing.T, client *http.Client, address string, login *http.Cookie) *http.Response {
	t.Helper()
	req, err := http.NewRequest("GET", address, nil)
	if err != nil {
		t.Fatal(err)
	}
	if login != nil {
		req.AddCookie(login)
	}
	answer, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

// doGet sends a request and gives the answer back.
func doGet(t *testing.T, client *http.Client, address string) *http.Response {
	t.Helper()
	req, err := http.NewRequest("GET", address, nil)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

// noRedirect makes a client that follows no redirect, so that every step of
// the sign-in can be looked at.
func noRedirect(client *http.Client) *http.Client {
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client
}

// parseBasic takes the name and the secret out of a Basic authentication.
func parseBasic(header string) (string, string, bool) {
	first, second, ok := strings.Cut(header, " ")
	if !ok || first != "Basic" {
		return "", "", false
	}
	data, err := base64.StdEncoding.DecodeString(second)
	if err != nil {
		return "", "", false
	}
	name, secret, ok := strings.Cut(string(data), ":")
	return name, secret, ok
}

// challengeOf is the PKCE challenge of a verifier, computed here and not with
// the library, so that the test does not check the library with itself.
func challengeOf(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// provider is the identity provider of the tests: the fake behind a server,
// with what it saw recorded and two ways to answer wrong.
type provider struct {
	server *httptest.Server

	mu        sync.Mutex
	auth      string
	verifier  string
	challenge string
	failToken bool
	noName    bool
}

// newProvider starts the fake provider behind a server.
func newProvider(t *testing.T, clientID, secret, username, name string) *provider {
	t.Helper()
	p := &provider{}
	var handler atomic.Value
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.serve(handler.Load().(http.Handler), w, r)
	}))
	t.Cleanup(p.server.Close)
	handler.Store(fakeidp.New(p.server.URL, clientID, secret, username, name))
	return p
}

// serve lets the fake answer, unless the test wants it to answer wrong.
func (p *provider) serve(h http.Handler, w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	switch {
	case r.URL.Path == "/token" && p.failToken:
		p.mu.Unlock()
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	case r.URL.Path == "/userinfo" && p.noName:
		p.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"sub":"alice"}`))
		return
	}
	if r.URL.Path == "/token" {
		p.auth = r.Header.Get("Authorization")
		p.verifier = r.PostFormValue("code_verifier")
	}
	if r.URL.Path == "/authorize" {
		p.challenge = r.URL.Query().Get("code_challenge")
	}
	p.mu.Unlock()
	h.ServeHTTP(w, r)
}

// app is the sign-in of the tests: the handler behind a server.
//
// The callback is the one of the web layer: the dance is finished, the
// person gets a session and the browser goes on. What the web layer does
// with the identity is not the business of this package.
func newApp(t *testing.T, f *provider) (*httptest.Server, *OIDC) {
	t.Helper()
	oidc := &OIDC{
		Issuer:       f.server.URL,
		ClientID:     "dev",
		ClientSecret: "dev-secret",
		HTTP:         f.server.Client(),
		Sessions:     testSessions(),
	}
	var handler atomic.Value
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.Load().(http.Handler).ServeHTTP(w, r)
	}))
	t.Cleanup(app.Close)
	oidc.RedirectURL = app.URL + "/auth/callback"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login/provider", func(w http.ResponseWriter, r *http.Request) {
		if err := oidc.Start(w, r, false); err != nil {
			http.Error(w, "the dance could not begin", http.StatusBadGateway)
		}
	})
	mux.HandleFunc("GET /auth/callback", func(w http.ResponseWriter, r *http.Request) {
		id, err := oidc.Finish(w, r)
		if err != nil {
			http.Error(w, "the sign-in could not be finished", http.StatusBadRequest)
			return
		}
		oidc.Sessions.Issue(w, id.Provider, 0)
		http.Redirect(w, r, id.Next, http.StatusSeeOther)
	})
	handler.Store(mux)
	return app, oidc
}
