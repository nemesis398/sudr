// SPDX-License-Identifier: AGPL-3.0-or-later

// Package store keeps súðr's jobs and their transcripts in one SQLite file.
//
// The file holds what a list needs: the recordings, their order, the person
// they belong to, and the transcript's language, length and word count. The
// words themselves live in the engine's answer on disk, and the search index
// holds one row per segment (spec §9).
//
// The writes go through one connection, so that two workers cannot take the
// same recording, and the reads go through their own pool, which WAL lets
// work while a write runs.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver, pure Go
)

// The states a recording can be in (spec §5.1).
const (
	StateQueued   = "queued"
	StatePaused   = "paused"
	StateRunning  = "running"
	StateDone     = "done"
	StateFailed   = "failed"
	StateCanceled = "canceled"
)

// The states the recording of a job can be in (spec §5.5).
const (
	AudioKept     = "kept"
	AudioPending  = "archive-pending"
	AudioArchived = "archived"
	AudioDeleted  = "deleted"
)

// MaxWaiting is how many recordings a person may have waiting (spec §5.2).
const MaxWaiting = 10

// The errors the store answers with. The caller turns them into a sentence,
// so these texts stay inside the package and repeat none of the sentences the
// interface shows.
var (
	ErrNotFound  = errors.New("store: no such job")
	ErrQueueFull = errors.New("store: too many jobs waiting")
	ErrState     = errors.New("store: the state does not allow that")
	ErrStale     = errors.New("store: the queue has moved on")
	ErrEmpty     = errors.New("store: there is nothing to take")
	ErrRunning   = errors.New("store: the job is at the engine")
)

// Job is one recording and what is known about it.
type Job struct {
	ID           int64
	Owner        string
	Name         string
	State        string
	Position     int64
	Bytes        int64
	UploadPath   string
	Language     string
	Vocabulary   string
	AudioSeconds float64
	CreatedAt    time.Time
	StartedAt    time.Time
	FinishedAt   time.Time
	Elapsed      float64
	Attempts     int
	Error        string
	AudioState   string
	ArchivedTo   string
	ArchiveError string
	Shared       bool
}

// NewJob is a recording that is put into the queue of its owner.
type NewJob struct {
	Owner        string
	Name         string
	UploadPath   string
	Language     string
	Bytes        int64
	AudioSeconds float64
	// Front puts the recording at the front of the owner's queue, as
	// "transcribe now" does, instead of at the end (spec §5.2).
	Front bool
}

// Store is the open database. It is safe for concurrent use.
type Store struct {
	// w is the writer: one connection, so that the writes are serialized.
	w *sql.DB
	// r is the read pool, which WAL lets work while the writer is busy.
	r   *sql.DB
	now func() time.Time
}

// migrations[i] takes the schema from version i to i+1. The version lives in
// PRAGMA user_version, so a later task appends here and never edits an entry.
var migrations = []string{schema}

