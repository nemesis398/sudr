// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nemesis398/sudr/internal/archive"
	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/queue"
	"github.com/nemesis398/sudr/internal/store"
)

const (
	enginesAskedText   = "Asked %s."
	engineAnsweredText = "answered %d"
	engineNoAnswerText = "no answer: %v"
	hungText           = "the worker died"
	archiveReasonText  = "the archive refused it: %s"
	diskText           = "disk · %s free of %s"
	memoryText         = "memory · %s"
	workersText        = "workers · %d of %d busy"
	jobsText           = "jobs · %d waiting · %d running · %d done"
	unknownText        = "unknown: %v"
	notAdminText       = "This page is for the admins."
	accountTakenText   = "There is already an account with that name."

	// ownFlagsText refuses a change of the admin's own flags: an admin who
	// switched themselves off or took their own flag could leave the house
	// without a panel.
	ownFlagsText = "You cannot switch off your own account or take your own admin flag."

	// ownPasswordText refuses the admin's own name in the panel's password
	// form: the profile changes the own password, and it asks for the
	// current one.
	ownPasswordText = "Change your own password on your profile."

	// notRunningText refuses to put a recording back into the queue when no
	// worker has lost it: the panel showed an old state.
	notRunningText = "That recording is not hung, so it was not put back into the queue. Reload the page."

	// notWaitingText refuses a retry of a recording that does not wait for an
	// archive: the panel showed an old state, or another move of it is under
	// way.
	notWaitingText = "That recording does not wait for an archive, or it is being moved right now, so nothing was tried again. Reload the page."
)

// engineTimeout is how long the check of an engine waits for its answer.
//
// The check is a button and not the page, because an engine that is busy
// answers in seconds and the page has to answer in a millisecond.
const engineTimeout = 2 * time.Second

// adminView is what the panel of the admin shows: the accounts, the state of
// the service and the housekeeping.
type adminView struct {
	// Accounts is the household, with the number of recordings of each.
	Accounts []adminAccount
	// Disk says how much room the disk of the state directory has.
	Disk string
	// Memory says how much memory the service holds.
	Memory string
	// Workers says how many of the workers are busy.
	Workers string
	// Jobs says how many recordings wait, run and are done.
	Jobs string
	// Engines are the engines' answers, after a check.
	Engines []engineRow
	// House is the list of the jobs that need a person.
	House []adminJob
}

// adminAccount is one account of the panel.
type adminAccount struct {
	Username    string
	DisplayName string
	Recordings  int
	Admin       bool
	Disabled    bool
	// Own says the row is the account of the admin who reads the panel. The
	// service refuses an admin who switches off or un-admins their own
	// account, so the row does not offer it.
	Own bool
}

// adminJob is one job that needs a person.
type adminJob struct {
	ID     int64
	Owner  string
	State  string
	Reason string
	// Action says what the admin may do with it: back into the queue, or
	// try the archive again.
	Action string
}

// engineRow is what one engine answered.
type engineRow struct {
	Base   string
	Answer string
}

// adminOf reads what the panel of the admin shows. The person is the admin
// who reads it: their own row carries no toggles.
func (s *Server) adminOf(ctx context.Context, person string) adminView {
	var v adminView

	accounts, err := s.deps.Store.ListAccounts(ctx)
	if err != nil {
		slog.Error("read accounts", "error", err)
		return v
	}
	counts, err := s.deps.Store.CountsByOwner(ctx)
	if err != nil {
		slog.Error("count recordings", "error", err)
		return v
	}
	for _, a := range accounts {
		v.Accounts = append(v.Accounts, adminAccount{
			Username:    a.Username,
			DisplayName: a.DisplayName,
			Recordings:  counts[a.Username],
			Admin:       a.IsAdmin,
			Disabled:    a.IsDisabled,
			Own:         a.Username == person,
		})
	}

	v.Engines = s.enginesOf()
	v.Disk = diskOf(s.cfg.StateDir)
	v.Memory = memoryOf()
	v.Workers = workersOf(s.deps.Queue)
	v.Jobs = jobsOf(ctx, s.deps.Store)
	v.House = s.houseOf(ctx)
	return v
}

