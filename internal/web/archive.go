// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/nemesis398/sudr/internal/archive"
	"github.com/nemesis398/sudr/internal/auth"
)

const (
	archiveUnreadableText = "The saved archive could not be read."
	archiveNoAnswerText   = "The archive does not answer, so nothing was saved."

	// archiveForbiddenText is the one answer for an address that names a
	// place the service uses itself. It does not say which place it is, so
	// that it cannot be used to find out.
	archiveForbiddenText  = "That address is not one the archive may use."
	archiveAddressText    = "That address cannot be used for an archive."
	archiveNotSavedText   = "The archive could not be saved."
	archiveSavedText      = "Saved. The archive answers."
	removeNoneText        = "No recording is waiting for it, so none is deleted."
	removeOneText         = "Its waiting recording is deleted with it."
	removeManyText        = "Its %d waiting recordings are deleted with it."
	archiveRefusedText    = "The archive refused the recording: %s. It stays on the server."
	archiveNotRemovedText = "The archive could not be removed."
)

// archiveRefusal words why the archive refused a recording. A job without a
// reason says nothing.
func archiveRefusal(reason string) string {
	// The sentence ends the reason with its own full stop. A reason that
	// brings one would double it.
	reason = strings.TrimRight(reason, ".")
	if reason == "" {
		return ""
	}
	return fmt.Sprintf(archiveRefusedText, reason)
}

// removeArchiveWords words what the removal of the archive does to the
// recordings that wait for it. A button that confirms needs a sentence, so
// none waiting is a sentence too.
func removeArchiveWords(pending int) string {
	switch pending {
	case 0:
		return removeNoneText
	case 1:
		return removeOneText
	}
	return fmt.Sprintf(removeManyText, pending)
}

// archiveView is what the settings page shows: the archive of the reader,
// the place where the recordings go when they leave the server.
type archiveView struct {
	// Kinds are the choices of the kind of the place, the stored one among
	// them.
	Kinds []archiveKind
	// Address and User are where the place is and who goes in.
	Address string
	User    string
	// Has says whether there is an archive at all.
	Has bool
	// WebDAV says whether the place is a WebDAV one, whose password is an
	// app password.
	WebDAV bool
	// Confirm is the text of the dialog that stands before the removal of
	// the archive.
	Confirm string
	// Message says why the configuration could not be read, when it could
	// not be.
	Message string
}

// archiveKind is one choice of the kind of a place.
type archiveKind struct {
	Value    string
	Selected bool
}

// kinds are the kinds of a place, in the order the page shows them. The
// stored kind is the one that is chosen.
func kinds(selected string) []archiveKind {
	return []archiveKind{
		{Value: "smb", Selected: selected == "smb"},
		{Value: "webdav", Selected: selected == "webdav"},
	}
}

// archiveOf reads the archive of a person and gives the page what it shows.
//
// A configuration that cannot be read does not take the page away: the page
// says why and the button that takes the archive away is there, so that a
// reader may get rid of it.
func (s *Server) archiveOf(ctx context.Context, person string) archiveView {
	v := archiveView{
		Kinds: kinds(""),
	}
	// The recordings that wait for the archive go with it, so the button
	// says how many they are.
	pending := 0
	list, err := s.deps.Store.PendingFor(ctx, person)
	if err != nil {
		slog.Error("list pending archives", "error", err)
	} else {
		pending = len(list)
	}
	v.Confirm = removeArchiveWords(pending)

	c, ok, err := archive.Load(s.cfg.StateDir, person)
	if err != nil {
		// The configuration is there and cannot be read. The fields stay
		// empty, the page says why, and the archive may still be taken
		// away.
		slog.Error("read archive", "person", person, "error", err)
		v.Has = true
		v.Message = archiveUnreadableText
		return v
	}
	if !ok {
		return v
	}
	v.Has = true
	v.Kinds = kinds(c.Kind)
	v.Address = c.Address
	v.User = c.User
	v.WebDAV = c.Kind == "webdav"
	return v
}

// saveArchive writes the archive of the reader.
//
// The place is checked before it is saved: a setting that does not work is
// no setting. The password of a person is never shown again,
// so an empty field keeps the one that is stored.
func (s *Server) saveArchive(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	person := auth.FromContext(ctx)
	if err := r.ParseForm(); err != nil {
		slog.Error("read archive form", "person", person, "error", err)
		refuse(w, http.StatusBadRequest, archiveNotSavedText)
		return
	}
	c := archive.Config{
		Kind:     r.PostFormValue("kind"),
		Address:  r.PostFormValue("address"),
		User:     r.PostFormValue("user"),
		Password: r.PostFormValue("password"),
	}
	// An empty password keeps the one that is stored, as long as the place
	// is the same one: a person who does not change the place does not have
	// to know the password again.
	if c.Password == "" {
		old, ok, err := archive.Load(s.cfg.StateDir, person)
		if err != nil {
			// The stored password cannot be known, so the save is
			// refused and the page says what is wrong.
			slog.Error("read archive", "person", person, "error", err)
			refuse(w, http.StatusBadRequest, archiveUnreadableText)
			return
		}
		if ok && old.Kind == c.Kind && old.Address == c.Address && old.User == c.User {
			c.Password = old.Password
		}
	}

	// The refusals below are one sentence each and the error goes to the
	// log: the error of a connection holds addresses, and a person could
	// use them to probe what the service can reach.
	if err := archive.Check(c, s.cfg.Reserved()); err != nil {
		slog.Warn("check archive address", "person", person, "error", err)
		refuse(w, http.StatusBadRequest, archiveForbiddenText)
		return
	}
	st, err := archive.Open(c, s.cfg.Reserved())
	if err != nil {
		slog.Warn("open archive", "person", person, "error", err)
		refuse(w, http.StatusBadRequest, archiveAddressText)
		return
	}
	// The check has a budget of its own: the archive package gives it 20 s,
	// so that a place that does not answer may not hold the page.
	if err := st.Check(ctx); err != nil {
		slog.Warn("check archive", "person", person, "error", err)
		refuse(w, http.StatusBadRequest, archiveNoAnswerText)
		return
	}

	if err := archive.Save(s.cfg.StateDir, person, c); err != nil {
		slog.Error("write archive", "person", person, "error", err)
		refuse(w, http.StatusInternalServerError, archiveNotSavedText)
		return
	}
	answer(w, archiveSavedText)
}

// removeArchive takes the archive of the reader away.
//
// The recordings that wait for the archive go with it: they have nowhere to
// go. The answer carries no sentence: the page shows that the
// archive is gone.
func (s *Server) removeArchive(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	person := auth.FromContext(ctx)
	// The configuration goes first: a person without an archive has the
	// recordings that wait for it deleted by the rule that moves the
	// recordings, so nothing is lost when the deletion below fails.
	if err := archive.Remove(s.cfg.StateDir, person); err != nil {
		slog.Error("remove archive", "person", person, "error", err)
		refuse(w, http.StatusInternalServerError, archiveNotRemovedText)
		return
	}
	if s.deps.Mover != nil {
		if _, err := s.deps.Mover.DropPending(ctx, person); err != nil {
			slog.Error("delete pending archive recordings", "error", err)
			refuse(w, http.StatusInternalServerError, archiveNotRemovedText)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