// Open opens the store in dir. The directory and the database file are
// created with the modes the state directory asks for, and the database runs
// in WAL mode.
//
// now is the clock of the store. A nil clock is the wall clock.
func Open(dir string, now func() time.Time) (*Store, error) {
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("store: create %s: %w", dir, err)
	}
	// MkdirAll applies the umask and leaves an existing directory alone.
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("store: restrict %s: %w", dir, err)
	}
	path := filepath.Join(dir, "sudr.db")
	// Create the file ourselves so it never exists with a wider mode.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("store: create %s: %w", path, err)
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return nil, fmt.Errorf("store: restrict %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("store: create %s: %w", path, err)
	}

	// Every connection gets the same two pragmas: a busy timeout, so that
	// a second connection waits instead of failing, and the foreign keys,
	// which are off by default in SQLite and are per connection.
	//
	// The path goes into the DSN as a percent-encoded URI, so that a name
	// holding a '?' or a '#' does not turn into a query string and move the
	// database to another place. The URI has no host, or a relative path
	// would name one.
	dsn := (&url.URL{
		Scheme:   "file",
		Path:     path,
		OmitHost: true,
		RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
	}).String()

	w, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	// One connection for the writes: the service is local and low-traffic,
	// and a single writer keeps two claims from taking the same recording.
	w.SetMaxOpenConns(1)
	// WAL, so that the reads go on while a write runs.
	var mode string
	if err := w.QueryRow(`PRAGMA journal_mode = WAL`).Scan(&mode); err != nil {
		w.Close()
		return nil, fmt.Errorf("store: set the journal mode of %s: %w", path, err)
	}
	if mode != "wal" {
		w.Close()
		return nil, fmt.Errorf("store: the journal mode of %s is %q, want wal", path, mode)
	}
	if err := migrate(w); err != nil {
		w.Close()
		return nil, fmt.Errorf("store: migrate %s: %w", path, err)
	}

	r, err := sql.Open("sqlite", dsn)
	if err != nil {
		w.Close()
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	// The reads are short and local: a few connections are plenty and keep
	// the number of open files small.
	r.SetMaxOpenConns(8)

	return &Store{w: w, r: r, now: now}, nil
}

// Close closes the database.
func (s *Store) Close() error {
	if err := s.r.Close(); err != nil {
		s.w.Close()
		return err
	}
	return s.w.Close()
}

func migrate(db *sql.DB) error {
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version > len(migrations) {
		return fmt.Errorf("database schema version %d is newer than this sudr (%d)", version, len(migrations))
	}
	for ; version < len(migrations); version++ {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[version]); err != nil {
			tx.Rollback()
			return err
		}
		// PRAGMA does not take bound parameters; version is our own int.
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, version+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// moment is the clock of the store. Every change asks it once, so that all
// the rows of one change carry the same time.
func (s *Store) moment() time.Time {
	return s.now().UTC()
}

// timeLayout is RFC 3339 with a fixed number of digits. The times in the
// database are compared as text, and a fixed width makes that comparison
// the same as comparing the moments.
const timeLayout = "2006-01-02T15:04:05.000000000Z07:00"

// stamp is a moment as the database holds it: UTC, RFC 3339.
func stamp(t time.Time) string {
	return t.UTC().Format(timeLayout)
}

// parseMoment reads a moment from the database.
func parseMoment(s string) (time.Time, error) {
	t, err := time.Parse(timeLayout, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("store: the time %q cannot be read: %w", s, err)
	}
	return t, nil
}

// jobColumns are the columns of the job table, in the order scanJob reads
// them.
const jobColumns = `id, owner, name, state, position, bytes, upload_path, language, vocabulary, ` +
	`audio_seconds, created_at, started_at, finished_at, elapsed, attempts, error, audio_state, ` +
	`archived_to, archive_error, shared`

// scanner reads the columns of a job row, be it one row or many.
type scanner interface {
	Scan(dest ...any) error
}

// scanJob reads one row of the job table.
func scanJob(row scanner) (Job, error) {
	var (
		j        Job
		created  string
		started  sql.NullString
		finished sql.NullString
		elapsed  sql.NullFloat64
		shared   int
	)
	err := row.Scan(&j.ID, &j.Owner, &j.Name, &j.State, &j.Position, &j.Bytes, &j.UploadPath,
		&j.Language, &j.Vocabulary, &j.AudioSeconds, &created, &started, &finished, &elapsed,
		&j.Attempts, &j.Error, &j.AudioState, &j.ArchivedTo, &j.ArchiveError, &shared)
	if err != nil {
		return Job{}, err
	}
	if j.CreatedAt, err = parseMoment(created); err != nil {
		return Job{}, err
	}
	if started.Valid {
		if j.StartedAt, err = parseMoment(started.String); err != nil {
			return Job{}, err
		}
	}
	if finished.Valid {
		if j.FinishedAt, err = parseMoment(finished.String); err != nil {
			return Job{}, err
		}
	}
	j.Elapsed = elapsed.Float64
	j.Shared = shared != 0
	return j, nil
}