// houseOf is the list of the jobs that need a person: the ones whose worker
// died, and the ones whose archive refused them.
//
// The list names the job and the reason, and nothing else: an admin is an
// admin of the service, not a reader of the household's recordings.
func (s *Server) houseOf(ctx context.Context) []adminJob {
	out := []adminJob{}

	// The recordings that wait for their archive.
	pending, err := s.deps.Store.PendingArchive(ctx)
	if err != nil {
		slog.Error("list pending archives", "error", err)
		return out
	}
	for _, j := range pending {
		reason := ""
		if j.ArchiveError != "" {
			reason = fmt.Sprintf(archiveReasonText, j.ArchiveError)
		}
		out = append(out, adminJob{
			ID:     j.ID,
			Owner:  j.Owner,
			State:  j.State,
			Reason: reason,
			Action: "retry",
		})
	}

	// The recordings whose worker died: they are in the running state, and
	// no worker holds them.
	running, err := s.deps.Store.Running(ctx)
	if err != nil {
		slog.Error("read running recordings", "error", err)
		return out
	}
	atEngine := s.deps.Queue.AtEngine()
	for _, j := range running {
		if atEngine[j.ID] {
			continue
		}
		out = append(out, adminJob{
			ID:     j.ID,
			Owner:  j.Owner,
			State:  j.State,
			Reason: hungText,
			Action: "requeue",
		})
	}
	return out
}

