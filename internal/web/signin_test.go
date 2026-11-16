// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/auth/fakeidp"
	"github.com/nemesis398/sudr/internal/config"
	"github.com/nemesis398/sudr/internal/say"
	"github.com/nemesis398/sudr/internal/store"
)

// thePassword is the password of the accounts of the tests.
const thePassword = "the password of the house"

// storeWith makes a store with the accounts in it.
func storeWith(t *testing.T, accounts ...store.Account) *store.Store {
	t.Helper()
	st, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	for _, a := range accounts {
		if a.PasswordHash == "" {
			hash, err := auth.HashPassword(thePassword)
			if err != nil {
				t.Fatal(err)
			}
			a.PasswordHash = hash
		}
		if _, err := st.MakeAccount(context.Background(), a); err != nil {
			t.Fatalf("make the account %s: %v", a.Username, err)
		}
	}
	return st
}

// localServer is a server without a provider: the accounts of the house have
// their own passwords (spec §3.2).
func localServer(t *testing.T, st *store.Store) *Server {
	t.Helper()
	return New(config.Config{
		Listen:    "192.0.2.10:8090",
		PublicURL: "https://transcribe.example.com",
		StateDir:  "/var/lib/sudr",
		Instances: []string{"http://127.0.0.1:8081"},
	}, Deps{
		Store:    st,
		Token:    testToken,
		Sessions: testSessions(),
	})
}

// providerServer is a server with a provider behind a server, so that the
// whole dance can be walked.
func providerServer(t *testing.T, st *store.Store, username, name string) (*Server, *httptest.Server) {
	t.Helper()
	// The provider has to know its own address, and it only has one after
	// the server is started, so the handler is put in after the start.
	var handler atomic.Value
	fake := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.Load().(http.Handler).ServeHTTP(w, r)
	}))
	issuer := "http://" + fake.Listener.Addr().String()
	handler.Store(fakeidp.New(issuer, "dev", "dev-secret", username, name))
	fake.Start()
	t.Cleanup(fake.Close)

	srv := New(config.Config{
		Listen:    "192.0.2.10:8090",
		PublicURL: "https://transcribe.example.com",
		StateDir:  "/var/lib/sudr",
		Instances: []string{"http://127.0.0.1:8081"},
	}, Deps{
		Store:    st,
		Token:    testToken,
		Sessions: testSessions(),
		OIDC: &auth.OIDC{
			Issuer:       issuer,
			ClientID:     "dev",
			ClientSecret: "dev-secret",
			RedirectURL:  "https://transcribe.example.com/auth/callback",
			HTTP:         fake.Client(),
			Sessions:     testSessions(),
		},
	})
	return srv, fake
}

// post sends a form to h and gives the answer back.
func post(h http.Handler, path, host string, form url.Values) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Host = host
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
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

