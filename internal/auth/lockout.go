// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"strings"
	"sync"
	"time"
)

// The rules of the lockout (spec §3.2).
const (
	// LockoutFailures is how many wrong tries a name may have before the
	// next one waits.
	LockoutFailures = 5
	// LockoutWait is how long a name waits after too many failures.
	LockoutWait = time.Minute
	// LockoutForget is how long a name is remembered after its last
	// failure. After that the count starts again.
	LockoutForget = 10 * time.Minute
)

// Lockout counts the wrong tries of the sign-in and says when the next one
// has to wait.
//
// The count is per **name that was typed**, and not per account: a name that
// is not an account counts as well, so that the waiting tells nothing about
// which names are real (spec §3.2).
//
// The counter lives in the memory of the process and is forgotten when it
// restarts.
type Lockout struct {
	mu    sync.Mutex
	names map[string]*failures
	now   func() time.Time
}

// failures are the wrong tries of one name.
type failures struct {
	count int
	last  time.Time
}

// NewLockout makes a lockout that uses the wall clock.
func NewLockout() *Lockout {
	return &Lockout{names: map[string]*failures{}}
}

// Fail counts a wrong try of a name.
func (l *Lockout) Fail(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := fold(name)
	f := l.names[key]
	if f == nil {
		f = &failures{}
		l.names[key] = f
	}
	f.count++
	f.last = l.clock()
}

// Wait says how long the next try of a name has to wait.
//
// The wait is zero for a name that has not failed too often, and a minute
// for a name that has.
func (l *Lockout) Wait(name string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := fold(name)
	f := l.names[key]
	if f == nil {
		return 0
	}
	now := l.clock()
	if now.Sub(f.last) > LockoutForget {
		// The name was forgotten, so it starts again.
		delete(l.names, key)
		return 0
	}
	if f.count < LockoutFailures {
		return 0
	}
	return LockoutWait
}

// Clear forgets the failures of a name, which a right password does.
func (l *Lockout) Clear(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.names, fold(name))
}

// fold is the name as the lockout counts it: lower case and without the
// spaces around it, so that "Alice" and "alice" are one name.
func fold(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// clock is the clock of the lockout.
func (l *Lockout) clock() time.Time {
	if l.now == nil {
		return time.Now()
	}
	return l.now()
}
