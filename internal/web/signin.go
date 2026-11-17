// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/store"
)

const (
	signInFailedText  = "The sign-in could not be finished. Try again."
	signedOutText     = "You are signed out. Sign in again."
	signOutFailedText = "The sign-out could not be finished. Try again."

	// The wrong name, the wrong password and the account that is switched
	// off answer the same sentence, so that the answer tells nothing about
	// which names are real.
	signInWrongText = "The name or the password is wrong."

	// signInLockedText is the answer of a name that had too many wrong tries
	// in a row. Any name is locked this way, so it tells nothing about
	// which names are real.
	signInLockedText = "That name had too many wrong tries. Wait a minute and try again."

	// signInTooLargeText is the answer of a sign-in form far larger than any
	// name and password.
	signInTooLargeText = "The form was too large to be a name and a password. Shorten them and try again."

	// badNameText is the answer of a name that cannot be the name of an
	// account.
	badNameText = "A name needs a letter or a digit."

	// nameTakenText is the answer of a provider that names itself like an
	// account of the house. The account is not taken over.
	nameTakenText = "There is already an account with the name %s. Sign in with your password and link the house's sign-in on your profile."

	// providerTakenText is the answer of a link whose provider's name is
	// already on another account.
	providerTakenText = "The house's sign-in is already on another account."

	// accountExistsText is the answer of a first account that is not the
	// first one any more.
	accountExistsText = "There is already an account. Sign in with it."
)

// signInView is what the sign-in page shows.
type signInView struct {
	// Next is the path to come back to after the sign-in.
	Next string
	// Provider says the house's sign-in is there.
	Provider bool
	// ProviderHref is where that button leads.
	ProviderHref template.URL
	// First says the page makes the first account.
	First bool
	// Message says why the last try failed.
	Message string
}

// signInPage answers the sign-in page: the two doors.
//
// An installation without a provider and without an account has nobody to
// sign in as, so its page is the first-run page instead (spec §3.2).
func (s *Server) signInPage(w http.ResponseWriter, r *http.Request) {
	v := s.signInView(r)
	if !v.Provider && s.noAccount(r.Context()) {
		firstRun(&v)
	}
	s.drawSignIn(w, http.StatusOK, v)
}

// firstRun turns the view into the first-run page.
func firstRun(v *signInView) {
	v.First = true
}

// signInView is what the sign-in page shows, before the first-run page is
// thought about.
func (s *Server) signInView(r *http.Request) signInView {
	next := auth.ReturnPath(r.URL.Query().Get("next"))
	return signInView{
		Next:     next,
		Provider: s.deps.OIDC != nil,
		// The button of the house's sign-in is a link and not a form: the
		// dance leaves the origin of the site, and the content security
		// policy lets a form post nowhere but the site itself.
		ProviderHref: template.URL("/login/provider?next=" + url.QueryEscape(next)),
	}
}

// signInWithPassword signs a person in with the password of an account.
//
// A name that is no account, an account that is switched off and a wrong
// password answer the same sentence and take the same time, so that the
// answer tells nothing about which names are real (spec §3.2).
func (s *Server) signInWithPassword(w http.ResponseWriter, r *http.Request) {
	if !s.parseSignInForm(w, r) {
		return
	}
	name := r.PostFormValue("username")
	password := r.PostFormValue("password")
	next := auth.ReturnPath(r.PostFormValue("next"))

	// The lockout counts the slug, so that two spellings of one account are
	// one name, and a name without a slug as it was typed.
	username, ok := slug(name)
	key := username
	if !ok {
		key = name
	}
	release, wait := s.deps.Lockout.Try(key)
	if wait > 0 {
		// The refusal comes before the check, so that a locked name costs
		// no hash. Any name is locked this way, real or not.
		w.Header().Set("Retry-After", strconv.Itoa(int((wait+time.Second-1)/time.Second)))
		s.signInRefused(w, r, http.StatusTooManyRequests, signInLockedText)
		return
	}

	var account store.Account
	var found bool
	if ok {
		var err error
		account, found, err = s.deps.Store.Account(r.Context(), username)
		if err != nil {
			release(false)
			slog.Error("the account could not be read", "error", err)
			s.signInRefused(w, r, http.StatusInternalServerError, signInFailedText)
			return
		}
	}
	if !found || account.IsDisabled || account.PasswordHash == "" {
		// The work of a right password is done anyway, also for a name
		// that cannot be an account, so that the answer takes as long as
		// the answer of a wrong password.
		checkGated(r.Context(), dummyHash(), password)
		release(false)
		s.signInRefused(w, r, http.StatusUnauthorized, signInWrongText)
		return
	}
	if !checkGated(r.Context(), account.PasswordHash, password) {
		release(false)
		s.signInRefused(w, r, http.StatusUnauthorized, signInWrongText)
		return
	}

	release(true)
	s.deps.Sessions.Issue(w, account.Username, account.SessionEpoch)
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// signInFormLimit is the largest sign-in form that is read. A name, a
// password and a path back fit many times over; a larger body is no sign-in.
const signInFormLimit = 4 << 10

// parseSignInForm reads the form of a sign-in, at most signInFormLimit bytes
// of it, and answers the refusal when it cannot be read.
func (s *Server) parseSignInForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, signInFormLimit)
	err := r.ParseForm()
	if err == nil {
		return true
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		s.signInRefused(w, r, http.StatusRequestEntityTooLarge, signInTooLargeText)
		return false
	}
	s.signInRefused(w, r, http.StatusBadRequest, signInFailedText)
	return false
}