// dance walks the provider's dance and gives the answer of the callback.
//
// The steps are made by hand, because the guard of the service wants the
// site's own host and the fake provider has no guard.
func dance(t *testing.T, h http.Handler, fake *httptest.Server, path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	start := do(h, "GET", path, testHost, nil, cookies...)
	if start.Code != http.StatusFound {
		t.Fatalf("%s answered %d, want 302", path, start.Code)
	}
	address, err := url.Parse(start.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	login := cookieOf(start, "sudr-login")
	if login == nil {
		t.Fatalf("%s sets no cookie: %v", path, start.Result().Cookies())
	}
	back := do(fake.Config.Handler, "GET", address.RequestURI(), testHost, nil)
	if back.Code != http.StatusFound {
		t.Fatalf("the provider answered %d, want 302", back.Code)
	}
	callback, err := url.Parse(back.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	// The browser keeps its own cookies across the dance: the cookie of the
	// sign-in and, in a link, the session of the reader.
	all := append([]*http.Cookie{}, cookies...)
	all = append(all, login)
	return do(h, "GET", callback.RequestURI(), testHost, nil, all...)
}

// The password signs a person in, and the browser lands on the path it came
// for.
func TestThePasswordSignsIn(t *testing.T) {
	st := storeWith(t, store.Account{Username: "alice", DisplayName: "Alice Example"})
	h := localServer(t, st).Handler()

	rec := post(h, "/signin", testHost, url.Values{
		"username": {"alice"},
		"password": {thePassword},
		"next":     {"/settings"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status %d, want 303: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Location"); got != "/settings" {
		t.Errorf("the browser goes to %q, want /settings", got)
	}
	session := cookieOf(rec, "sudr")
	if session == nil {
		t.Fatalf("the sign-in sets no session: %v", rec.Result().Cookies())
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(session)
	person, ok := testSessions().Read(req)
	if !ok {
		t.Fatal("the session was refused")
	}
	if person != "alice" {
		t.Errorf("the session holds %q, want alice", person)
	}
}

// A wrong password and a name that is no account answer the same sentence,
// so that the answer tells nothing about which names are real.
func TestTheWrongPasswordSaysTheSame(t *testing.T) {
	st := storeWith(t, store.Account{Username: "alice", DisplayName: "Alice Example"})
	h := localServer(t, st).Handler()

	wrong := post(h, "/signin", testHost, url.Values{
		"username": {"alice"},
		"password": {"not the password"},
	})
	unknown := post(h, "/signin", testHost, url.Values{
		"username": {"carol"},
		"password": {"not the password"},
	})
	if wrong.Code != http.StatusUnauthorized || unknown.Code != http.StatusUnauthorized {
		t.Errorf("the answers are %d and %d, want 401", wrong.Code, unknown.Code)
	}
	if wrong.Body.String() != unknown.Body.String() {
		t.Errorf("the answers differ:\n%s\n%s", wrong.Body.String(), unknown.Body.String())
	}
	if !strings.Contains(wrong.Body.String(), say.ErrSignInWrong) {
		t.Errorf("the answer lacks %q", say.ErrSignInWrong)
	}
	if cookieOf(wrong, "sudr") != nil {
		t.Error("the wrong password leaves a session behind")
	}
}

// An account that is switched off cannot come in, and answers like a wrong
// password does.
func TestTheSwitchedOffAccountCannotSignIn(t *testing.T) {
	st := storeWith(t, store.Account{Username: "alice", DisplayName: "Alice Example", IsDisabled: true})
	h := localServer(t, st).Handler()

	rec := post(h, "/signin", testHost, url.Values{
		"username": {"alice"},
		"password": {thePassword},
	})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("status %d, want 401", rec.Code)
	}
	if cookieOf(rec, "sudr") != nil {
		t.Error("the switched-off account leaves a session behind")
	}
}

// The provider's sign-in finds the account that carries the provider's name,
// and makes one when there is none.
func TestTheProviderMakesTheAccount(t *testing.T) {
	st := storeWith(t)
	srv, fake := providerServer(t, st, "alice", "Alice Example")
	h := srv.Handler()

	rec := dance(t, h, fake, "/login/provider")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status %d, want 303: %s", rec.Code, rec.Body.String())
	}
	account, ok, err := st.Account(context.Background(), "alice")
	if err != nil || !ok {
		t.Fatalf("the account was not made: ok=%v err=%v", ok, err)
	}
	if account.DisplayName != "Alice Example" {
		t.Errorf("the display name is %q, want Alice Example", account.DisplayName)
	}
	if account.ProviderName != "alice" {
		t.Errorf("the provider's name is %q, want alice", account.ProviderName)
	}
	session := cookieOf(rec, "sudr")
	if session == nil {
		t.Fatalf("the sign-in sets no session: %v", rec.Result().Cookies())
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(session)
	person, ok := testSessions().Read(req)
	if !ok {
		t.Fatal("the session was refused")
	}
	if person != "alice" {
		t.Errorf("the session holds %q, want alice", person)
	}
}

// The provider's sign-in finds the account that carries the provider's name
// and does not make a second one.
func TestTheProviderFindsTheAccount(t *testing.T) {
	st := storeWith(t)
	srv, fake := providerServer(t, st, "alice", "Alice Example")
	h := srv.Handler()

	dance(t, h, fake, "/login/provider")
	dance(t, h, fake, "/login/provider")

	list, err := st.ListAccounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Errorf("the household holds %d accounts, want 1", len(list))
	}
}

// A provider that names itself like an account of the house does not get that
// account: the sign-in is refused and the local account keeps its password.
func TestTheProviderDoesNotTakeOverALocalAccount(t *testing.T) {
	st := storeWith(t, store.Account{Username: "alice", DisplayName: "Alice Example"})
	srv, fake := providerServer(t, st, "alice", "Alice Example")
	h := srv.Handler()

	rec := dance(t, h, fake, "/login/provider")
	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "alice") {
		t.Errorf("the answer does not name the account: %s", rec.Body.String())
	}
	if cookieOf(rec, "sudr") != nil {
		t.Error("the refused sign-in leaves a session behind")
	}

	// The local account is still there, with its password.
	account, ok, err := st.Account(context.Background(), "alice")
	if err != nil || !ok {
		t.Fatalf("the local account is gone: ok=%v err=%v", ok, err)
	}
	if account.ProviderName != "" {
		t.Errorf("the local account carries the provider's name %q", account.ProviderName)
	}
	if !auth.CheckPassword(account.PasswordHash, thePassword) {
		t.Error("the local account lost its password")
	}
}

// The first-run page is offered when there is no provider and no account,
// and it makes the first account, which is the admin.
func TestTheFirstAccountIsMade(t *testing.T) {
	st := storeWith(t)
	h := localServer(t, st).Handler()

	page := do(h, "GET", "/login", testHost, nil)
	if page.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", page.Code)
	}
	if !strings.Contains(page.Body.String(), "/signin/first") {
		t.Errorf("the page does not offer the first account: %s", page.Body.String())
	}

	rec := post(h, "/signin/first", testHost, url.Values{
		"username": {"alice"},
		"password": {thePassword},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status %d, want 303: %s", rec.Code, rec.Body.String())
	}
	account, ok, err := st.Account(context.Background(), "alice")
	if err != nil || !ok {
		t.Fatalf("the account was not made: ok=%v err=%v", ok, err)
	}
	if !account.IsAdmin {
		t.Error("the first account is not an admin")
	}
	if !auth.CheckPassword(account.PasswordHash, thePassword) {
		t.Error("the account has no password")
	}

	// The second attempt is refused: the first account is the only one the
	// first-run page may make.
	second := post(h, "/signin/first", testHost, url.Values{
		"username": {"carol"},
		"password": {thePassword},
	})
	if second.Code != http.StatusConflict {
		t.Errorf("the second first account answered %d, want 409", second.Code)
	}
	list, err := st.ListAccounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Errorf("the household holds %d accounts, want 1", len(list))
	}
}

// The first-run page is not offered when there is a provider: the provider's
// policy is the door, and the page would be a way around it.
func TestTheFirstRunPageNeedsNoProvider(t *testing.T) {
	st := storeWith(t)
	srv, _ := providerServer(t, st, "alice", "Alice Example")
	h := srv.Handler()

	page := do(h, "GET", "/login", testHost, nil)
	if page.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", page.Code)
	}
	if strings.Contains(page.Body.String(), "/signin/first") {
		t.Errorf("the page offers the first account: %s", page.Body.String())
	}
	rec := post(h, "/signin/first", testHost, url.Values{
		"username": {"alice"},
		"password": {thePassword},
	})
	if rec.Code != http.StatusNotFound {
		t.Errorf("the first-run page answered %d, want 404", rec.Code)
	}
}

