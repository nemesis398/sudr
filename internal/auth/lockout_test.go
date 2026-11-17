// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"fmt"
	"testing"
	"time"
)

// fail makes n wrong tries of a name.
func fail(t *testing.T, l *Lockout, name string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		release, wait := l.Try(name)
		if wait > 0 {
			t.Fatalf("try %d of %s was refused", i+1, name)
		}
		release(false)
	}
}

// TheLockoutCountsPerName checks that the wait belongs to the name that was
// typed and to no other.
func TestTheLockoutCountsPerName(t *testing.T) {
	l := NewLockout()

	fail(t, l, "alice", LockoutFailures)
	if _, wait := l.Try("alice"); wait <= 0 || wait > LockoutWait {
		t.Errorf("a name that failed %d times waits %v, want up to %v", LockoutFailures, wait, LockoutWait)
	}
	// Another name does not wait for the failures of this one.
	if _, wait := l.Try("carol"); wait != 0 {
		t.Error("a name that never failed waits")
	}
}

// TheLockoutLetsOneTryThroughAfterTheWait checks that a locked name gets
// one try after the wait, and is locked again when that try is wrong.
func TestTheLockoutLetsOneTryThroughAfterTheWait(t *testing.T) {
	now := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	l := NewLockout()
	l.now = func() time.Time { return now }

	fail(t, l, "alice", LockoutFailures)
	now = now.Add(LockoutWait + time.Second)
	release, wait := l.Try("alice")
	if wait != 0 {
		t.Fatalf("the name still waits %v after the wait", wait)
	}
	release(false)
	if _, wait := l.Try("alice"); wait != LockoutWait {
		t.Errorf("the name waits %v after another wrong try, want %v", wait, LockoutWait)
	}
}

// TheLockoutForgetsTheName checks that a name that is not failed for a while
// starts again.
func TestTheLockoutForgetsTheName(t *testing.T) {
	now := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	l := NewLockout()
	l.now = func() time.Time { return now }

	fail(t, l, "alice", LockoutFailures)
	if _, wait := l.Try("alice"); wait == 0 {
		t.Fatal("the name does not wait")
	}

	now = now.Add(LockoutForget + time.Minute)
	if _, wait := l.Try("alice"); wait != 0 {
		t.Error("the name still waits after it was forgotten")
	}
}

// TheLockoutForgetsOldNames checks that the names of the lockout do not pile
// up: a name whose last try is older than the time it is remembered goes,
// whether it is ever typed again or not.
func TestTheLockoutForgetsOldNames(t *testing.T) {
	now := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	l := NewLockout()
	l.now = func() time.Time { return now }

	for i := 0; i < 500; i++ {
		fail(t, l, fmt.Sprintf("!!%d!!", i), 1)
	}
	if len(l.names) != 500 {
		t.Fatalf("the lockout holds %d names, want 500", len(l.names))
	}

	now = now.Add(LockoutForget + time.Minute)
	fail(t, l, "alice", 1)
	if len(l.names) != 1 {
		t.Errorf("the lockout holds %d names after the old ones were forgotten, want 1", len(l.names))
	}
}

// TheLockoutIsFolded checks that the name is folded, so that a name written
// in another case is the same name.
func TestTheLockoutIsFolded(t *testing.T) {
	l := NewLockout()
	fail(t, l, "Alice", LockoutFailures)
	if _, wait := l.Try("alice"); wait == 0 {
		t.Error("the name in another case does not wait")
	}
}

// TheLockoutIsCleared checks that a right password forgets the failures.
func TestTheLockoutIsCleared(t *testing.T) {
	l := NewLockout()
	fail(t, l, "alice", LockoutFailures-1)
	release, wait := l.Try("alice")
	if wait != 0 {
		t.Fatal("the last try before the lockout was refused")
	}
	release(true)
	fail(t, l, "alice", LockoutFailures)
}
