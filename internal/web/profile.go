// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/say"
	"github.com/nemesis398/sudr/internal/store"
)

// profileView is what the profile page shows: the person, their numbers,
// their archive, their password, the link of the house's sign-in, the danger
// zone and the sign-out (spec §4).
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

	// The words of the page.
	NameLabel      string
	DisplayLabel   string
	UsernameLabel  string
	Save           string
	NumbersLabel   string
	Numbers        string
	PasswordLabel  string
	PasswordLabel2 string
	PasswordNote   string
	PasswordBtn    string
	LinkLabel      string
	LinkNote       string
	LinkBtn        string
	DangerLabel    string
	DangerBtn      string
	DangerWhy      string
	SignOut        string
}

// profileOf reads what the profile page shows.
//
// The account may not be there: a session of an account that is gone shows
// the name of the account and nothing else.
func (s *Server) profileOf(ctx context.Context, person string) profileView {
	v := profileView{
		NameLabel:      say.ProfileName,
		DisplayLabel:   say.ProfileDisplay,
		UsernameLabel:  say.ProfileUsername,
		Save:           say.ProfileSave,
		NumbersLabel:   say.ProfileNumbers,
		PasswordLabel:  say.ProfilePassword,
		PasswordLabel2: say.ProfilePassword2,
		LinkLabel:      say.ProfileLink,
		DangerLabel:    say.ProfileDanger,
		DangerBtn:      say.ProfileDangerBtn,
		DangerWhy:      say.ProfileDangerWhy,
		SignOut:        say.ProfileSignOut,
		HasProvider:    s.deps.OIDC != nil,
		DisplayName:    person,
		Username:       person,
	}
	if s.deps.Store == nil {
		return v
	}

	account, ok, err := s.deps.Store.Account(ctx, person)
	if err != nil {
		slog.Error("the account could not be read", "error", err)
	} else if ok {
		v.DisplayName = account.DisplayName
		v.Username = account.Username
		v.Linked = account.ProviderName != ""
	}

	totals, err := s.deps.Store.Totals(ctx, person)
	if err != nil {
		slog.Error("the totals could not be read", "error", err)
	} else {
		v.Numbers = fmt.Sprintf(say.ProfileCount, totals.Recordings, totals.Words, totals.Minutes)
	}

	v.Archive = s.archiveOf(ctx, person)

	if account.PasswordHash != "" {
		v.PasswordNote = say.ProfileHas
		v.PasswordBtn = say.ProfileChange
	} else {
		v.PasswordNote = say.ProfileHasNot
		v.PasswordBtn = say.ProfileSet
	}
	if v.Linked {
		v.LinkNote = say.ProfileLinked
		v.LinkBtn = say.ProfileUnlinkBtn
	} else {
		v.LinkNote = say.ProfileNotLinked
		v.LinkBtn = say.ProfileLinkBtn
	}
	return v
}

// profileName saves the display name of the reader.
//
// The username stays: it is a path and a column, and changing it would take
// the recordings with it (spec §4).
func (s *Server) profileName(w http.ResponseWriter, r *http.Request) {
	person := auth.FromContext(r.Context())
	if err := r.ParseForm(); err != nil {
		refuse(w, http.StatusBadRequest, say.ErrNameEmpty)
		return
	}
	name := strings.TrimSpace(r.PostFormValue("name"))
	if name == "" {
		refuse(w, http.StatusBadRequest, say.ErrNameEmpty)
		return
	}
	if s.deps.Store == nil {
		refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
		return
	}
	if err := s.deps.Store.RenameAccount(r.Context(), person, name); err != nil {
		slog.Error("the name could not be changed", "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
		return
	}
	answer(w, say.ProfileSaved)
}

// profilePassword sets the password of the reader, which opens the second
// door (spec §3.2).
//
// The password is written twice, because a password that is typed wrong locks
// the person out of their own recordings, and an installation without a
// provider has no other way in.
func (s *Server) profilePassword(w http.ResponseWriter, r *http.Request) {
	person := auth.FromContext(r.Context())
	if err := r.ParseForm(); err != nil {
		refuse(w, http.StatusBadRequest, say.ErrPasswordEmpty)
		return
	}
	password := r.PostFormValue("password")
	if password == "" {
		refuse(w, http.StatusBadRequest, say.ErrPasswordEmpty)
		return
	}
	if password != r.PostFormValue("password2") {
		refuse(w, http.StatusBadRequest, say.ErrPasswordDiffer)
		return
	}
	if s.deps.Store == nil {
		refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
		return
	}
	hash, ok := hashOf(r.Context(), w, password)
	if !ok {
		return
	}
	if err := s.deps.Store.SetPassword(r.Context(), person, hash); err != nil {
		slog.Error("the password could not be saved", "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
		return
	}
	// The other sessions end with the old password: one of them may be the
	// reason the password changes.
	if err := s.renewSession(r.Context(), w, person); err != nil {
		slog.Error("the sessions could not be ended", "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
		return
	}
	answer(w, say.ProfileSaved)
}

// hashOf hashes a password and refuses when the hash cannot be made.
func hashOf(ctx context.Context, w http.ResponseWriter, password string) (string, bool) {
	hash, err := hashGated(ctx, password)
	if err != nil {
		slog.Error("the hash of the password could not be made", "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
		return "", false
	}
	return hash, true
}

// profileLinkRemove takes the link of the house's sign-in away (spec §3.3).
func (s *Server) profileLinkRemove(w http.ResponseWriter, r *http.Request) {
	person := auth.FromContext(r.Context())
	if s.deps.Store == nil {
		refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
		return
	}
	if err := s.deps.Store.SetProvider(r.Context(), person, ""); err != nil {
		slog.Error("the link could not be taken away", "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
		return
	}
	answer(w, say.ProfileSaved)
}

// profileDelete takes every recording of the reader away.
//
// The account, the vocabulary and the archive settings stay: they are the
// person's settings and not a recording. What already went into the archive
// stays there too, because the server does not hold it any more (spec §4).
func (s *Server) profileDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	person := auth.FromContext(ctx)
	if s.deps.Store == nil {
		refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
		return
	}

	// The recording at the engine is cancelled first, so that the worker
	// stops and does not write a transcript into a row that is gone.
	jobs, err := s.deps.Store.JobsOf(ctx, person)
	if err != nil {
		slog.Error("the recordings could not be read", "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
		return
	}
	for _, j := range jobs {
		if j.State != store.StateRunning {
			continue
		}
		if s.deps.Queue == nil {
			refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
			return
		}
		if err := s.deps.Queue.Cancel(ctx, person, j.ID); err != nil {
			slog.Error("the recording could not be canceled", "id", j.ID, "error", err)
			refuse(w, http.StatusConflict, say.ErrCancelFirst)
			return
		}
	}

	deleted, stayed, err := s.deps.Store.DeleteAll(ctx, person)
	if err != nil {
		slog.Error("the recordings could not be deleted", "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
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
		refuse(w, http.StatusConflict, fmt.Sprintf(say.ProfileDeletedStayed, stayed))
		return
	}
	answer(w, say.ProfileDeleted)
}
