// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/store"
)

const (
	savedText          = "Saved."
	deletedText        = "Your recordings are gone."
	deleteFailedText   = "Your recordings could not be deleted."
	nameEmptyText      = "The name may not be empty."
	noAccountText      = "There is no account with that name."
	passwordEmptyText  = "The password may not be empty."
	passwordDifferText = "The two passwords are not the same."

	// currentWrongText is the answer of a password change whose current
	// password is empty or wrong.
	currentWrongText = "The current password is wrong."

	// deletedStayedText says how many recordings the deletion left: they
	// are at the engine, and the engine's worker holds their files.
	deletedStayedText = "Your other recordings are gone, but %d at the engine stayed. Delete again when they are done."
)

// profileView is what the profile page shows: the person, their numbers,
// their archive, their password, the link of the house's sign-in, the danger
// zone and the sign-out.
type profileView struct {
	// DisplayName is the name the interface shows.
	DisplayName string
	// Username is the name of the account. It never changes: it is a path
	// and a column, and changing it would take the recordings with it.
	Username string
	// Archive is the archive of the person.
	Archive archiveView
	// Linked says the account carries the house's sign-in.
	Linked bool
	// HasProvider says the service has a provider at all. Without one
	// there is nothing to link.
	HasProvider bool
	// HasPassword says the account has a password of its own.
	HasPassword bool
	// Numbers counts the recordings, the words and the minutes.
	Numbers string
}

// profileOf reads what the profile page shows.
//
// The account may not be there: a session of an account that is gone shows
// the name of the account and nothing else.
func (s *Server) profileOf(ctx context.Context, person string) profileView {
	v := profileView{
		HasProvider: s.deps.OIDC != nil,
		DisplayName: person,
		Username:    person,
	}

	account, ok, err := s.deps.Store.Account(ctx, person)
	if err != nil {
		slog.Error("read account", "error", err)
	} else if ok {
		v.DisplayName = account.DisplayName
		v.Username = account.Username
		v.Linked = account.ProviderName != ""
	}

	totals, err := s.deps.Store.Totals(ctx, person)
	if err != nil {
		slog.Error("read totals", "error", err)
	} else {
		v.Numbers = numbersOf(totals.Recordings, totals.Words, totals.Minutes)
	}

	v.Archive = s.archiveOf(ctx, person)

	v.HasPassword = account.PasswordHash != ""
	return v
}

// profileName saves the display name of the reader.
//
// The username stays: it is a path and a column, and changing it would take
// the recordings with it.
func (s *Server) profileName(w http.ResponseWriter, r *http.Request) {
	person := auth.FromContext(r.Context())
	if err := r.ParseForm(); err != nil {
		refuse(w, http.StatusBadRequest, nameEmptyText)
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" {
		refuse(w, http.StatusBadRequest, nameEmptyText)
		return
	}
	if err := s.deps.Store.RenameAccount(r.Context(), person, name); err != nil {
		slog.Error("change name", "error", err)
		refuse(w, http.StatusInternalServerError, saveFailedText)
		return
	}
	answer(w, savedText)
}

// profilePassword sets the password of the reader, which opens the second
// door.
//
// The password is written twice, because a password that is typed wrong locks
// the person out of their own recordings, and an installation without a
// provider has no other way in.
//
// An account that already has a password must give it first: a new password
// ends every other session, so a session left open on a shared device could
// otherwise lock the owner out.
func (s *Server) profilePassword(w http.ResponseWriter, r *http.Request) {
	person := auth.FromContext(r.Context())
	if err := r.ParseForm(); err != nil {
		refuse(w, http.StatusBadRequest, passwordEmptyText)
		return
	}
	if !s.currentPasswordRight(w, r, person) {
		return
	}
	password := r.PostFormValue("password")
	if password == "" {
		refuse(w, http.StatusBadRequest, passwordEmptyText)
		return
	}
	if password != r.PostFormValue("password2") {
		refuse(w, http.StatusBadRequest, passwordDifferText)
		return
	}
	hash, ok := hashOf(r.Context(), w, password)
	if !ok {
		return
	}
	if err := s.deps.Store.SetPassword(r.Context(), person, hash); err != nil {
		slog.Error("save password", "error", err)
		refuse(w, http.StatusInternalServerError, saveFailedText)
		return
	}
	// The other sessions end with the old password: one of them may be the
	// reason the password changes.
	if err := s.renewSession(r.Context(), w, person); err != nil {
		slog.Error("end sessions", "error", err)
		refuse(w, http.StatusInternalServerError, saveFailedText)
		return
	}
	answer(w, savedText)
}

