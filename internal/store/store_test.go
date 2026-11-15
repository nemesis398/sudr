// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// clock is a fake clock. It moves on a second with every call, so that two
// moments are never the same and the order of the rows is decided by the
// time and not by the order of the calls.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

// time gives the next moment.
func (c *clock) time() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(time.Second)
	return c.now
}

// newStore opens a store in a temporary directory, with the fake clock.
func newStore(t *testing.T) *Store {
	t.Helper()
	c := &clock{now: time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)}
	s, err := Open(t.TempDir(), c.time)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// TestOpenModes checks that the state directory and the database file get
// the modes the state directory asks for, and that the database carries the
// search index: spec §4.8 rests on FTS5 being there.
func TestOpenModes(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state", "sudr")
	s, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	di, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %o, want 700", di.Mode().Perm())
	}
	fi, err := os.Stat(filepath.Join(dir, "sudr.db"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("db mode = %o, want 600", fi.Mode().Perm())
	}
	if _, err := s.r.Exec(`SELECT 1 FROM segment_fts LIMIT 0`); err != nil {
		t.Fatalf("the search index is not there: %v", err)
	}
}

// TestOpenInOddDirectory checks that the database stays in the directory it
// was given, also when the name of the directory holds a character that
// SQLite reads as the start of a query string.
func TestOpenInOddDirectory(t *testing.T) {
	for _, name := range []string{"plain", "with?question", "with#hash"} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			dir := filepath.Join(base, name)
			s, err := Open(dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if _, err := s.CreateJob(context.Background(),
				NewJob{Owner: "alice", Name: "a", UploadPath: "/u/a"}); err != nil {
				t.Fatal(err)
			}

			// Nothing lies beside the directory: the database is in it and
			// nowhere else.
			entries, err := os.ReadDir(base)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range entries {
				if e.Name() != name {
					t.Errorf("the directory holds %q besides %q", e.Name(), name)
				}
			}

			// The database of that directory holds the recording. The path
			// goes in as a percent-encoded URI, or the '?' would cut it
			// short here as well.
			path := filepath.Join(dir, "sudr.db")
			db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path}).String())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM job WHERE name = 'a'`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 1 {
				t.Errorf("the database of %s holds %d recordings, want 1", dir, n)
			}
		})
	}
}
