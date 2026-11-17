// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/say"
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
// and not a page that hides things (spec §6).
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
	if !strings.Contains(rec.Body.String(), say.ErrNotAdmin) {
		t.Errorf("the answer lacks %q", say.ErrNotAdmin)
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
		say.SecAdminAccounts, say.SecAdminState, say.SecAdminHouse,
		"disk · ", "memory · ", "workers · ", "jobs · ",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the panel lacks %q", want)
		}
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
		if !strings.Contains(rec.Body.String(), say.ErrOwnFlags) {
			t.Errorf("%s answered %q, want %q", tc.path, rec.Body.String(), say.ErrOwnFlags)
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

// The housekeeping holds the jobs that need a person: a recording that waits
// for its archive, and a recording whose worker died.
func TestTheHousekeepingHoldsTheJobsThatNeedAPerson(t *testing.T) {
	w := adminWorld(t)

	// A recording that waits for its archive: it is done, and its archive
	// refused it.
	waiting := createJob(t, w, "alice", "waiting.wav", 10)
	saveTranscript(t, w, waiting, 10, 100)
	if err := w.store.SetAudio(context.Background(), waiting, store.AudioPending, "", "the archive refused it"); err != nil {
		t.Fatal(err)
	}
	// A recording whose worker died: it is in the running state, and no
	// worker holds it.
	hung := createJob(t, w, "alice", "hung.wav", 10)
	if _, err := w.store.Claim(context.Background()); err != nil {
		t.Fatal(err)
	}

	body := w.get(t, "/admin").Body.String()
	if !strings.Contains(body, "the archive refused it") {
		t.Error("the housekeeping does not hold the recording that waits for its archive")
	}
	if !strings.Contains(body, say.AdminHung) {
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