// currentPasswordRight checks the current password of an account that has
// one, the way the sign-in checks a password: through the lockout and the
// hash gate. It answers the refusal itself and tells whether the change may
// go on. An account without a password of its own needs no current one.
//
// The check comes before the new password is compared or hashed, so that a
// wrong current password costs no hash of the new one.
func (s *Server) currentPasswordRight(w http.ResponseWriter, r *http.Request, person string) bool {
	account, ok, err := s.deps.Store.Account(r.Context(), person)
	if err != nil {
		slog.Error("read account", "error", err)
		refuse(w, http.StatusInternalServerError, saveFailedText)
		return false
	}
	if !ok || account.PasswordHash == "" {
		return true
	}
	release, wait := s.deps.Lockout.Try(person)
	if wait > 0 {
		// The refusal comes before the check, so that a locked name costs
		// no hash.
		w.Header().Set("Retry-After", strconv.Itoa(int((wait+time.Second-1)/time.Second)))
		refuse(w, http.StatusTooManyRequests, signInLockedText)
		return false
	}
	current := r.PostFormValue("current")
	if current == "" || !checkGated(r.Context(), account.PasswordHash, current) {
		release(false)
		refuse(w, http.StatusForbidden, currentWrongText)
		return false
	}
	release(true)
	return true
}

// hashOf hashes a password and refuses when the hash cannot be made.
func hashOf(ctx context.Context, w http.ResponseWriter, password string) (string, bool) {
	hash, err := hashGated(ctx, password)
	if err != nil {
		slog.Error("hash password", "error", err)
		refuse(w, http.StatusInternalServerError, saveFailedText)
		return "", false
	}
	return hash, true
}

// profileLinkRemove takes the link of the house's sign-in away.
func (s *Server) profileLinkRemove(w http.ResponseWriter, r *http.Request) {
	person := auth.FromContext(r.Context())
	if err := s.deps.Store.SetProvider(r.Context(), person, ""); err != nil {
		slog.Error("remove provider link", "error", err)
		refuse(w, http.StatusInternalServerError, saveFailedText)
		return
	}
	answer(w, savedText)
}

// numbersOf words the numbers of a person: the recordings, the words and the
// minutes.
func numbersOf(recordings, words, minutes int) string {
	return count(recordings, "recording", "recordings") + " · " +
		count(words, "word", "words") + " · " +
		count(minutes, "minute", "minutes")
}

// profileDelete takes every recording of the reader away.
//
// The account, the vocabulary and the archive settings stay: they are the
// person's settings and not a recording. What already went into the archive
// stays there too, because the server does not hold it any more.
func (s *Server) profileDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	person := auth.FromContext(ctx)

	// The recording at the engine is cancelled first, so that the worker
	// stops and does not write a transcript into a row that is gone.
	jobs, err := s.deps.Store.JobsOf(ctx, person)
	if err != nil {
		slog.Error("read recordings", "error", err)
		refuse(w, http.StatusInternalServerError, deleteFailedText)
		return
	}
	for _, j := range jobs {
		if j.State != store.StateRunning {
			continue
		}
		if err := s.deps.Queue.Cancel(ctx, person, j.ID); err != nil {
			slog.Error("cancel recording", "id", j.ID, "error", err)
			refuse(w, http.StatusConflict, cancelFirstText)
			return
		}
	}

	deleted, stayed, err := s.deps.Store.DeleteAll(ctx, person)
	if err != nil {
		slog.Error("delete recordings", "error", err)
		refuse(w, http.StatusInternalServerError, deleteFailedText)
		return
	}
	for _, j := range deleted {
		s.removeFiles(j)
	}
	// The other pages see the change too: two tabs look at the same queue.
	defer s.notify()
	if stayed > 0 {
		// A recording went to the engine after the cancels above, and the
		// store keeps it. The answer is a refusal, so that the page stays
		// and the footer keeps the sentence: a page that moves on would
		// lose it.
		refuse(w, http.StatusConflict, fmt.Sprintf(deletedStayedText, stayed))
		return
	}
	answer(w, deletedText)
}
