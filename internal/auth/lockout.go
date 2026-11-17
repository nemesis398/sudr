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

// Lockout counts the tries of the sign-in and refuses a name that failed too
// often.
//
// The count is per **name that was typed**, and not per account: a name that
// is not an account counts as well, so that the waiting tells nothing about
// which names are real (spec §3.2).
//
// A try is counted when it begins, before its password is checked, so that
// tries sent at the same time cannot all slip past the count.
//
// The counter lives in the memory of the process and is forgotten when it
// restarts.
type Lockout struct {
	mu    sync.Mutex
	names map[string]*failures
	now   func() time.Time
	// swept is when the old names were last dropped. The sweep walks the
	// whole map under the lock, so it runs at most once per LockoutWait
	// and not on every try.
	swept time.Time
}

// failures are the tries of one name since its last right password.
type failures struct {
	count int
	last  time.Time
}

// NewLockout makes a lockout that uses the wall clock.
func NewLockout() *Lockout {
	return &Lockout{names: map[string]*failures{}}
}

// Try reserves a try of a name.
//
// A wait above zero refuses the try, and release is nil: the name failed too
// often, and the wait is the time until it may try again. Otherwise the try
// is counted as a failure already, and release says how it ended: a right
// password forgets the name, a wrong one starts its wait anew from the end of
// the check.
//
// After LockoutFailures tries a name gets one try per LockoutWait.
func (l *Lockout) Try(name string) (release func(ok bool), wait time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock()
	if now.Sub(l.swept) >= LockoutWait {
		l.forget(now)
		l.swept = now
	}
	key := fold(name)
	f := l.names[key]
	if f == nil || now.Sub(f.last) > LockoutForget {
		// A name the sweep has not reached yet starts again all the same.
		f = &failures{}
		l.names[key] = f
	}
	if f.count >= LockoutFailures {
		if left := f.last.Add(LockoutWait).Sub(now); left > 0 {
			return nil, left
		}
	}
	f.count++
	f.last = now
	return func(ok bool) { l.release(key, ok) }, 0
}

// release ends a try that Try let through.
func (l *Lockout) release(key string, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ok {
		delete(l.names, key)
		return
	}
	// The check may have waited for its turn, so the wait begins when the
	// answer is known and not when the try began.
	if f := l.names[key]; f != nil {
		f.last = l.clock()
	}
}

// forget drops the names whose last try is older than LockoutForget, so that
// names typed once and never again do not pile up in memory.
func (l *Lockout) forget(now time.Time) {
	for key, f := range l.names {
		if now.Sub(f.last) > LockoutForget {
			delete(l.names, key)
		}
	}
}

// fold is the name as the lockout counts it: lower case and without the
// spaces around it, so that "Alice" and "alice" are one name.
//
// The name is cut after maxPersonName+1 bytes, so that the entry of a name
// stays small whatever was typed. A name that long is no account anyway, and
// names that share their first bytes share one count.
func fold(name string) string {
	key := strings.ToLower(strings.TrimSpace(name))
	if len(key) > maxPersonName+1 {
		key = key[:maxPersonName+1]
	}
	return key
}

// clock is the clock of the lockout.
func (l *Lockout) clock() time.Time {
	if l.now == nil {
		return time.Now()
	}
	return l.now()
}