// signInFirst makes the first account of an installation without a
// provider.
//
// The account is made in one transaction that fails when an account is
// already there, so that two people who find the page at the same time
// cannot both become the first admin (spec §3.2).
func (s *Server) signInFirst(w http.ResponseWriter, r *http.Request) {
	if s.deps.OIDC != nil {
		// With a provider the page is not offered: the provider's policy is
		// the door, and the page would be a way around it.
		s.signInRefused(w, r, http.StatusNotFound, signInFailedText)
		return
	}
	if !s.parseSignInForm(w, r) {
		return
	}
	name := r.PostFormValue("username")
	password := r.PostFormValue("password")
	next := auth.ReturnPath(r.PostFormValue("next"))

	username, ok := slug(name)
	if !ok {
		s.signInRefused(w, r, http.StatusBadRequest, badNameText)
		return
	}
	hash, err := hashGated(r.Context(), password)
	if err != nil {
		slog.Error("the hash of the password could not be made", "error", err)
		s.signInRefused(w, r, http.StatusInternalServerError, signInFailedText)
		return
	}
	account, err := s.deps.Store.MakeFirstAccount(r.Context(), store.Account{
		Username:     username,
		DisplayName:  username,
		PasswordHash: hash,
		IsAdmin:      true,
	})
	if err != nil {
		if errors.Is(err, store.ErrAccountExists) {
			s.signInRefused(w, r, http.StatusConflict, accountExistsText)
			return
		}
		slog.Error("the first account could not be made", "error", err)
		s.signInRefused(w, r, http.StatusInternalServerError, signInFailedText)
		return
	}

	s.deps.Sessions.Issue(w, account.Username, account.SessionEpoch)
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// signInWithProvider sends the browser to the provider.
func (s *Server) signInWithProvider(w http.ResponseWriter, r *http.Request) {
	s.startProvider(w, r, false)
}

// startLink sends the browser to the provider to link the account that is
// signed in to the house's sign-in.
func (s *Server) startLink(w http.ResponseWriter, r *http.Request) {
	s.startProvider(w, r, true)
}

// startProvider sends the browser to the provider.
//
// The link says whether the dance signs a person in or links an account to
// the house's sign-in; both are the same dance otherwise.
func (s *Server) startProvider(w http.ResponseWriter, r *http.Request, link bool) {
	if s.deps.OIDC == nil {
		s.signInRefused(w, r, http.StatusNotFound, signInFailedText)
		return
	}
	if err := s.deps.OIDC.Start(w, r, link); err != nil {
		slog.Error("the dance could not begin", "error", err)
		s.signInRefused(w, r, http.StatusBadGateway, signInFailedText)
		return
	}
}

// providerCallback ends the provider's dance.
//
// The account that carries the provider's name is found, and the person
// signs in. An account that is not there is made, unless another account
// holds the username the slug of the provider's name would give: that
// account is not taken over (spec §3.1).
func (s *Server) providerCallback(w http.ResponseWriter, r *http.Request) {
	if s.deps.OIDC == nil {
		s.signInRefused(w, r, http.StatusNotFound, signInFailedText)
		return
	}
	id, err := s.deps.OIDC.Finish(w, r)
	if err != nil {
		slog.Error("the sign-in could not be finished", "error", err)
		s.signInRefused(w, r, http.StatusBadRequest, signInFailedText)
		return
	}
	if id.Link {
		s.linkProvider(w, r, id)
		return
	}
	s.signInAsProvider(w, r, id)
}

// signInAsProvider signs the person in with the account of the provider's
// name, and makes the account when there is none.
func (s *Server) signInAsProvider(w http.ResponseWriter, r *http.Request, id auth.Identity) {
	ctx := r.Context()
	account, found, err := s.deps.Store.AccountByProvider(ctx, id.Provider)
	if err != nil {
		slog.Error("the account of the provider could not be read", "error", err)
		s.signInRefused(w, r, http.StatusInternalServerError, signInFailedText)
		return
	}
	if found {
		if account.IsDisabled {
			s.signInRefused(w, r, http.StatusUnauthorized, signInWrongText)
			return
		}
		s.deps.Sessions.Issue(w, account.Username, account.SessionEpoch)
		http.Redirect(w, r, id.Next, http.StatusSeeOther)
		return
	}

	username, ok := slug(id.Provider)
	if !ok {
		s.signInRefused(w, r, http.StatusBadRequest, signInFailedText)
		return
	}
	// The account of the username is not taken over: a provider that names
	// itself like an account of the house does not get that account.
	_, exists, err := s.deps.Store.Account(ctx, username)
	if err != nil {
		slog.Error("the account could not be read", "error", err)
		s.signInRefused(w, r, http.StatusInternalServerError, signInFailedText)
		return
	}
	if exists {
		s.signInRefused(w, r, http.StatusConflict, fmt.Sprintf(nameTakenText, username))
		return
	}

	display := id.Display
	if display == "" {
		display = username
	}
	account, err = s.deps.Store.MakeAccount(ctx, store.Account{
		Username:     username,
		DisplayName:  display,
		ProviderName: id.Provider,
		IsAdmin:      s.isFirstAdmin(username),
	})
	if err != nil {
		if errors.Is(err, store.ErrAccountExists) {
			// Somebody else made the account in the meantime.
			s.signInRefused(w, r, http.StatusConflict, fmt.Sprintf(nameTakenText, username))
			return
		}
		slog.Error("the account could not be made", "error", err)
		s.signInRefused(w, r, http.StatusInternalServerError, signInFailedText)
		return
	}

	s.deps.Sessions.Issue(w, account.Username, account.SessionEpoch)
	http.Redirect(w, r, id.Next, http.StatusSeeOther)
}

// isFirstAdmin tells whether the configuration names an account as one of the
// first admins.
//
// The flag is set when the account is made and only then: after that the
// panel owns it, so that an admin who takes the flag away does not get it
// back with the next restart (spec §6).
func (s *Server) isFirstAdmin(username string) bool {
	return slices.Contains(s.cfg.Admins, username)
}

// linkProvider writes the provider's name onto the account that is signed
// in.
//
// The link refuses when the provider's name already sits on another account:
// two accounts are never merged, because a merge would take one person's
// recordings into another's account (spec §3.3).
//
// The session is read here and not taken from the context: the callback is
// not behind the gate, because a sign-in has no session yet, and the link
// needs the one of the reader. It is checked the way the gate checks it: a
// session of an account that is gone, switched off or signed out may not
// link anything.
func (s *Server) linkProvider(w http.ResponseWriter, r *http.Request, id auth.Identity) {
	username, epoch, ok := s.deps.Sessions.Read(r)
	if !ok || !s.current(r.Context(), username, epoch) {
		s.signInRefused(w, r, http.StatusUnauthorized, sessionEndedText)
		return
	}
	err := s.deps.Store.SetProvider(r.Context(), username, id.Provider)
	if err != nil {
		if errors.Is(err, store.ErrAccountExists) {
			s.signInRefused(w, r, http.StatusConflict, providerTakenText)
			return
		}
		slog.Error("the provider's name could not be written", "error", err)
		s.signInRefused(w, r, http.StatusInternalServerError, signInFailedText)
		return
	}
	http.Redirect(w, r, id.Next, http.StatusSeeOther)
}

// signOut ends every session of the reader, on every device, and says so.
//
// Clearing the cookie alone would leave a copy of it valid until it runs
// out, so the epoch of the account rises as well.
func (s *Server) signOut(w http.ResponseWriter, r *http.Request) {
	s.deps.Sessions.Clear(w)
	if err := s.endSessions(r.Context(), auth.FromContext(r.Context())); err != nil {
		slog.Error("the sessions could not be ended", "error", err)
		refuse(w, http.StatusInternalServerError, signOutFailedText)
		return
	}
	answer(w, signedOutText)
}

// endSessions ends every session of an account, on every device: the cookies
// stop working, and the streams of events that are open close.
func (s *Server) endSessions(ctx context.Context, username string) error {
	if err := s.deps.Store.RaiseEpoch(ctx, username); err != nil {
		return err
	}
	if s.deps.Hub != nil {
		s.deps.Hub.EndSessions(username)
	}
	return nil
}

// renewSession ends every session of the reader and gives the reader a new
// one, so that a new password signs the other devices out and not the one
// that set it.
func (s *Server) renewSession(ctx context.Context, w http.ResponseWriter, person string) error {
	if err := s.endSessions(ctx, person); err != nil {
		return err
	}
	account, ok, err := s.deps.Store.Account(ctx, person)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("the account %s is gone", person)
	}
	s.deps.Sessions.Issue(w, person, account.SessionEpoch)
	return nil
}