// admin asks for the admin flag before the panel.
//
// A person who is not an admin gets a refusal and not a page that hides
// things.
func (s *Server) admin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		person := auth.FromContext(r.Context())
		if !s.isAdmin(r.Context(), person) {
			refuse(w, http.StatusForbidden, notAdminText)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isAdmin tells whether a person is an admin. A switched-off account is no
// admin, whatever its flag says.
func (s *Server) isAdmin(ctx context.Context, person string) bool {
	account, ok, err := s.deps.Store.Account(ctx, person)
	if err != nil {
		slog.Error("read account", "error", err)
		return false
	}
	return ok && account.IsAdmin && !account.IsDisabled
}

// adminAccount makes a local account with a username and a password.
//
// The username goes through the slug of the name, so that it is a name like
// every other.
func (s *Server) adminAccount(w http.ResponseWriter, r *http.Request) {
	username, hash, ok := s.accountForm(w, r)
	if !ok {
		return
	}
	display := strings.TrimSpace(r.PostFormValue("name"))
	if display == "" {
		display = username
	}
	_, err := s.deps.Store.MakeAccount(r.Context(), store.Account{
		Username:     username,
		DisplayName:  display,
		PasswordHash: hash,
	})
	if err != nil {
		if errors.Is(err, store.ErrAccountExists) {
			refuse(w, http.StatusConflict, accountTakenText)
			return
		}
		slog.Error("make account", "error", err)
		refuse(w, http.StatusInternalServerError, saveFailedText)
		return
	}
	answer(w, savedText)
}

// adminPassword gives another account a password of its own.
//
// The admin's own account is refused: the profile changes the own password,
// and it asks for the current one, so that a session left open on a shared
// device cannot lock the admin out. The refusal comes before the hash, so
// that it costs nothing.
func (s *Server) adminPassword(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := r.ParseForm(); err != nil {
		refuse(w, http.StatusBadRequest, saveFailedText)
		return
	}
	if own, ok := slug(r.PostFormValue("username")); ok && own == auth.FromContext(ctx) {
		refuse(w, http.StatusConflict, ownPasswordText)
		return
	}
	username, hash, ok := s.accountForm(w, r)
	if !ok {
		return
	}
	if err := s.deps.Store.SetPassword(ctx, username, hash); err != nil {
		refuseAccountWrite(w, "save password", err)
		return
	}
	// A new password ends the sessions of the account.
	if err := s.endSessions(ctx, username); err != nil {
		slog.Error("end sessions", "error", err)
		refuse(w, http.StatusInternalServerError, saveFailedText)
		return
	}
	answer(w, savedText)
}

// accountForm reads the form of a password: the username of the account and
// the hash of the password.
//
// The refusals are the same in both places that read such a form: a name
// that cannot be an account, a password that is not there and a hash that
// cannot be made.
func (s *Server) accountForm(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	if err := r.ParseForm(); err != nil {
		refuse(w, http.StatusBadRequest, saveFailedText)
		return "", "", false
	}
	username, ok := slug(r.PostFormValue("username"))
	if !ok {
		refuse(w, http.StatusBadRequest, badNameText)
		return "", "", false
	}
	password := r.PostFormValue("password")
	if password == "" {
		refuse(w, http.StatusBadRequest, passwordEmptyText)
		return "", "", false
	}
	hash, ok := hashOf(r.Context(), w, password)
	if !ok {
		return "", "", false
	}
	return username, hash, true
}

// adminChange changes an account: its display name, its admin flag or its
// switched-off flag.
//
// The admin's own flags are not changed here: an admin who switched
// themselves off or took their own flag would lose the panel, and the last
// admin would take it from the whole house. Another admin can do it.
func (s *Server) adminChange(w http.ResponseWriter, r *http.Request) {
	username := r.PathValue("username")
	action := r.PathValue("action")
	if err := r.ParseForm(); err != nil {
		refuse(w, http.StatusBadRequest, saveFailedText)
		return
	}
	if (action == "admin" || action == "disable") && username == auth.FromContext(r.Context()) {
		refuse(w, http.StatusConflict, ownFlagsText)
		return
	}
	switch action {
	case "name":
		name := strings.TrimSpace(r.PostFormValue("name"))
		if name == "" {
			refuse(w, http.StatusBadRequest, nameEmptyText)
			return
		}
		if err := s.deps.Store.RenameAccount(r.Context(), username, name); err != nil {
			refuseAccountWrite(w, "change name", err)
			return
		}
	case "admin":
		if err := s.deps.Store.SetAdmin(r.Context(), username, r.PostFormValue("admin") == "on"); err != nil {
			refuseAccountWrite(w, "change admin flag", err)
			return
		}
	case "disable":
		off := r.PostFormValue("disabled") == "on"
		if err := s.deps.Store.SetDisabled(r.Context(), username, off); err != nil {
			refuseAccountWrite(w, "switch account", err)
			return
		}
		// The sessions of a switched-off account end, so that letting it in
		// again does not bring them back.
		if off {
			if err := s.endSessions(r.Context(), username); err != nil {
				slog.Error("end sessions", "error", err)
				refuse(w, http.StatusInternalServerError, saveFailedText)
				return
			}
		}
	default:
		refuse(w, http.StatusNotFound, noSuchText)
		return
	}
	answer(w, savedText)
}

// refuseAccountWrite answers the failure of a write to an account: a 404 for
// an account that is not there, and a logged 500 for anything else.
func refuseAccountWrite(w http.ResponseWriter, what string, err error) {
	if errors.Is(err, store.ErrNoAccount) {
		refuse(w, http.StatusNotFound, noAccountText)
		return
	}
	slog.Error(what, "error", err)
	refuse(w, http.StatusInternalServerError, saveFailedText)
}

// housekeeping does what the admin asks of a job that needs a person: a hung
// job goes back into the queue, and a refused archive is tried again.
func (s *Server) housekeeping(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		refuse(w, http.StatusBadRequest, actionFailedText)
		return
	}
	id, ok := jobID(r.PostFormValue("job"))
	if !ok {
		refuse(w, http.StatusBadRequest, noSuchText)
		return
	}
	switch r.PostFormValue("action") {
	case "requeue":
		// A recording that a worker holds is not hung. The panel may show
		// an old state, and a second worker would transcribe it again.
		if s.deps.Queue.AtEngine()[id] {
			refuse(w, http.StatusConflict, notRunningText)
			return
		}
		if err := s.deps.Store.Requeue(r.Context(), id, true); err != nil {
			if errors.Is(err, store.ErrState) {
				refuse(w, http.StatusConflict, notRunningText)
				return
			}
			slog.Error("requeue recording", "id", id, "error", err)
			refuse(w, http.StatusInternalServerError, actionFailedText)
			return
		}
		// The queue has to know that there is something to do.
		s.deps.Queue.Wake()
	case "retry":
		if s.deps.Mover == nil {
			refuse(w, http.StatusInternalServerError, actionFailedText)
			return
		}
		if err := s.deps.Mover.RetryOne(r.Context(), id); err != nil {
			if errors.Is(err, archive.ErrNotWaiting) {
				refuse(w, http.StatusConflict, notWaitingText)
				return
			}
			slog.Error("retry archive", "id", id, "error", err)
			refuse(w, http.StatusBadGateway, archiveNoAnswerText)
			return
		}
	default:
		refuse(w, http.StatusNotFound, noSuchText)
		return
	}
	answer(w, savedText)
}

