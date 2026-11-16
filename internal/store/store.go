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
	// The statements of the reads that the pages do. They are prepared once,
	// at the start, because the driver parses the SQL of every query it is
	// given: before them, a fifth of the time of a page went into the
	// parser of SQLite (spec §7).
	queue     *sql.Stmt
	attention *sql.Stmt
	listOwn   *sql.Stmt
	listHouse *sql.Stmt
	segments  *sql.Stmt
	names     *sql.Stmt
	// stmts are the prepared statements, so that Close closes every one of
	// them without naming them a second time.
	stmts []*sql.Stmt
}

// The rule of what a person may see: the viewer's own recordings in the
// given states, and in the household view the ones that others shared and
// that are done.
//
// It is written once, so that the lists and the searches cannot drift apart
// and show one person's recording to another (spec §5.4). The states are
// bound, so that one statement serves the last transcripts of the overview,
// the transcripts of the transcripts page and the searches.
const (
	scopeOwn    = `(j.owner = ? AND j.state IN (?,?,?))`
	scopeShared = `(j.shared = 1 AND j.state = ?)`
	// scopeHouse is the household view of a list.
	scopeHouse = `(` + scopeOwn + ` OR ` + scopeShared + `)`
	// scopeSearch is the view of a search, which takes the household as a
	// number: the index drives the search, so the rule does not cost the
	// index of the owner.
	scopeSearch = `(` + scopeOwn + ` OR (? AND ` + scopeShared + `))`
)

// The SQL of the reads that the pages do.
//
// The limit of a list is bound as well, and a negative limit is no limit in
// SQLite.
const (
	queueSQL = `SELECT ` + jobColumns + ` FROM job j WHERE j.owner = ? AND j.state IN (` + inWaiting + `)
		ORDER BY CASE state WHEN 'running' THEN 0 ELSE 1 END, position`

	attentionSQL = `SELECT COUNT(*), MIN(id) FROM job WHERE owner = ? AND (state = ? OR audio_state = ?)`

	listOwnSQL = `SELECT ` + jobColumns + `, t.language, t.duration, t.words
		FROM job j LEFT JOIN transcript t ON t.job_id = j.id
		WHERE ` + scopeOwn + ` ORDER BY j.finished_at DESC, j.id DESC LIMIT ?`

	listHouseSQL = `SELECT ` + jobColumns + `, t.language, t.duration, t.words
		FROM job j LEFT JOIN transcript t ON t.job_id = j.id
		WHERE ` + scopeHouse + ` ORDER BY j.finished_at DESC, j.id DESC LIMIT ?`

	segmentsSQL = `SELECT s.job_id, s.start, highlight(segment_fts, 2, char(57344), char(57345))
		FROM segment_fts s JOIN job j ON j.id = s.job_id
		WHERE segment_fts MATCH ? AND ` + scopeSearch + `
		ORDER BY j.finished_at DESC, s.start`

	namesSQL = `SELECT j.id FROM job j
		WHERE ` + scopeSearch + ` AND j.name LIKE '%' || ? || '%' ESCAPE '\'
		ORDER BY j.finished_at DESC, j.id DESC`

	totalsSQL = `SELECT COUNT(*), COALESCE(SUM(t.words), 0), COALESCE(SUM(j.audio_seconds), 0)
		FROM job j LEFT JOIN transcript t ON t.job_id = j.id
		WHERE j.owner = ?`
)

// The statements are prepared on the read pool, so that the writer is not
// held while they are prepared.
func (s *Store) prepare() error {
	for _, p := range []struct {
		name  string
		query string
		dest  **sql.Stmt
	}{
		{"the queue", queueSQL, &s.queue},
		{"the recordings that want attention", attentionSQL, &s.attention},
		{"the list of a person", listOwnSQL, &s.listOwn},
		{"the list of the household", listHouseSQL, &s.listHouse},
		{"the segments of a search", segmentsSQL, &s.segments},
		{"the names of a search", namesSQL, &s.names},
	} {
		stmt, err := s.r.Prepare(p.query)
		if err != nil {
			return fmt.Errorf("store: prepare %s: %w", p.name, err)
		}
		*p.dest = stmt
		s.stmts = append(s.stmts, stmt)
	}
	return nil
}

// migrations[i] takes the schema from version i to i+1. The version lives in
// PRAGMA user_version, so a later task appends here and never edits an entry.
var migrations = []string{schema, accountSchema}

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

	s := &Store{w: w, r: r, now: now}
	if err := s.prepare(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error {
	// The statements are closed first: they hold the connections of the
	// read pool.
	for _, stmt := range s.stmts {
		stmt.Close()
	}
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

// jobColumns are the columns of the job table, in the order the reader reads
// them. The table is named in front of them, so that a query that joins the
// transcript table says which column it means.
const jobColumns = `j.id, j.owner, j.name, j.state, j.position, j.bytes, j.upload_path, j.language, ` +
	`j.vocabulary, j.audio_seconds, j.created_at, j.started_at, j.finished_at, j.elapsed, j.attempts, ` +
	`j.error, j.audio_state, j.archived_to, j.archive_error, j.shared`

// scanner reads the columns of a job row, be it one row or many.
type scanner interface {
	Scan(dest ...any) error
}

// A jobReader reads the rows of a query into recordings.
//
// It keeps the places the columns are read into, so that a list of thirty
// recordings does not allocate them again for every row: the pages read
// thirty rows at a time, and the collector would otherwise run every few
// pages over them (spec §7).
type jobReader struct {
	job      Job
	created  string
	started  sql.NullString
	finished sql.NullString
	elapsed  sql.NullFloat64
	shared   int
	// The three columns of the transcript, when the query brings them.
	language sql.NullString
	duration sql.NullFloat64
	words    sql.NullInt64
	dest     []any
}

// newJobReader is a reader for a query about recordings.
func newJobReader() *jobReader {
	r := &jobReader{}
	r.dest = jobPlaces(r)
	return r
}

// newListedReader is a reader for a query that brings the transcript of a
// recording behind the columns of the recording.
func newListedReader() *jobReader {
	r := &jobReader{}
	r.dest = append(jobPlaces(r), &r.language, &r.duration, &r.words)
	return r
}

// jobPlaces are the places the columns of a recording are read into.
func jobPlaces(r *jobReader) []any {
	return []any{&r.job.ID, &r.job.Owner, &r.job.Name, &r.job.State, &r.job.Position,
		&r.job.Bytes, &r.job.UploadPath, &r.job.Language, &r.job.Vocabulary,
		&r.job.AudioSeconds, &r.created, &r.started, &r.finished, &r.elapsed,
		&r.job.Attempts, &r.job.Error, &r.job.AudioState, &r.job.ArchivedTo,
		&r.job.ArchiveError, &r.shared}
}

// scan reads one row of the job table and gives the recording back.
func (r *jobReader) scan(row scanner) (Job, error) {
	r.job = Job{}
	if err := row.Scan(r.dest...); err != nil {
		return Job{}, err
	}
	var err error
	if r.job.CreatedAt, err = parseMoment(r.created); err != nil {
		return Job{}, err
	}
	if r.started.Valid {
		if r.job.StartedAt, err = parseMoment(r.started.String); err != nil {
			return Job{}, err
		}
	}
	if r.finished.Valid {
		if r.job.FinishedAt, err = parseMoment(r.finished.String); err != nil {
			return Job{}, err
		}
	}
	r.job.Elapsed = r.elapsed.Float64
	r.job.Shared = r.shared != 0
	return r.job, nil
}