// signInRefused answers the sign-in page with the reason why the sign-in
// did not work.
//
// The page is the answer and not a sentence, so that the reader can try
// again without losing the place they came from. A refusal of the first-run
// door keeps the first-run form while there is still no account: the next try
// goes to the same door, and a form that posts to the ordinary sign-in would
// find no account there. Once an account exists (a lost race, a stale tab)
// the first-run form could only be refused again, so the ordinary form comes
// back.
func (s *Server) signInRefused(w http.ResponseWriter, r *http.Request, status int, message string) {
	v := s.signInView(r)
	v.Message = message
	if r.URL.Path == "/signin/first" && !v.Provider && s.noAccount(r.Context()) {
		firstRun(&v)
	}
	s.drawSignIn(w, status, v)
}

// drawSignIn draws the sign-in page.
func (s *Server) drawSignIn(w http.ResponseWriter, status int, v signInView) {
	s.drawTemplate(w, status, "signin.html", v)
}

// noAccount tells whether the household has no account at all.
//
// The sign-in page asks it, to know whether it offers the first-run page.
func (s *Server) noAccount(ctx context.Context) bool {
	n, err := s.deps.Store.CountAccounts(ctx)
	if err != nil {
		slog.Error("the accounts could not be counted", "error", err)
		return false
	}
	return n == 0
}

