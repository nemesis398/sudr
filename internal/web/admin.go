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
	"github.com/nemesis398/sudr/internal/say"
	"github.com/nemesis398/sudr/internal/store"
)

// engineTimeout is how long the check of an engine waits for its answer.
//
// The check is a button and not the page, because an engine that is busy
// answers in seconds and the page has to answer in a millisecond
// (spec §6).
const engineTimeout = 2 * time.Second

// adminView is what the panel of the admin shows: the accounts, the state of
// the service and the housekeeping (spec §6).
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
	// Engines are the answers of the engines, after a check.
	Engines []engineRow
	// House is the list of the jobs that need a person.
	House []adminJob

	// The words of the page.
	AccountsTitle  string
	StateTitle     string
	HouseTitle     string
	NewTitle       string
	PasswordTitle  string
	HouseEmpty     string
	UserLabel      string
	NameLabel      string
	PasswordLabel  string
	Recordings     string
	Save           string
	NewSubmit      string
	PasswordSubmit string
	MakeAdmin      string
	NoAdmin        string
	SwitchOff      string
	SwitchOn       string
	EnginesBtn     string
	JobLabel       string
	WhoseLabel     string
	StateLabel     string
	ReasonLabel    string
	Requeue        string
	Retry          string
}

// adminAccount is one account of the panel.
type adminAccount struct {
	Username    string
	DisplayName string
	Recordings  int
	Admin       bool
	Disabled    bool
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

// adminOf reads what the panel of the admin shows.
func (s *Server) adminOf(ctx context.Context) adminView {
	v := adminView{
		AccountsTitle:  say.SecAdminAccounts,
		StateTitle:     say.SecAdminState,
		HouseTitle:     say.SecAdminHouse,
		NewTitle:       say.SecAdminNew,
		PasswordTitle:  say.SecAdminPassword,
		HouseEmpty:     say.AdminHouseEmpty,
		UserLabel:      say.SignInUser,
		NameLabel:      say.ProfileName,
		PasswordLabel:  say.ProfilePassword,
		Recordings:     say.AdminRecordings,
		Save:           say.ProfileSave,
		NewSubmit:      say.AdminNewSubmit,
		PasswordSubmit: say.AdminPasswordSubmit,
		MakeAdmin:      say.AdminMake,
		NoAdmin:        say.AdminNo,
		SwitchOff:      say.AdminSwitchOff,
		SwitchOn:       say.AdminSwitchOn,
		EnginesBtn:     say.AdminEngines,
		JobLabel:       say.AdminJob,
		WhoseLabel:     say.AdminWhose,
		StateLabel:     say.AdminState,
		ReasonLabel:    say.AdminReason,
		Requeue:        say.AdminRequeue,
		Retry:          say.AdminRetry,
	}
	if s.deps.Store == nil {
		return v
	}

	accounts, err := s.deps.Store.ListAccounts(ctx)
	if err != nil {
		slog.Error("the accounts could not be read", "error", err)
		return v
	}
	counts, err := s.deps.Store.CountsByOwner(ctx)
	if err != nil {
		slog.Error("the recordings could not be counted", "error", err)
		return v
	}
	for _, a := range accounts {
		v.Accounts = append(v.Accounts, adminAccount{
			Username:    a.Username,
			DisplayName: a.DisplayName,
			Recordings:  counts[a.Username],
			Admin:       a.IsAdmin,
			Disabled:    a.IsDisabled,
		})
	}

	v.Engines = s.enginesOf()
	v.Disk = diskOf(s.deps.StateDir)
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
// admin of the service, not a reader of the household's recordings
// (spec §6).
func (s *Server) houseOf(ctx context.Context) []adminJob {
	out := []adminJob{}
	if s.deps.Store == nil {
		return out
	}

	// The recordings that wait for their archive.
	pending, err := s.deps.Store.PendingArchive(ctx)
	if err != nil {
		slog.Error("the recordings that wait for an archive could not be read", "error", err)
		return out
	}
	for _, j := range pending {
		out = append(out, adminJob{
			ID:     j.ID,
			Owner:  j.Owner,
			State:  j.State,
			Reason: j.ArchiveError,
			Action: "retry",
		})
	}

	// The recordings whose worker died: they are in the running state, and
	// no worker holds them.
	running, err := s.deps.Store.Running(ctx)
	if err != nil {
		slog.Error("the running recordings could not be read", "error", err)
		return out
	}
	atEngine := map[int64]bool{}
	if s.deps.Queue != nil {
		atEngine = s.deps.Queue.AtEngine()
	}
	for _, j := range running {
		if atEngine[j.ID] {
			continue
		}
		out = append(out, adminJob{
			ID:     j.ID,
			Owner:  j.Owner,
			State:  j.State,
			Reason: say.AdminHung,
			Action: "requeue",
		})
	}
	return out
}

// admin asks for the admin flag before the panel.
//
// A person who is not an admin gets a refusal and not a page that hides
// things (spec §6).
func (s *Server) admin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		person := auth.FromContext(r.Context())
		if !s.isAdmin(r.Context(), person) {
			refuse(w, http.StatusForbidden, say.ErrNotAdmin)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isAdmin tells whether a person is an admin. A switched-off account is no
// admin, whatever its flag says.
func (s *Server) isAdmin(ctx context.Context, person string) bool {
	if s.deps.Store == nil {
		return false
	}
	account, ok, err := s.deps.Store.Account(ctx, person)
	if err != nil {
		slog.Error("the account could not be read", "error", err)
		return false
	}
	return ok && account.IsAdmin && !account.IsDisabled
}

// adminAccount makes a local account with a username and a password.
//
// The username goes through the slug of the name, so that it is a name like
// every other (spec §3.2).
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
			refuse(w, http.StatusConflict, say.ErrAccountExists)
			return
		}
		slog.Error("the account could not be made", "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
		return
	}
	answer(w, say.ProfileSaved)
}

// adminPassword gives an account a password of its own.
func (s *Server) adminPassword(w http.ResponseWriter, r *http.Request) {
	username, hash, ok := s.accountForm(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if err := s.deps.Store.SetPassword(ctx, username, hash); err != nil {
		refuseAccountWrite(w, "the password could not be saved", err)
		return
	}
	// A new password ends the sessions of the account. The admin who sets
	// their own keeps the session they set it in.
	var err error
	if username == auth.FromContext(ctx) {
		err = s.renewSession(ctx, w, username)
	} else {
		err = s.endSessions(ctx, username)
	}
	if err != nil {
		slog.Error("the sessions could not be ended", "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
		return
	}
	answer(w, say.ProfileSaved)
}

// accountForm reads the form of a password: the username of the account and
// the hash of the password.
//
// The refusals are the same in both places that read such a form: a name
// that cannot be an account, a password that is not there and a hash that
// cannot be made.
func (s *Server) accountForm(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	if err := r.ParseForm(); err != nil {
		refuse(w, http.StatusBadRequest, say.ErrActionFailed)
		return "", "", false
	}
	username, ok := slug(r.PostFormValue("username"))
	if !ok {
		refuse(w, http.StatusBadRequest, say.ErrSignInName)
		return "", "", false
	}
	password := r.PostFormValue("password")
	if password == "" {
		refuse(w, http.StatusBadRequest, say.ErrPasswordEmpty)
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
		refuse(w, http.StatusBadRequest, say.ErrActionFailed)
		return
	}
	if (action == "admin" || action == "disable") && username == auth.FromContext(r.Context()) {
		refuse(w, http.StatusConflict, say.ErrOwnFlags)
		return
	}
	switch action {
	case "name":
		name := strings.TrimSpace(r.PostFormValue("name"))
		if name == "" {
			refuse(w, http.StatusBadRequest, say.ErrNameEmpty)
			return
		}
		if err := s.deps.Store.RenameAccount(r.Context(), username, name); err != nil {
			refuseAccountWrite(w, "the name could not be changed", err)
			return
		}
	case "admin":
		if err := s.deps.Store.SetAdmin(r.Context(), username, r.PostFormValue("admin") == "on"); err != nil {
			refuseAccountWrite(w, "the admin flag could not be changed", err)
			return
		}
	case "disable":
		off := r.PostFormValue("disabled") == "on"
		if err := s.deps.Store.SetDisabled(r.Context(), username, off); err != nil {
			refuseAccountWrite(w, "the account could not be switched", err)
			return
		}
		// The sessions of a switched-off account end, so that letting it in
		// again does not bring them back.
		if off {
			if err := s.endSessions(r.Context(), username); err != nil {
				slog.Error("the sessions could not be ended", "error", err)
				refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
				return
			}
		}
	default:
		refuse(w, http.StatusNotFound, say.ErrNoSuch)
		return
	}
	answer(w, say.ProfileSaved)
}

// refuseAccountWrite answers the failure of a write to an account: a 404 for
// an account that is not there, and a logged 500 for anything else.
func refuseAccountWrite(w http.ResponseWriter, what string, err error) {
	if errors.Is(err, store.ErrNoAccount) {
		refuse(w, http.StatusNotFound, say.ErrNoAccount)
		return
	}
	slog.Error(what, "error", err)
	refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
}

// housekeeping does what the admin asks of a job that needs a person: a hung
// job goes back into the queue, and a refused archive is tried again.
func (s *Server) housekeeping(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		refuse(w, http.StatusBadRequest, say.ErrActionFailed)
		return
	}
	id, ok := jobID(r.PostFormValue("job"))
	if !ok {
		refuse(w, http.StatusBadRequest, say.ErrNoSuch)
		return
	}
	switch r.PostFormValue("action") {
	case "requeue":
		// A recording that a worker holds is not hung. The panel may show
		// an old state, and a second worker would transcribe it again.
		if s.deps.Queue != nil && s.deps.Queue.AtEngine()[id] {
			refuse(w, http.StatusConflict, say.ErrNotRunning)
			return
		}
		if err := s.deps.Store.Requeue(r.Context(), id, true); err != nil {
			if errors.Is(err, store.ErrState) {
				refuse(w, http.StatusConflict, say.ErrNotRunning)
				return
			}
			slog.Error("the recording could not be requeued", "id", id, "error", err)
			refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
			return
		}
		// The queue has to know that there is something to do.
		if s.deps.Queue != nil {
			s.deps.Queue.Wake()
		}
	case "retry":
		if s.deps.Mover == nil {
			refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
			return
		}
		if err := s.deps.Mover.RetryOne(r.Context(), id); err != nil {
			if errors.Is(err, archive.ErrNotWaiting) {
				refuse(w, http.StatusConflict, say.ErrNotWaiting)
				return
			}
			slog.Error("the archive could not be tried again", "id", id, "error", err)
			refuse(w, http.StatusBadGateway, say.ErrArchiveNoAnswer)
			return
		}
	default:
		refuse(w, http.StatusNotFound, say.ErrNoSuch)
		return
	}
	answer(w, say.ProfileSaved)
}

// checkEngines asks every engine whether it answers, and keeps what came
// back, so that the page shows it.
//
// The check is a write of its own, so that the page itself stays quick
// (spec §6).
func (s *Server) checkEngines(w http.ResponseWriter, r *http.Request) {
	rows := make([]engineRow, 0, len(s.cfg.Instances))
	for _, base := range s.cfg.Instances {
		rows = append(rows, askEngine(r.Context(), base))
	}
	s.mu.Lock()
	s.engines = rows
	s.mu.Unlock()
	answer(w, fmt.Sprintf(say.AdminEnginesAnswer, len(rows)))
}

// enginesOf gives the answers of the last check of the engines.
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
		row.Answer = fmt.Sprintf(say.AdminEngineNoAnswer, err)
		return row
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		row.Answer = fmt.Sprintf(say.AdminEngineNoAnswer, err)
		return row
	}
	defer resp.Body.Close()
	row.Answer = fmt.Sprintf(say.AdminEngineAnswer, resp.StatusCode)
	return row
}

