// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/nemesis398/sudr/internal/archive"
	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/store"
)

// adminWorld is a world whose person is an admin.
func adminWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t, "alice")
	if _, err := w.store.MakeAccount(context.Background(), store.Account{
		Username:    "alice",
		DisplayName: "Alice Example",
		IsAdmin:     true,
	}); err != nil {
		t.Fatal(err)
	}
	return w
}

// Only an admin reaches the panel: a person who is not one gets a refusal
// and not a page that hides things.
func TestOnlyAnAdminReachesThePanel(t *testing.T) {
	// A person who is not an admin.
	w := newWorld(t, "alice")
	if _, err := w.store.MakeAccount(context.Background(), store.Account{
		Username: "alice", DisplayName: "Alice Example",
	}); err != nil {
		t.Fatal(err)
	}
	rec := w.get(t, "/admin")
	if rec.Code != http.StatusForbidden {
		t.Errorf("the panel answered %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), notAdminText) {
		t.Errorf("the answer lacks %q", notAdminText)
	}

	// An admin.
	admin := adminWorld(t)
	rec = admin.get(t, "/admin")
	if rec.Code != http.StatusOK {
		t.Fatalf("the panel answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"alice", "Alice Example",
		"the accounts", "the state of the service", "the housekeeping",
		"disk · ", "memory · ", "workers · ", "jobs · ",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the panel lacks %q", want)
		}
	}
}

// The forms of the panel carry no action: every write needs the header with
// the token, which a plain form submit cannot send, so an action would be a
// fallback that never works. The script sends them from their data-post.
func TestThePanelFormsCarryNoAction(t *testing.T) {
	w := adminWorld(t)
	body := w.get(t, "/admin").Body.String()
	// The search form of the page frame has an action of its own, and a read
	// needs no token.
	if strings.Contains(body, `action="/admin`) {
		t.Errorf("a form of the panel carries an action: %s", body)
	}
	if !strings.Contains(body, `data-post="/admin/account"`) {
		t.Errorf("the form of the new account lost its data-post")
	}
}

// The admin may make a local account with a username and a password, and the
// account may come in with it.
func TestTheAdminMakesALocalAccount(t *testing.T) {
	w := adminWorld(t)

	rec := w.post(t, "/admin/account", url.Values{
		"username": {"bob"},
		"name":     {"Bob"},
		"password": {"the password of bob"},
	}.Encode())
	if rec.Code != http.StatusOK {
		t.Fatalf("the account answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	account, ok, err := w.store.Account(context.Background(), "bob")
	if err != nil || !ok {
		t.Fatalf("the account was not made: ok=%v err=%v", ok, err)
	}
	if account.DisplayName != "Bob" {
		t.Errorf("the display name is %q, want Bob", account.DisplayName)
	}
	if !auth.CheckPassword(account.PasswordHash, "the password of bob") {
		t.Error("the password does not open the door")
	}

	// A second account with the same name is refused.
	rec = w.post(t, "/admin/account", url.Values{
		"username": {"bob"},
		"password": {"another password"},
	}.Encode())
	if rec.Code != http.StatusConflict {
		t.Errorf("the second account answered %d, want 409", rec.Code)
	}
}

// The admin may give an account that exists a password of its own, through
// the form of the panel: an installation without a provider has no other way
// back from a forgotten password.
func TestTheAdminSetsAPassword(t *testing.T) {
	w := adminWorld(t)
	if _, err := w.store.MakeAccount(context.Background(), store.Account{
		Username: "bob", DisplayName: "Bob",
	}); err != nil {
		t.Fatal(err)
	}

	// The form is in the panel, with the accounts to choose from, and the
	// script sends it with the token: it has the path in data-post.
	body := w.get(t, "/admin").Body.String()
	at := strings.Index(body, `id="admin-password"`)
	if at < 0 {
		t.Fatalf("the panel has no section for the password: %s", body)
	}
	section := body[at:]
	for _, want := range []string{
		`data-post="/admin/account/password"`, `data-page="/admin"`,
		`name="username"`, `<option value="bob"`,
		`name="password"`, `type="password"`, "set the password",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("the password form lacks %q", want)
		}
	}

	rec := w.post(t, "/admin/account/password", url.Values{
		"username": {"bob"},
		"password": {"the new password of bob"},
	}.Encode())
	if rec.Code != http.StatusOK {
		t.Fatalf("the password answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	account, _, err := w.store.Account(context.Background(), "bob")
	if err != nil {
		t.Fatal(err)
	}
	if !auth.CheckPassword(account.PasswordHash, "the new password of bob") {
		t.Error("the new password does not open the door")
	}
}

// The admin may hand the admin flag on and take it away, and switch an
// account off and let it in again.
func TestTheAdminMovesTheFlags(t *testing.T) {
	w := adminWorld(t)
	if _, err := w.store.MakeAccount(context.Background(), store.Account{
		Username: "bob", DisplayName: "Bob",
	}); err != nil {
		t.Fatal(err)
	}

	rec := w.post(t, "/admin/account/bob/admin", url.Values{"admin": {"on"}}.Encode())
	if rec.Code != http.StatusOK {
		t.Fatalf("the flag answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	account, _, err := w.store.Account(context.Background(), "bob")
	if err != nil {
		t.Fatal(err)
	}
	if !account.IsAdmin {
		t.Error("the account is not an admin")
	}

	rec = w.post(t, "/admin/account/bob/admin", url.Values{"admin": {"off"}}.Encode())
	if rec.Code != http.StatusOK {
		t.Fatalf("the flag answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	account, _, err = w.store.Account(context.Background(), "bob")
	if err != nil {
		t.Fatal(err)
	}
	if account.IsAdmin {
		t.Error("the account is still an admin")
	}

	rec = w.post(t, "/admin/account/bob/disable", url.Values{"disabled": {"on"}}.Encode())
	if rec.Code != http.StatusOK {
		t.Fatalf("the switch answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	account, _, err = w.store.Account(context.Background(), "bob")
	if err != nil {
		t.Fatal(err)
	}
	if !account.IsDisabled {
		t.Error("the account is not switched off")
	}
}

// An admin may not switch off their own account or take their own flag: the
// house would lose its panel when the last admin did.
func TestTheLastAdminKeepsTheFlag(t *testing.T) {
	w := adminWorld(t)

	for _, tc := range []struct {
		path string
		form url.Values
	}{
		{"/admin/account/alice/disable", url.Values{"disabled": {"on"}}},
		{"/admin/account/alice/admin", url.Values{"admin": {"off"}}},
		{"/admin/account/alice/admin", url.Values{}},
	} {
		rec := w.post(t, tc.path, tc.form.Encode())
		if rec.Code != http.StatusConflict {
			t.Errorf("%s %v answered %d, want 409: %s", tc.path, tc.form, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), ownFlagsText) {
			t.Errorf("%s answered %q, want %q", tc.path, rec.Body.String(), ownFlagsText)
		}
	}
	account, _, err := w.store.Account(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if !account.IsAdmin || account.IsDisabled {
		t.Errorf("the admin's own account changed: admin %v, switched off %v", account.IsAdmin, account.IsDisabled)
	}
}

// The rename changes the display name and not the username.
func TestTheAdminRenamesTheAccount(t *testing.T) {
	w := adminWorld(t)
	if _, err := w.store.MakeAccount(context.Background(), store.Account{
		Username: "bob", DisplayName: "Bob",
	}); err != nil {
		t.Fatal(err)
	}

	rec := w.post(t, "/admin/account/bob/name", url.Values{"name": {"Bob B."}}.Encode())
	if rec.Code != http.StatusOK {
		t.Fatalf("the rename answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	account, _, err := w.store.Account(context.Background(), "bob")
	if err != nil {
		t.Fatal(err)
	}
	if account.DisplayName != "Bob B." {
		t.Errorf("the display name is %q, want Bob B.", account.DisplayName)
	}
}

// A change of an account that is not there is a 404 and not a "saved": the
// write matches no row, and the panel must not say it did something.
func TestAChangeOfANoSuchAccountIs404(t *testing.T) {
	w := adminWorld(t)

	for _, tc := range []struct {
		path string
		form url.Values
	}{
		{"/admin/account/nosuch/name", url.Values{"name": {"Nobody"}}},
		{"/admin/account/nosuch/admin", url.Values{"admin": {"on"}}},
		{"/admin/account/nosuch/disable", url.Values{"disabled": {"on"}}},
		{"/admin/account/password", url.Values{"username": {"nosuch"}, "password": {"a new password"}}},
	} {
		rec := w.post(t, tc.path, tc.form.Encode())
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s answered %d, want 404: %s", tc.path, rec.Code, rec.Body.String())
			continue
		}
		if !strings.Contains(rec.Body.String(), noAccountText) {
			t.Errorf("%s: the answer lacks %q: %s", tc.path, noAccountText, rec.Body.String())
		}
	}
	list, err := w.store.ListAccounts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Errorf("the household holds %d accounts, want 1", len(list))
	}
}

// The housekeeping holds the jobs that need a person: a recording that waits
// for its archive, and a recording whose worker died.
func TestTheHousekeepingHoldsTheJobsThatNeedAPerson(t *testing.T) {
	w := adminWorld(t)

	// A recording that waits for its archive: it is done, and its archive
	// refused it.
	waiting := createJob(t, w, "alice", "waiting.wav", 10)
	saveTranscript(t, w, waiting, 10, 100)
	if err := w.store.SetAudio(context.Background(), waiting, store.AudioPending, "", "the archive answered 507"); err != nil {
		t.Fatal(err)
	}
	// A recording whose worker died: it is in the running state, and no
	// worker holds it.
	hung := createJob(t, w, "alice", "hung.wav", 10)
	if _, err := w.store.Claim(context.Background()); err != nil {
		t.Fatal(err)
	}

	body := w.get(t, "/admin").Body.String()
	if !strings.Contains(body, fmt.Sprintf(archiveReasonText, "the archive answered 507")) {
		t.Error("the housekeeping does not hold the recording that waits for its archive")
	}
	if !strings.Contains(body, hungText) {
		t.Error("the housekeeping does not hold the recording whose worker died")
	}

	// The hung recording goes back into the queue.
	rec := w.post(t, "/admin/housekeeping", url.Values{
		"job":    {strconv.FormatInt(hung, 10)},
		"action": {"requeue"},
	}.Encode())
	if rec.Code != http.StatusOK {
		t.Fatalf("the requeue answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	job, err := w.store.Job(context.Background(), hung)
	if err != nil {
		t.Fatal(err)
	}
	if job.State != store.StateQueued {
		t.Errorf("the state is %q, want %q", job.State, store.StateQueued)
	}
}

// A stale panel can offer a button for a job that has moved on. A requeue of
// a job that is not running, and a retry of a job that does not wait for its
// archive, are refused with a sentence, and the job stays as it was.
func TestTheHousekeepingRefusesAStaleButton(t *testing.T) {
	w := adminWorld(t)
	w.server.deps.Mover = &archive.Mover{Store: w.store, StateDir: w.state}

	// A recording that still waits in the queue, with its upload.
	queued := createJob(t, w, "alice", "queued.wav", 10)
	upload := w.job(t, queued).UploadPath
	if err := os.MkdirAll(filepath.Dir(upload), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(upload, []byte("audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A recording that is done.
	finished := createJob(t, w, "alice", "done.wav", 10)
	saveTranscript(t, w, finished, 10, 100)

	for _, tc := range []struct {
		action string
		id     int64
		want   string
	}{
		{"requeue", queued, notRunningText},
		{"requeue", finished, notRunningText},
		{"retry", queued, notWaitingText},
		{"retry", finished, notWaitingText},
	} {
		before := w.job(t, tc.id)
		rec := w.post(t, "/admin/housekeeping", url.Values{
			"job":    {strconv.FormatInt(tc.id, 10)},
			"action": {tc.action},
		}.Encode())
		if rec.Code != http.StatusConflict {
			t.Errorf("%s of %d answered %d, want 409: %s", tc.action, tc.id, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("%s of %d answered %q, want %q", tc.action, tc.id, rec.Body.String(), tc.want)
		}
		after := w.job(t, tc.id)
		if after.State != before.State || after.AudioState != before.AudioState {
			t.Errorf("%s changed job %d from %q/%q to %q/%q", tc.action, tc.id,
				before.State, before.AudioState, after.State, after.AudioState)
		}
	}
	if _, err := os.Stat(upload); err != nil {
		t.Errorf("the upload of the queued recording is gone: %v", err)
	}
}

// The service refuses an admin who switches off or un-admins their own
// account, so the panel does not offer it on the admin's own row. The other
// rows keep their toggles.
func TestTheOwnRowOffersNoToggles(t *testing.T) {
	w := adminWorld(t)
	if _, err := w.store.MakeAccount(context.Background(), store.Account{
		Username: "bob", DisplayName: "Bob",
	}); err != nil {
		t.Fatal(err)
	}

	body := w.get(t, "/admin").Body.String()
	for _, path := range []string{"/admin/account/alice/admin", "/admin/account/alice/disable"} {
		if strings.Contains(body, `data-post="`+path+`"`) {
			t.Errorf("the own row offers %s", path)
		}
	}
	for _, path := range []string{"/admin/account/bob/admin", "/admin/account/bob/disable"} {
		if !strings.Contains(body, `data-post="`+path+`"`) {
			t.Errorf("the row of another account lacks %s", path)
		}
	}
	// The own row can still be renamed, and it says whose it is.
	if !strings.Contains(body, `data-post="/admin/account/alice/name"`) {
		t.Error("the own row cannot be renamed")
	}
	if !strings.Contains(body, `<span class="you">you</span>`) {
		t.Error("the own row does not say it is yours")
	}
	if strings.Count(body, `<span class="you">`) != 1 {
		t.Error("more than one row says it is yours")
	}
}

// An admin changes their own password on the profile, which asks for the
// current one, and not through the panel, which does not. The panel refuses
// the admin's own name, whichever way it is spelled, and the other sessions
// of the admin stay.
func TestAnAdminSetsTheirOwnPasswordOnTheProfile(t *testing.T) {
	for _, tc := range []struct {
		name     string
		username string
	}{
		{"the username", "alice"},
		{"another spelling", " Alice "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := storeWith(t,
				store.Account{Username: "alice", DisplayName: "Alice Example", IsAdmin: true},
				store.Account{Username: "bob", DisplayName: "Bob"},
			)
			h := localServer(t, st).Handler()
			phone := signIn(t, h, "alice")
			laptop := signIn(t, h, "alice")
			before, _, err := st.Account(context.Background(), "alice")
			if err != nil {
				t.Fatal(err)
			}

			rec := write(h, "/admin/account/password", url.Values{
				"username": {tc.username},
				"password": {"a new password"},
			}, phone)
			if rec.Code != http.StatusConflict {
				t.Fatalf("the own password answered %d, want 409: %s", rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), ownPasswordText) {
				t.Errorf("the answer lacks %q: %s", ownPasswordText, rec.Body.String())
			}
			after, _, err := st.Account(context.Background(), "alice")
			if err != nil {
				t.Fatal(err)
			}
			if after.PasswordHash != before.PasswordHash {
				t.Error("the stored password changed")
			}
			if rec := page(h, "/profile", laptop); rec.Code != http.StatusOK {
				t.Errorf("the other session answered %d, want 200", rec.Code)
			}
		})
	}
}

// The panel's password form offers the accounts of the others and not the
// admin's own.
func TestThePasswordFormLeavesTheAdminOut(t *testing.T) {
	w := adminWorld(t)
	if _, err := w.store.MakeAccount(context.Background(), store.Account{
		Username: "bob", DisplayName: "Bob",
	}); err != nil {
		t.Fatal(err)
	}
	body := w.get(t, "/admin").Body.String()
	at := strings.Index(body, `id="admin-password"`)
	if at < 0 {
		t.Fatalf("the panel has no section for the password: %s", body)
	}
	section := body[at:]
	if end := strings.Index(section, "</section>"); end >= 0 {
		section = section[:end]
	}
	if !strings.Contains(section, `<option value="bob"`) {
		t.Error("the password form does not offer bob")
	}
	if strings.Contains(section, `<option value="alice"`) {
		t.Error("the password form offers the admin's own account")
	}
}

// A new account joins the account table and the password form's list, so
// the form that makes it names both sections, and the browser draws them
// again with its own. Without that, the list kept its old names until the
// page was reloaded.
func TestANewAccountRedrawsTheLists(t *testing.T) {
	w := adminWorld(t)
	body := w.get(t, "/admin").Body.String()
	form := `data-post="/admin/account" data-page="/admin" data-also="admin-accounts admin-password"`
	if !strings.Contains(body, form) {
		t.Errorf("the form of a new account does not name the lists it changes: %s", body)
	}
	for _, id := range []string{"admin-accounts", "admin-password"} {
		if !strings.Contains(body, `<section id="`+id+`">`) {
			t.Errorf("the panel has no section %q", id)
		}
	}
}