// The link writes the provider's name onto the account that is signed in.
func TestTheLinkPutsTheProviderOnTheAccount(t *testing.T) {
	st := storeWith(t, store.Account{Username: "bob", DisplayName: "Bob"})
	srv, fake := providerServer(t, st, "alice", "Alice Example")
	h := srv.Handler()

	// The account of the link is the one that is signed in.
	rec := httptest.NewRecorder()
	testSessions().Issue(rec, "bob")
	session := cookieOf(rec, "sudr")

	answer := dance(t, h, fake, "/profile/link?next=/profile", session)
	if answer.Code != http.StatusSeeOther {
		t.Fatalf("status %d, want 303: %s", answer.Code, answer.Body.String())
	}
	account, ok, err := st.Account(context.Background(), "bob")
	if err != nil || !ok {
		t.Fatalf("the account is not there: ok=%v err=%v", ok, err)
	}
	if account.ProviderName != "alice" {
		t.Errorf("the provider's name is %q, want alice", account.ProviderName)
	}
}

// The link refuses when the provider's name is already on another account:
// two accounts are never merged.
func TestTheLinkRefusesAnotherAccount(t *testing.T) {
	st := storeWith(t,
		store.Account{Username: "carol", ProviderName: "alice"},
		store.Account{Username: "bob", DisplayName: "Bob"},
	)
	srv, fake := providerServer(t, st, "alice", "Alice Example")
	h := srv.Handler()

	rec := httptest.NewRecorder()
	testSessions().Issue(rec, "bob")
	session := cookieOf(rec, "sudr")

	answer := dance(t, h, fake, "/profile/link?next=/profile", session)
	if answer.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409: %s", answer.Code, answer.Body.String())
	}
	if !strings.Contains(answer.Body.String(), "is already on another account") {
		t.Errorf("the answer lacks %q", say.ErrProviderTaken)
	}
}