// diskOf says how much room the disk of the state directory has.
func diskOf(path string) string {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return fmt.Sprintf(say.AdminUnknown, err)
	}
	free := st.Bavail * uint64(st.Bsize)
	total := st.Blocks * uint64(st.Bsize)
	return fmt.Sprintf(say.AdminDisk, size(free), size(total))
}

// memoryOf says how much memory the service holds.
//
// The memory comes from /proc/self/statm and not from runtime.ReadMemStats,
// which stops the world and would cost more than the page it is asked for
// (spec §6).
func memoryOf() string {
	data, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return fmt.Sprintf(say.AdminUnknown, err)
	}
	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return fmt.Sprintf(say.AdminUnknown, errors.New("the statm file holds no number"))
	}
	pages, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil {
		return fmt.Sprintf(say.AdminUnknown, err)
	}
	return fmt.Sprintf(say.AdminMemory, size(pages*uint64(os.Getpagesize())))
}

// workersOf says how many of the workers are busy.
func workersOf(q *queue.Queue) string {
	if q == nil {
		return fmt.Sprintf(say.AdminWorkers, 0, 0)
	}
	status := q.Status()
	return fmt.Sprintf(say.AdminWorkers, busyOf(status), len(status))
}

// jobsOf says how many recordings wait, run and are done.
func jobsOf(ctx context.Context, st *store.Store) string {
	counts, err := st.CountsByState(ctx)
	if err != nil {
		slog.Error("the recordings could not be counted", "error", err)
		return fmt.Sprintf(say.AdminJobs, 0, 0, 0)
	}
	waiting := counts[store.StateQueued] + counts[store.StatePaused]
	return fmt.Sprintf(say.AdminJobs, waiting, counts[store.StateRunning], counts[store.StateDone])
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
