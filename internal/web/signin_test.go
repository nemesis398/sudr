// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/auth/fakeidp"
	"github.com/nemesis398/sudr/internal/config"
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
// their own passwords.
func localServer(t *testing.T, st *store.Store) *Server {
	t.Helper()
	return New(testConfig(t, config.Config{
		Listen:    "192.0.2.10:8090",
		PublicURL: "https://transcribe.example.com",
		StateDir:  "/var/lib/sudr",
		Instances: []string{"http://127.0.0.1:8081"},
	}), Deps{
		Store:    st,
		Queue:    idleQueue(st),
		Token:    testToken,
		Sessions: testSessions(),
	})
}

// providerServer is a server with a provider behind a server, so that the
// whole flow can be walked.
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

	srv := New(testConfig(t, config.Config{
		Listen:    "192.0.2.10:8090",
		PublicURL: "https://transcribe.example.com",
		StateDir:  "/var/lib/sudr",
		Instances: []string{"http://127.0.0.1:8081"},
	}), Deps{
		Store:    st,
		Queue:    idleQueue(st),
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

// dance walks the provider's flow and gives the answer of the callback.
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
	// The browser keeps its own cookies across the flow: the cookie of the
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
	person, _, ok := testSessions().Read(req)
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
	// The refusal is red.
	if !strings.Contains(wrong.Body.String(), `<p class="msg bad">`+signInWrongText) {
		t.Errorf("the answer lacks %q in red", signInWrongText)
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
	person, _, ok := testSessions().Read(req)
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

// A refusal of the first-run page keeps the form of the first-run page, so
// that the person who typed a bad name posts the next try to the same door.
func TestTheFirstRunRefusalKeepsItsForm(t *testing.T) {
	h := localServer(t, storeWith(t)).Handler()

	rec := post(h, "/signin/first", testHost, url.Values{
		"username": {"..."},
		"password": {thePassword},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `action="/signin/first"`) {
		t.Errorf("the refusal does not post to the first-run door: %s", body)
	}
	if strings.Contains(body, `action="/signin"`) {
		t.Errorf("the refusal carries the form of the ordinary sign-in: %s", body)
	}
	if !strings.Contains(body, "make the account") {
		t.Errorf("the refusal lacks the first-run button %q", "make the account")
	}
}

// A refusal of the first-run door because an account exists already (a lost
// race, a stale tab) carries the ordinary sign-in form: the first-run form
// could only be refused again.
func TestTheFirstRunRefusalOfASecondAccountOffersTheSignIn(t *testing.T) {
	h := localServer(t, storeWith(t, store.Account{Username: "alice", DisplayName: "Alice"})).Handler()

	rec := post(h, "/signin/first", testHost, url.Values{
		"username": {"carol"},
		"password": {thePassword},
	})
	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `action="/signin"`) {
		t.Errorf("the refusal does not offer the ordinary sign-in: %s", body)
	}
	if strings.Contains(body, `action="/signin/first"`) {
		t.Errorf("the refusal offers the first-run form again: %s", body)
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
	testSessions().Issue(rec, "bob", 0)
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
	testSessions().Issue(rec, "bob", 0)
	session := cookieOf(rec, "sudr")

	answer := dance(t, h, fake, "/profile/link?next=/profile", session)
	if answer.Code != http.StatusConflict {
		t.Fatalf("status %d, want 409: %s", answer.Code, answer.Body.String())
	}
	if !strings.Contains(answer.Body.String(), "is already on another account") {
		t.Errorf("the answer lacks %q", providerTakenText)
	}
}

// The sign-out ends the session and says so.
func TestTheSignOutEndsTheSession(t *testing.T) {
	st := storeWith(t, store.Account{Username: "alice", DisplayName: "Alice Example"})
	h := localServer(t, st).Handler()

	rec := httptest.NewRecorder()
	testSessions().Issue(rec, "alice", 0)
	session := cookieOf(rec, "sudr")

	answer := do(h, "POST", "/logout", testHost, map[string]string{"X-Sudr-Token": testToken}, session)
	if answer.Code != http.StatusOK {
		t.Fatalf("status %d, want 200", answer.Code)
	}
	if got := answer.Body.String(); !strings.Contains(got, signedOutText) {
		t.Errorf("the answer lacks %q", signedOutText)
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
		"sign in", "username", "password", "sign in with the house",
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

// signIn signs a person in with the password and gives the session cookie
// the sign-in wrote.
func signIn(t *testing.T, h http.Handler, username string) *http.Cookie {
	t.Helper()
	rec := post(h, "/signin", testHost, url.Values{
		"username": {username},
		"password": {thePassword},
		"next":     {"/"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("the sign-in of %s answered %d, want 303: %s", username, rec.Code, rec.Body.String())
	}
	c := cookieOf(rec, "sudr")
	if c == nil {
		t.Fatalf("the sign-in of %s wrote no session", username)
	}
	return c
}

// write sends a form the way a page sends it: with the token and the
// session.
func write(h http.Handler, path string, form url.Values, session *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Host = testHost
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Sudr-Token", testToken)
	req.AddCookie(session)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// page asks for a page the way a browser does, with a session.
func page(h http.Handler, path string, session *http.Cookie) *httptest.ResponseRecorder {
	return do(h, "GET", path, testHost, map[string]string{"Accept": "text/html"}, session)
}

// wantSignIn checks that the answer sends the reader to the sign-in.
func wantSignIn(t *testing.T, rec *httptest.ResponseRecorder, what string) {
	t.Helper()
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("%s answered %d, want 303 to the sign-in: %s", what, rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Location"); !strings.HasPrefix(got, "/login?next=") {
		t.Errorf("%s leads to %q, want the sign-in", what, got)
	}
}

// An account that is switched off loses the session it has, at once and not
// when the cookie runs out.
func TestASwitchedOffAccountLosesItsSession(t *testing.T) {
	ctx := context.Background()
	st := storeWith(t,
		store.Account{Username: "alice", DisplayName: "Alice Example", IsAdmin: true},
		store.Account{Username: "bob", DisplayName: "Bob", IsAdmin: true},
	)
	h := localServer(t, st).Handler()
	alice := signIn(t, h, "alice")
	if rec := page(h, "/profile", alice); rec.Code != http.StatusOK {
		t.Fatalf("the profile answered %d before the switch, want 200", rec.Code)
	}

	if err := st.SetDisabled(ctx, "alice", true); err != nil {
		t.Fatal(err)
	}
	wantSignIn(t, page(h, "/profile", alice), "the profile of a switched-off account")
	if rec := page(h, "/admin", alice); rec.Code != http.StatusSeeOther && rec.Code != http.StatusForbidden {
		t.Errorf("the panel answered %d to a switched-off admin, want 303 or 403", rec.Code)
	}
	if rec := do(h, "GET", "/events", testHost, nil, alice); rec.Code != http.StatusUnauthorized {
		t.Errorf("the event stream answered %d to a switched-off account, want 401", rec.Code)
	}

	// Switched off through the panel and let in again, the old session
	// stays ended: it was signed before the switch.
	if err := st.SetDisabled(ctx, "alice", false); err != nil {
		t.Fatal(err)
	}
	alice = signIn(t, h, "alice")
	bob := signIn(t, h, "bob")
	if rec := write(h, "/admin/account/alice/disable", url.Values{"disabled": {"on"}}, bob); rec.Code != http.StatusOK {
		t.Fatalf("the switch answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if rec := write(h, "/admin/account/alice/disable", url.Values{}, bob); rec.Code != http.StatusOK {
		t.Fatalf("the switch back answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	wantSignIn(t, page(h, "/profile", alice), "the profile with a session from before the switch")
}

// An admin who is switched off is no admin, even where the session gate is
// not in front.
func TestASwitchedOffAdminIsNoAdmin(t *testing.T) {
	w := adminWorld(t)
	if err := w.store.SetDisabled(context.Background(), "alice", true); err != nil {
		t.Fatal(err)
	}
	if rec := w.get(t, "/admin"); rec.Code != http.StatusForbidden {
		t.Errorf("the panel answered %d to a switched-off admin, want 403", rec.Code)
	}
}

// The sign-out ends every session of the person, on every device, and not
// only the cookie of the browser that signed out.
func TestTheSignOutEndsEverySession(t *testing.T) {
	st := storeWith(t, store.Account{Username: "alice", DisplayName: "Alice Example"})
	h := localServer(t, st).Handler()
	phone := signIn(t, h, "alice")
	laptop := signIn(t, h, "alice")

	if rec := write(h, "/logout", url.Values{}, phone); rec.Code != http.StatusOK {
		t.Fatalf("the sign-out answered %d, want 200", rec.Code)
	}
	wantSignIn(t, page(h, "/", laptop), "the overview on the other device")
	if rec := do(h, "GET", "/events", testHost, nil, laptop); rec.Code != http.StatusUnauthorized {
		t.Errorf("the event stream answered %d on the other device, want 401", rec.Code)
	}
	wantSignIn(t, page(h, "/", phone), "the overview with the cookie that signed out")

	// A new sign-in works again.
	if rec := page(h, "/", signIn(t, h, "alice")); rec.Code != http.StatusOK {
		t.Errorf("the overview after a new sign-in answered %d, want 200", rec.Code)
	}
}

// A new password ends the other sessions of the person. The session that
// set it goes on with a new cookie.
func TestANewPasswordEndsTheOtherSessions(t *testing.T) {
	st := storeWith(t,
		store.Account{Username: "alice", DisplayName: "Alice Example", IsAdmin: true},
		store.Account{Username: "bob", DisplayName: "Bob"},
	)
	h := localServer(t, st).Handler()
	phone := signIn(t, h, "alice")
	laptop := signIn(t, h, "alice")

	rec := write(h, "/profile/password", url.Values{
		"current":   {thePassword},
		"password":  {thePassword},
		"password2": {thePassword},
	}, phone)
	if rec.Code != http.StatusOK {
		t.Fatalf("the password answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	renewed := cookieOf(rec, "sudr")
	if renewed == nil || renewed.Value == "" {
		t.Fatal("the session that set the password got no new cookie")
	}
	wantSignIn(t, page(h, "/profile", laptop), "the profile on the other device")
	if rec := page(h, "/profile", renewed); rec.Code != http.StatusOK {
		t.Errorf("the profile with the new cookie answered %d, want 200", rec.Code)
	}

	// A password the admin gives ends the sessions of that person too.
	bob := signIn(t, h, "bob")
	if rec := write(h, "/admin/account/password", url.Values{
		"username": {"bob"},
		"password": {thePassword},
	}, renewed); rec.Code != http.StatusOK {
		t.Fatalf("the admin's password answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	wantSignIn(t, page(h, "/profile", bob), "the profile of bob after the admin's password")
	if rec := page(h, "/profile", renewed); rec.Code != http.StatusOK {
		t.Errorf("the admin's own session answered %d, want 200", rec.Code)
	}
}

// A cookie written before the sessions carried their epoch leads to the
// sign-in, and never to an error of the server.
func TestAnOldCookieLeadsToTheSignIn(t *testing.T) {
	st := storeWith(t, store.Account{Username: "alice", DisplayName: "Alice Example"})
	h := localServer(t, st).Handler()

	// The format of before: the person and the end of the session, behind
	// an HMAC over the first part.
	end := time.Now().Add(auth.SessionAge).Unix()
	first := base64.RawURLEncoding.EncodeToString([]byte("alice|" + strconv.FormatInt(end, 10)))
	mac := hmac.New(sha256.New, testSessions().Key)
	mac.Write([]byte(first))
	old := &http.Cookie{Name: "sudr", Value: first + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))}

	for _, path := range []string{"/", "/profile", "/admin"} {
		wantSignIn(t, page(h, path, old), path+" with an old cookie")
	}
	if rec := do(h, "GET", "/events", testHost, nil, old); rec.Code != http.StatusUnauthorized {
		t.Errorf("the event stream answered %d to an old cookie, want 401", rec.Code)
	}
}

// A stream of events that is already open ends with the sessions of its
// person: a tab on a lost device or of a switched-off account gets nothing
// more.
func TestAnOpenStreamEndsWithTheSessions(t *testing.T) {
	st := storeWith(t,
		store.Account{Username: "alice", DisplayName: "Alice Example"},
		store.Account{Username: "bob", DisplayName: "Bob", IsAdmin: true},
	)
	srv := New(testConfig(t, config.Config{
		Listen:    "192.0.2.10:8090",
		PublicURL: "https://transcribe.example.com",
		StateDir:  t.TempDir(),
		Instances: []string{"http://127.0.0.1:8081"},
	}), Deps{
		Store:    st,
		Queue:    idleQueue(st),
		Token:    testToken,
		Sessions: testSessions(),
		Hub:      NewHub(),
	})
	h := srv.Handler()
	live := httptest.NewServer(h)
	t.Cleanup(live.Close)
	bob := signIn(t, h, "bob")

	for _, tc := range []struct {
		name string
		end  func(alice *http.Cookie) *httptest.ResponseRecorder
	}{
		{"a new password", func(alice *http.Cookie) *httptest.ResponseRecorder {
			return write(h, "/profile/password", url.Values{
				"current":  {thePassword},
				"password": {thePassword}, "password2": {thePassword},
			}, alice)
		}},
		{"the admin's password", func(*http.Cookie) *httptest.ResponseRecorder {
			return write(h, "/admin/account/password", url.Values{
				"username": {"alice"}, "password": {thePassword},
			}, bob)
		}},
		{"the sign-out", func(alice *http.Cookie) *httptest.ResponseRecorder {
			return write(h, "/logout", url.Values{}, alice)
		}},
		{"the switch", func(*http.Cookie) *httptest.ResponseRecorder {
			return write(h, "/admin/account/alice/disable", url.Values{"disabled": {"on"}}, bob)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alice := signIn(t, h, "alice")
			s := openStream(t, live.Listener.Addr().String(), "/events?page=overview",
				"Cookie: "+alice.Name+"="+alice.Value, "Connection: close")
			if _, ok := s.next(t, 2*time.Second); !ok {
				t.Fatal("the stream sent nothing")
			}
			if rec := tc.end(alice); rec.Code != http.StatusOK {
				t.Fatalf("the change answered %d, want 200: %s", rec.Code, rec.Body.String())
			}
			if !s.ended(2 * time.Second) {
				t.Error("the stream is still open")
			}
		})
	}
}

// checks are the password checks the sign-in made while a test watched.
type checks struct {
	mu     sync.Mutex
	hashes []string
}

// count is how many checks were made.
func (c *checks) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.hashes)
}

// watchChecks swaps the password check for one that writes down every hash
// it is given, and puts the real one back when the test ends.
func watchChecks(t *testing.T) *checks {
	t.Helper()
	c := &checks{}
	real := checkPassword
	checkPassword = func(hash, password string) bool {
		c.mu.Lock()
		c.hashes = append(c.hashes, hash)
		c.mu.Unlock()
		return real(hash, password)
	}
	t.Cleanup(func() { checkPassword = real })
	return c
}

// wrongTry signs in with a wrong password.
func wrongTry(h http.Handler, name string) *httptest.ResponseRecorder {
	return post(h, "/signin", testHost, url.Values{
		"username": {name},
		"password": {"not the password"},
	})
}

// A locked name is refused before its password is checked, so that a locked
// name costs the server nothing and the reader learns at once to wait.
func TestALockedNameIsRefusedAtOnce(t *testing.T) {
	st := storeWith(t, store.Account{Username: "alice", DisplayName: "Alice Example"})
	h := localServer(t, st).Handler()
	for i := 0; i < auth.LockoutFailures; i++ {
		if rec := wrongTry(h, "alice"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("wrong try %d answered %d, want 401", i+1, rec.Code)
		}
	}

	c := watchChecks(t)
	rec := post(h, "/signin", testHost, url.Values{
		"username": {"alice"},
		"password": {thePassword},
	})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("the locked name answered %d, want 429", rec.Code)
	}
	if n := c.count(); n != 0 {
		t.Errorf("the locked name checked %d passwords, want none", n)
	}
	if !strings.Contains(rec.Body.String(), signInLockedText) {
		t.Errorf("the answer lacks %q", signInLockedText)
	}
	seconds, err := strconv.Atoi(rec.Header().Get("Retry-After"))
	if err != nil || seconds < 1 || seconds > int(auth.LockoutWait/time.Second) {
		t.Errorf("Retry-After is %q, want the seconds left of the wait", rec.Header().Get("Retry-After"))
	}
	if cookieOf(rec, "sudr") != nil {
		t.Error("the locked name got a session")
	}
}

// Parallel tries of one name are counted before the password is checked, so
// that sending them all at once does not buy more guesses.
func TestParallelTriesCountBeforeTheHash(t *testing.T) {
	st := storeWith(t, store.Account{Username: "alice", DisplayName: "Alice Example"})
	h := localServer(t, st).Handler()
	c := watchChecks(t)

	var wg sync.WaitGroup
	start := make(chan struct{})
	codes := make([]int, 20)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			codes[i] = wrongTry(h, "alice").Code
		}()
	}
	close(start)
	wg.Wait()

	if n := c.count(); n > auth.LockoutFailures {
		t.Errorf("%d tries reached the hash, want at most %d", n, auth.LockoutFailures)
	}
	for i, code := range codes {
		if code != http.StatusUnauthorized && code != http.StatusTooManyRequests {
			t.Errorf("try %d answered %d, want 401 or 429", i+1, code)
		}
	}
}

// A name that cannot be an account is checked against the dummy hash like a
// name without an account, so that its answer takes as long as the one of a
// wrong password and the time says nothing.
func TestANameThatCannotBeAnAccountTakesAsLong(t *testing.T) {
	st := storeWith(t, store.Account{Username: "alice", DisplayName: "Alice Example"})
	h := localServer(t, st).Handler()
	c := watchChecks(t)

	rec := wrongTry(h, "!!!")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("the impossible name answered %d, want 401", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), signInWrongText) {
		t.Errorf("the answer lacks %q", signInWrongText)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.hashes) != 1 || c.hashes[0] != dummyHash() {
		t.Errorf("the impossible name made %d checks, want one against the dummy hash", len(c.hashes))
	}
}

// At most two passwords are hashed at once, so that a burst of sign-ins
// cannot take the memory of the server: every hash takes 19 MiB.
func TestAtMostTwoHashesAtOnce(t *testing.T) {
	st := storeWith(t, store.Account{Username: "alice", DisplayName: "Alice Example"})
	h := localServer(t, st).Handler()

	var mu sync.Mutex
	inside, most, calls := 0, 0, 0
	open := make(chan struct{})
	real := checkPassword
	checkPassword = func(hash, password string) bool {
		mu.Lock()
		inside++
		calls++
		most = max(most, inside)
		mu.Unlock()
		<-open
		mu.Lock()
		inside--
		mu.Unlock()
		return false
	}
	t.Cleanup(func() { checkPassword = real })

	const tries = 6
	var wg sync.WaitGroup
	for i := 0; i < tries; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			wrongTry(h, fmt.Sprintf("carol%d", i))
		}()
	}
	// Two checks get in; the others wait at the gate. A gate that lets more
	// through would let them in while the two are held.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		mu.Lock()
		n := calls
		mu.Unlock()
		if n >= 2 {
			break
		}
		if time.Now().After(deadline) {
			close(open)
			t.Fatalf("only %d checks began", n)
		}
	}
	time.Sleep(50 * time.Millisecond)
	close(open)
	wg.Wait()

	if most > 2 {
		t.Errorf("%d checks ran at once, want at most 2", most)
	}
	if calls != tries {
		t.Errorf("%d checks were made, want %d", calls, tries)
	}
}

// A sign-in form larger than any name and password is refused before it is
// read to the end, so that a large body costs the server nothing.
func TestALargeSignInFormIsRefused(t *testing.T) {
	for _, path := range []string{"/signin", "/signin/first"} {
		t.Run(path, func(t *testing.T) {
			h := localServer(t, storeWith(t)).Handler()
			c := watchChecks(t)
			rec := post(h, path, testHost, url.Values{
				"username": {strings.Repeat("!", 1<<20)},
				"password": {"not the password"},
			})
			if rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("a form of a mebibyte answered %d, want 413", rec.Code)
			}
			if !strings.Contains(rec.Body.String(), signInTooLargeText) {
				t.Errorf("the answer lacks %q", signInTooLargeText)
			}
			if n := c.count(); n != 0 {
				t.Errorf("the large form checked %d passwords, want none", n)
			}
		})
	}
}