// The sign-out ends the session and says so.
func TestTheSignOutEndsTheSession(t *testing.T) {
	st := storeWith(t)
	h := localServer(t, st).Handler()

	rec := httptest.NewRecorder()
	testSessions().Issue(rec, "alice")
	session := cookieOf(rec, "sudr")

	answer := do(h, "POST", "/logout", testHost, map[string]string{"X-Sudr-Token": testToken}, session)
	if answer.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", answer.Code)
	}
	if got := answer.Body.String(); !strings.Contains(got, say.SignedOut) {
		t.Errorf("the answer lacks %q", say.SignedOut)
	}
	cleared := cookieOf(answer, "sudr")
	if cleared == nil {
		t.Fatal("the sign-out clears no cookie")
	}
	if cleared.Value != "" || cleared.MaxAge >= 0 {
		t.Errorf("the cookie is not cleared: %+v", cleared)
	}
}

// The sign-in page shows the two doors, and it carries no token: the token
// reaches the browser through the layout of a page that has a session.
func TestTheSignInPageHasNoToken(t *testing.T) {
	st := storeWith(t, store.Account{Username: "alice", DisplayName: "Alice Example"})
	srv, _ := providerServer(t, st, "alice", "Alice Example")
	h := srv.Handler()

	rec := do(h, "GET", "/login", testHost, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<!doctype html>", "súðr",
		"/signin", "/login/provider",
		say.SignInTitle, say.SignInUser, say.SignInPassword, "sign in with the house",
		"/static/sudr.css",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(body, "sudr-token") {
		t.Error("the sign-in page carries a token")
	}
}

// The configuration names the first admins: the flag is set when the account
// is made, and only then.
func TestTheConfigurationNamesTheFirstAdmins(t *testing.T) {
	st := storeWith(t)
	srv, fake := providerServer(t, st, "alice", "Alice Example")
	srv.cfg.Admins = []string{"alice"}
	h := srv.Handler()

	dance(t, h, fake, "/login/provider")
	account, ok, err := st.Account(context.Background(), "alice")
	if err != nil || !ok {
		t.Fatalf("the account was not made: ok=%v err=%v", ok, err)
	}
	if !account.IsAdmin {
		t.Error("the account is not an admin")
	}

	// An account that the configuration does not name is not one.
	other := storeWith(t)
	srv2, fake2 := providerServer(t, other, "bob", "Bob")
	srv2.cfg.Admins = []string{"alice"}
	dance(t, srv2.Handler(), fake2, "/login/provider")
	account, ok, err = other.Account(context.Background(), "bob")
	if err != nil || !ok {
		t.Fatalf("the account was not made: ok=%v err=%v", ok, err)
	}
	if account.IsAdmin {
		t.Error("the account is an admin, and the configuration does not name it")
	}
}

// A switched-off account cannot come in through the provider either.
func TestTheSwitchedOffAccountCannotSignInWithTheProvider(t *testing.T) {
	st := storeWith(t, store.Account{
		Username:     "alice",
		DisplayName:  "Alice Example",
		ProviderName: "alice",
		IsDisabled:   true,
	})
	srv, fake := providerServer(t, st, "alice", "Alice Example")
	h := srv.Handler()

	rec := dance(t, h, fake, "/login/provider")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("the sign-in answered %d, want 401: %s", rec.Code, rec.Body.String())
	}
	if cookieOf(rec, "sudr") != nil {
		t.Error("the switched-off account leaves a session behind")
	}
}
