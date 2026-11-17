// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"io/fs"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/say"
	"github.com/nemesis398/sudr/internal/store"
	webassets "github.com/nemesis398/sudr/web"
)

// The profile holds the person: the display name, the username, the numbers
// and the sign-out.
func TestTheProfileHoldsThePerson(t *testing.T) {
	w := newWorld(t, "alice")
	ctx := context.Background()
	if _, err := w.store.MakeAccount(ctx, store.Account{Username: "alice", DisplayName: "Alice Example"}); err != nil {
		t.Fatal(err)
	}
	// Two recordings of the person, one of them with a transcript, and one
	// of somebody else.
	createJob(t, w, "alice", "interview.wav", 120)
	done := createJob(t, w, "alice", "meeting.wav", 60)
	saveTranscript(t, w, done, 60, 120)
	createJob(t, w, "bob", "song.wav", 30)

	body := w.get(t, "/profile").Body.String()
	for _, want := range []string{
		"Alice Example",
		"alice",
		"2 recordings · 120 words · 3 minutes",
		say.ProfileName,
		say.ProfilePassword,
		say.ProfileSignOut,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the profile lacks %q", want)
		}
	}
}

// The display name is the person's own. The username stays: it is a path and
// a column, and changing it would take the recordings with it.
func TestTheProfileRenamesThePerson(t *testing.T) {
	w := newWorld(t, "alice")
	ctx := context.Background()
	if _, err := w.store.MakeAccount(ctx, store.Account{Username: "alice", DisplayName: "Alice Example"}); err != nil {
		t.Fatal(err)
	}

	rec := w.post(t, "/profile/name", url.Values{"name": {"Alice B."}}.Encode())
	if rec.Code != http.StatusOK {
		t.Fatalf("the save answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	account, ok, err := w.store.Account(ctx, "alice")
	if err != nil || !ok {
		t.Fatalf("the account is not there: ok=%v err=%v", ok, err)
	}
	if account.DisplayName != "Alice B." {
		t.Errorf("the display name is %q, want Alice B.", account.DisplayName)
	}

	// A name that is empty is refused.
	rec = w.post(t, "/profile/name", url.Values{"name": {" "}}.Encode())
	if rec.Code != http.StatusBadRequest {
		t.Errorf("an empty name answered %d, want 400", rec.Code)
	}
}

// The password opens the second door. It is written twice, because a
// password that is typed wrong locks the person out of their own
// recordings, and an installation without a provider has no other way in.
func TestTheProfileSetsThePassword(t *testing.T) {
	w := newWorld(t, "alice")
	ctx := context.Background()
	if _, err := w.store.MakeAccount(ctx, store.Account{Username: "alice", DisplayName: "Alice Example"}); err != nil {
		t.Fatal(err)
	}

	// Two passwords that are not the same are refused.
	rec := w.post(t, "/profile/password", url.Values{
		"password":  {"the password"},
		"password2": {"another password"},
	}.Encode())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("the two passwords answered %d, want 400", rec.Code)
	}

	rec = w.post(t, "/profile/password", url.Values{
		"password":  {"the password"},
		"password2": {"the password"},
	}.Encode())
	if rec.Code != http.StatusOK {
		t.Fatalf("the save answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	account, _, err := w.store.Account(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if !auth.CheckPassword(account.PasswordHash, "the password") {
		t.Error("the password does not open the door")
	}
	// The page says that the account has a password now.
	if !strings.Contains(w.get(t, "/profile").Body.String(), say.ProfileHas) {
		t.Error("the profile does not say that the account has a password")
	}
}

// The danger zone takes the recordings of the person away and nobody else's.
// The account stays: it is the person's, and not a recording.
func TestTheDangerZoneTakesTheRecordingsAway(t *testing.T) {
	w := newWorld(t, "alice")
	ctx := context.Background()
	if _, err := w.store.MakeAccount(ctx, store.Account{Username: "alice", DisplayName: "Alice Example"}); err != nil {
		t.Fatal(err)
	}
	mine := createJob(t, w, "alice", "interview.wav", 120)
	other := createJob(t, w, "bob", "song.wav", 30)

	rec := w.post(t, "/profile/delete", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("the deletion answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if _, err := w.store.Job(ctx, mine); err == nil {
		t.Error("the recording of the person is still there")
	}
	if _, err := w.store.Job(ctx, other); err != nil {
		t.Errorf("the recording of somebody else is gone: %v", err)
	}
	if _, ok, err := w.store.Account(ctx, "alice"); err != nil || !ok {
		t.Errorf("the account is gone: ok=%v err=%v", ok, err)
	}
}

// The link of the house's sign-in is taken away again, and the account is
// then a local one.
func TestTheProfileTakesTheLinkAway(t *testing.T) {
	w := newWorld(t, "alice")
	ctx := context.Background()
	if _, err := w.store.MakeAccount(ctx, store.Account{
		Username:     "alice",
		DisplayName:  "Alice Example",
		ProviderName: "alice",
	}); err != nil {
		t.Fatal(err)
	}

	rec := w.post(t, "/profile/link/remove", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("the removal answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	account, _, err := w.store.Account(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if account.ProviderName != "" {
		t.Errorf("the account still carries the provider's name %q", account.ProviderName)
	}
}

// Every form that the script sends is a POST, as the panel's are: a submit
// before the script has loaded must never put a field, and a password least
// of all, into the URL.
func TestTheFormsThatWritePost(t *testing.T) {
	names, err := fs.Glob(webassets.Assets, "templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	formTag := regexp.MustCompile(`<form[^>]*>`)
	for _, name := range names {
		page, err := fs.ReadFile(webassets.Assets, name)
		if err != nil {
			t.Fatal(err)
		}
		for _, form := range formTag.FindAllString(string(page), -1) {
			if strings.Contains(form, "data-post=") && !strings.Contains(form, `method="post"`) {
				t.Errorf("%s: %s is not a POST", name, form)
			}
		}
	}
}