// slug is the name of an account: the slug of what was typed.
//
// The name of an account is a slug, and the slug of what a person types is
// that name, so that the account is found whatever the spelling was.
func slug(name string) (string, bool) {
	out, err := auth.Person(strings.TrimSpace(name))
	if err != nil {
		return "", false
	}
	return out, true
}

// dummyHash is the hash of a value nobody knows.
//
// The sign-in checks a password against it when there is no account, so that
// the answer takes as long as the answer of a wrong password and the time
// says nothing about which names are real (spec §3.2).
func dummyHash() string {
	hash, err := auth.DummyHash()
	if err != nil {
		// The random source is broken. The check is skipped, and the
		// answer is the same either way: a name without an account is
		// refused.
		slog.Error("the hash of a throwaway value could not be made", "error", err)
		return ""
	}
	return hash
}

// The functions that hash a password. They are variables so that the tests
// can count and hold the hashes.
var (
	checkPassword = auth.CheckPassword
	hashPassword  = auth.HashPassword
)

// hashing lets at most two password hashes run at once. Every hash takes
// 19 MiB for its time, so a burst of sign-ins without the limit could take
// the memory of the server.
var hashing = make(chan struct{}, 2)

// checkGated checks a password once the gate lets it in. A request that ends
// while it waits is a wrong password: nobody reads the answer.
func checkGated(ctx context.Context, hash, password string) bool {
	select {
	case hashing <- struct{}{}:
	case <-ctx.Done():
		return false
	}
	defer func() { <-hashing }()
	return checkPassword(hash, password)
}

// hashGated hashes a password once the gate lets it in.
func hashGated(ctx context.Context, password string) (string, error) {
	select {
	case hashing <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-hashing }()
	return hashPassword(password)
}