// checkEngines asks every engine whether it answers, and keeps what came
// back, so that the page shows it.
//
// The check is a write of its own, so that the page itself stays quick.
func (s *Server) checkEngines(w http.ResponseWriter, r *http.Request) {
	rows := make([]engineRow, 0, len(s.cfg.Instances))
	for _, base := range s.cfg.Instances {
		rows = append(rows, askEngine(r.Context(), base))
	}
	s.mu.Lock()
	s.engines = rows
	s.mu.Unlock()
	answer(w, fmt.Sprintf(enginesAskedText, count(len(rows), "engine", "engines")))
}

// enginesOf gives the engines' answers to the last check.
func (s *Server) enginesOf() []engineRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.engines
}

// askEngine asks one engine whether it answers.
func askEngine(ctx context.Context, base string) engineRow {
	row := engineRow{Base: base}
	ctx, cancel := context.WithTimeout(ctx, engineTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base, nil)
	if err != nil {
		row.Answer = fmt.Sprintf(engineNoAnswerText, err)
		return row
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		row.Answer = fmt.Sprintf(engineNoAnswerText, err)
		return row
	}
	defer resp.Body.Close()
	row.Answer = fmt.Sprintf(engineAnsweredText, resp.StatusCode)
	return row
}

// diskOf says how much room the disk of the state directory has.
func diskOf(path string) string {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return fmt.Sprintf(unknownText, err)
	}
	free := st.Bavail * uint64(st.Bsize)
	total := st.Blocks * uint64(st.Bsize)
	return fmt.Sprintf(diskText, size(free), size(total))
}

// memoryOf says how much memory the service holds.
//
// The memory comes from /proc/self/statm and not from runtime.ReadMemStats,
// which stops the world and would cost more than the page it is asked for.
func memoryOf() string {
	data, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return fmt.Sprintf(unknownText, err)
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return fmt.Sprintf(unknownText, errors.New("the statm file holds no number"))
	}
	pages, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return fmt.Sprintf(unknownText, err)
	}
	return fmt.Sprintf(memoryText, size(pages*uint64(os.Getpagesize())))
}

// workersOf says how many of the workers are busy.
func workersOf(q *queue.Queue) string {
	status := q.Status()
	return fmt.Sprintf(workersText, busyOf(status), len(status))
}

// jobsOf says how many recordings wait, run and are done.
func jobsOf(ctx context.Context, st *store.Store) string {
	counts, err := st.CountsByState(ctx)
	if err != nil {
		slog.Error("count recordings", "error", err)
		return fmt.Sprintf(jobsText, 0, 0, 0)
	}
	waiting := counts[store.StateQueued] + counts[store.StatePaused]
	return fmt.Sprintf(jobsText, waiting, counts[store.StateRunning], counts[store.StateDone])
}

// size is a number of bytes the way the panel shows it: MB below a gigabyte
// and GB above it.
func size(n uint64) string {
	const gb = 1 << 30
	if n >= gb {
		return strconv.FormatFloat(float64(n)/gb, 'f', 1, 64) + " GB"
	}
	return strconv.FormatUint(n/(1<<20), 10) + " MB"
}
