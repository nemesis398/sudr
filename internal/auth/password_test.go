// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"strings"
	"testing"
	"time"
)

// ThePassword checks that a password is found by its hash and by nothing
// else.
func TestThePassword(t *testing.T) {
	hash, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$") {
		t.Errorf("the hash is %q", hash)
	}
	if !CheckPassword(hash, "correct horse battery staple") {
		t.Error("the right password did not pass")
	}
	if CheckPassword(hash, "correct horse battery stapl") {
		t.Error("a wrong password passed")
	}
	if CheckPassword(hash, "") {
		t.Error("an empty password passed")
	}
	if CheckPassword("", "correct horse battery staple") {
		t.Error("an empty hash passed")
	}
}

// TheHashIsNotTheSameTwice checks that the salt is random, so that two
// people with the same password do not have the same hash.
func TestTheHashIsNotTheSameTwice(t *testing.T) {
	first, err := HashPassword("the same")
	if err != nil {
		t.Fatal(err)
	}
	second, err := HashPassword("the same")
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Error("two hashes of the same password are the same")
	}
	if !CheckPassword(first, "the same") || !CheckPassword(second, "the same") {
		t.Error("a hash does not check its own password")
	}
}

// TheHashIsRead checks that a hash that is not one is refused and not
// answered with a panic.
func TestTheHashIsRead(t *testing.T) {
	for _, hash := range []string{
		"",
		"nonsense",
		"$argon2id$",
		"$argon2id$v=19$m=19456,t=2,p=1$onlysalt",
		"$argon2i$v=19$m=19456,t=2,p=1$c2FsdA$aGFzaA",
		"$argon2id$v=18$m=19456,t=2,p=1$c2FsdA$aGFzaA",
		"$argon2id$v=19$m=0,t=2,p=1$c2FsdA$aGFzaA",
		"$argon2id$v=19$m=19456,t=2,p=1$!!!$aGFzaA",
		"$argon2id$v=19$m=19456,t=2,p=1$c2FsdA$!!!",
	} {
		if CheckPassword(hash, "whatever") {
			t.Errorf("the hash %q let a password in", hash)
		}
	}
}

// TheHashTakesItsTime checks that the hash costs something, so that a
// sign-in of an account that does not exist costs the same as the sign-in
// of a wrong password (spec §3.2).
func TestTheHashTakesItsTime(t *testing.T) {
	hash, err := HashPassword("a password")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	CheckPassword(hash, "another password")
	took := time.Since(start)
	// The hash asks for 19 mebibytes and two passes, which takes tens of
	// milliseconds. The bound is low enough for a fast machine and high
	// enough to catch a check that skips the work.
	if took < 10*time.Millisecond {
		t.Errorf("the check took %v, so it did not do the work", took)
	}
}
