// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// TheAccountLives checks that an account is made, found and changed.
func TestTheAccountLives(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	if _, ok, err := s.Account(ctx, "alice"); err != nil || ok {
		t.Fatalf("an account that is not there: ok=%v err=%v", ok, err)
	}

	a, err := s.MakeAccount(ctx, Account{
		Username:    "alice",
		DisplayName: "Alice Example",
	})
	if err != nil {
		t.Fatalf("make the account: %v", err)
	}
	if a.CreatedAt.IsZero() {
		t.Error("the account has no moment")
	}

	got, ok, err := s.Account(ctx, "alice")
	if err != nil || !ok {
		t.Fatalf("the account is not there: ok=%v err=%v", ok, err)
	}
	if got.DisplayName != "Alice Example" {
		t.Errorf("the display name is %q", got.DisplayName)
	}
	if got.PasswordHash != "" {
		t.Errorf("the password hash is %q, want none", got.PasswordHash)
	}
	if got.ProviderName != "" {
		t.Errorf("the provider's name is %q, want none", got.ProviderName)
	}
	if got.IsAdmin || got.IsDisabled {
		t.Error("the account has a flag it should not have")
	}

	// The name is taken, so a second account with it is refused.
	if _, err := s.MakeAccount(ctx, Account{Username: "alice"}); !errors.Is(err, ErrAccountExists) {
		t.Errorf("a second account with the same name: %v, want %v", err, ErrAccountExists)
	}
}

