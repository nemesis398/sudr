// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"testing"
	"time"
)

// TheLockoutCountsPerName checks that the wait belongs to the name that was
// typed and to no other.
func TestTheLockoutCountsPerName(t *testing.T) {
	l := NewLockout()

	if l.Wait("alice") != 0 {
		t.Error("a name that never failed waits")
	}

	for i := 0; i < LockoutFailures; i++ {
		l.Fail("alice")
	}
	if l.Wait("alice") != LockoutWait {
		t.Errorf("a name that failed %d times waits %v, want %v", LockoutFailures, l.Wait("alice"), LockoutWait)
	}
	// Another name does not wait for the failures of this one.
	if l.Wait("carol") != 0 {
		t.Error("a name that never failed waits")
	}
}

// TheLockoutForgetsTheName checks that a name that is not failed for a while
// starts again.
func TestTheLockoutForgetsTheName(t *testing.T) {
	now := time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC)
	l := NewLockout()
	l.now = func() time.Time { return now }

	for i := 0; i < LockoutFailures; i++ {
		l.Fail("alice")
	}
	if l.Wait("alice") == 0 {
		t.Fatal("the name does not wait")
	}

	now = now.Add(LockoutForget + time.Minute)
	if l.Wait("alice") != 0 {
		t.Error("the name still waits after it was forgotten")
	}
}

// TheLockoutIsFolded checks that the name is folded, so that a name written
// in another case is the same name.
func TestTheLockoutIsFolded(t *testing.T) {
	l := NewLockout()
	for i := 0; i < LockoutFailures; i++ {
		l.Fail("Alice")
	}
	if l.Wait("alice") == 0 {
		t.Error("the name in another case does not wait")
	}
}

// TheLockoutIsCleared checks that a right password forgets the failures.
func TestTheLockoutIsCleared(t *testing.T) {
	l := NewLockout()
	for i := 0; i < LockoutFailures; i++ {
		l.Fail("alice")
	}
	l.Clear("alice")
	if l.Wait("alice") != 0 {
		t.Error("the name still waits after it was cleared")
	}
}
