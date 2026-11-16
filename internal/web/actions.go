// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/say"
	"github.com/nemesis398/sudr/internal/store"
)

// action does one of the things a row of the queue offers.
//
// Only the owner may act on a recording: a recording of somebody else is
// not there, so that a number tells nobody anything (spec §5.4).
func (s *Server) action(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	person := auth.FromContext(ctx)
	if s.deps.Store == nil {
		slog.Error("there is no store to change a recording in")
		refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		refuse(w, http.StatusNotFound, say.ErrNoSuch)
		return
	}

	act := r.PathValue("action")
	// deleted is the recording a delete took away: its files go with it.
	var deleted store.Job
	switch act {
	case "pause":
		err = s.deps.Store.SetPaused(ctx, person, id, true)
	case "resume":
		err = s.deps.Store.SetPaused(ctx, person, id, false)
	case "up":
		err = s.deps.Store.Move(ctx, person, id, -1)
	case "down":
		err = s.deps.Store.Move(ctx, person, id, 1)
	case "cancel":
		if s.deps.Queue == nil {
			slog.Error("there is no queue to cancel a recording in")
			refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
			return
		}
		err = s.deps.Queue.Cancel(ctx, person, id)
	case "delete":
		deleted, err = s.deps.Store.Delete(ctx, person, id)
	default:
		refuse(w, http.StatusNotFound, say.ErrNoSuch)
		return
	}

	switch {
	case err == nil:
		if act == "delete" {
			s.removeFiles(deleted)
		}
	case errors.Is(err, store.ErrNotFound):
		refuse(w, http.StatusNotFound, say.ErrNoSuch)
		return
	case errors.Is(err, store.ErrRunning):
		refuse(w, http.StatusConflict, say.ErrCancelFirst)
		return
	case errors.Is(err, store.ErrState) && act == "cancel":
		// The recording is already finished: its state is the answer,
		// and nothing went wrong (spec §5.2).
		s.answerAction(w, r, id)
		return
	case errors.Is(err, store.ErrState):
		// A recording that is at the engine keeps its place.
		refuse(w, http.StatusConflict, say.ErrCancelFirst)
		return
	default:
		slog.Error("the recording could not be changed", "action", act, "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
		return
	}

	s.answerAction(w, r, id)
	// The other pages see the change too: two tabs look at the same queue.
	s.notify()
}

// removeFiles takes the files of a deleted recording away: the upload of the
// person and the transcript of the engine. The disk is small, and the rules
// of §5.5 and §5.6 exist to keep it free.
func (s *Server) removeFiles(j store.Job) {
	if j.UploadPath != "" {
		remove(j.UploadPath)
	}
	// The transcript lies where the queue wrote it (spec §5.4).
	remove(filepath.Join(s.deps.StateDir, "transcripts", j.Owner, fmt.Sprintf("%d.json.gz", j.ID)))
}

// answerAction writes the piece of the page that changed: the queue when the
// recording waits, the last transcripts when it is finished.
func (s *Server) answerAction(w http.ResponseWriter, r *http.Request, id int64) {
	person := auth.FromContext(r.Context())
	v := s.viewOf(r.Context(), person, space(r))
	name := "queue"
	job, err := s.deps.Store.Job(r.Context(), id)
	if err == nil && (job.State == store.StateDone || job.State == store.StateFailed ||
		job.State == store.StateCanceled) {
		name = "recent"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(s.piece(name, v))
}

// reorder puts the recordings of the queue of the person in a new order.
//
// A list that does not match the queue is refused, and the answer carries
// the queue as it is: the queue in the browser is not the queue in the
// database any more (spec §5.2).
func (s *Server) reorder(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	person := auth.FromContext(ctx)
	if err := r.ParseForm(); err != nil {
		refuse(w, http.StatusBadRequest, say.ErrOrderUnreadable)
		return
	}
	var ids []int64
	for _, part := range strings.Split(r.PostFormValue("ids"), ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, err := strconv.ParseInt(part, 10, 64)
		if err != nil {
			s.answerStale(w, r)
			return
		}
		ids = append(ids, id)
	}

	err := s.deps.Store.Reorder(ctx, person, ids)
	if errors.Is(err, store.ErrStale) {
		s.answerStale(w, r)
		return
	}
	if err != nil {
		slog.Error("the queue could not be reordered", "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrReorderFailed)
		return
	}

	v := s.viewOf(ctx, person, space(r))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(s.piece("queue", v))
	s.notify()
}

// answerStale answers a reorder with the queue as it is now.
func (s *Server) answerStale(w http.ResponseWriter, r *http.Request) {
	person := auth.FromContext(r.Context())
	v := s.viewOf(r.Context(), person, space(r))
	v.Message = say.ErrQueueChanged
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusConflict)
	w.Write(s.piece("queue", v))
}