// TheProviderNameFindsTheAccount checks that the provider's name finds the
// account that carries it, and that it is unique.
func TestTheProviderNameFindsTheAccount(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	if _, err := s.MakeAccount(ctx, Account{Username: "alice", DisplayName: "Alice Example"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProvider(ctx, "alice", "alice"); err != nil {
		t.Fatalf("set the provider: %v", err)
	}

	got, ok, err := s.AccountByProvider(ctx, "alice")
	if err != nil || !ok {
		t.Fatalf("the account of the provider is not there: ok=%v err=%v", ok, err)
	}
	if got.Username != "alice" {
		t.Errorf("the account is %q", got.Username)
	}

	// Another account may not take the name.
	if _, err := s.MakeAccount(ctx, Account{Username: "carol", DisplayName: "Carol"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProvider(ctx, "carol", "alice"); !errors.Is(err, ErrAccountExists) {
		t.Errorf("a second account with the same provider's name: %v, want %v", err, ErrAccountExists)
	}

	// Two local accounts do not collide, though they have no provider's name.
	if _, err := s.MakeAccount(ctx, Account{Username: "bob", DisplayName: "Bob"}); err != nil {
		t.Fatalf("a second local account: %v", err)
	}
}

// TheAccountIsChanged checks the writes that change an account.
func TestTheAccountIsChanged(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	if _, err := s.MakeAccount(ctx, Account{Username: "alice", DisplayName: "Alice"}); err != nil {
		t.Fatal(err)
	}

	if err := s.RenameAccount(ctx, "alice", "Alice Example"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if err := s.SetPassword(ctx, "alice", "a hash"); err != nil {
		t.Fatalf("set the password: %v", err)
	}
	if err := s.SetAdmin(ctx, "alice", true); err != nil {
		t.Fatalf("set the admin flag: %v", err)
	}
	if err := s.SetDisabled(ctx, "alice", true); err != nil {
		t.Fatalf("set the disabled flag: %v", err)
	}

	got, _, err := s.Account(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got.DisplayName != "Alice Example" {
		t.Errorf("the display name is %q", got.DisplayName)
	}
	if got.PasswordHash != "a hash" {
		t.Errorf("the password hash is %q", got.PasswordHash)
	}
	if !got.IsAdmin {
		t.Error("the account is not an admin")
	}
	if !got.IsDisabled {
		t.Error("the account is not switched off")
	}

	// The password can be taken away again.
	if err := s.SetPassword(ctx, "alice", ""); err != nil {
		t.Fatalf("take the password away: %v", err)
	}
	got, _, err = s.Account(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if got.PasswordHash != "" {
		t.Errorf("the password hash is %q, want none", got.PasswordHash)
	}
}

// TheAccountsAreListed checks that the household is the list of accounts, and
// that a person without recordings is in it.
func TestTheAccountsAreListed(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	for _, name := range []string{"alice", "bob", "carol"} {
		if _, err := s.MakeAccount(ctx, Account{Username: name, DisplayName: name}); err != nil {
			t.Fatal(err)
		}
	}

	list, err := s.ListAccounts(ctx)
	if err != nil {
		t.Fatalf("list the accounts: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("the list holds %d accounts, want 3", len(list))
	}
	// The list is by username, so it does not move.
	if list[0].Username != "alice" || list[1].Username != "bob" || list[2].Username != "carol" {
		t.Errorf("the list is %q", []string{list[0].Username, list[1].Username, list[2].Username})
	}

	counts, err := s.CountsByOwner(ctx)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if len(counts) != 0 {
		t.Errorf("the counts are %v, want none", counts)
	}
}

// The recordings of every person are counted, so that the household's list
// says how many each of them has.
func TestTheRecordingsAreCountedPerPerson(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	for _, name := range []string{"interview.wav", "meeting.wav"} {
		if _, err := s.CreateJob(ctx, NewJob{Owner: "alice", Name: name, Language: "auto"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.CreateJob(ctx, NewJob{Owner: "bob", Name: "song.wav", Language: "auto"}); err != nil {
		t.Fatal(err)
	}

	counts, err := s.CountsByOwner(ctx)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if counts["alice"] != 2 {
		t.Errorf("the count of alice is %d, want 2", counts["alice"])
	}
	if counts["bob"] != 1 {
		t.Errorf("the count of bob is %d, want 1", counts["bob"])
	}
	// The people without a recording are not in the map: their count is
	// zero.
	if _, ok := counts["carol"]; ok {
		t.Error("a person without a recording is in the counts")
	}
}

// The accounts of the household are counted, so that the sign-in page knows
// whether the first-run page is to be offered.
func TestTheAccountsAreCounted(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	n, err := s.CountAccounts(ctx)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 0 {
		t.Errorf("the count is %d, want 0", n)
	}

	for _, name := range []string{"alice", "bob"} {
		if _, err := s.MakeAccount(ctx, Account{Username: name, DisplayName: name}); err != nil {
			t.Fatal(err)
		}
	}
	n, err = s.CountAccounts(ctx)
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 2 {
		t.Errorf("the count is %d, want 2", n)
	}
}

// TheMigrationBringsAnOldDatabaseForward checks that a database made before
// the accounts exist is brought forward when it is opened again.
func TestTheMigrationBringsAnOldDatabaseForward(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sudr.db")

	// A database with the first version only.
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA user_version = 1`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	// Opened again, it is brought forward and the account table is there.
	s, err := Open(dir, nil)
	if err != nil {
		t.Fatalf("open the old database: %v", err)
	}
	defer s.Close()

	if _, err := s.MakeAccount(context.Background(), Account{Username: "alice", DisplayName: "Alice"}); err != nil {
		t.Fatalf("the account table is not there: %v", err)
	}
}

// TheFirstAccountIsMadeOnlyOnce checks that the first account is made when
// there is none, and that a second one is refused: two people who find the
// first-run page at the same time cannot both become the first admin.
func TestTheFirstAccountIsMadeOnlyOnce(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	if _, err := s.MakeFirstAccount(ctx, Account{Username: "alice", DisplayName: "Alice"}); err != nil {
		t.Fatalf("make the first account: %v", err)
	}
	// The second attempt is refused, even with another name.
	if _, err := s.MakeFirstAccount(ctx, Account{Username: "carol", DisplayName: "Carol"}); !errors.Is(err, ErrAccountExists) {
		t.Errorf("a second first account: %v, want %v", err, ErrAccountExists)
	}
	list, err := s.ListAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Username != "alice" {
		t.Errorf("the list is %v, want only alice", list)
	}
}

// TheAccountKeepsItsMoment checks that the store's clock is the moment the
// account was made.
func TestTheAccountKeepsItsMoment(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	want := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	a, err := s.MakeAccount(ctx, Account{Username: "alice", DisplayName: "Alice", CreatedAt: want})
	if err != nil {
		t.Fatal(err)
	}
	if !a.CreatedAt.Equal(want) {
		t.Errorf("the moment is %v, want %v", a.CreatedAt, want)
	}
}
