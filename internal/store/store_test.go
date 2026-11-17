// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
// search index: search needs FTS5, so it has to be there.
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

// TestMigrateLogsEachStep checks that every step of the schema is logged
// once, with the versions it goes from and to, so that the journal of a
// deployment shows which migrations ran. A database that is up to date logs
// none.
func TestMigrateLogsEachStep(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	dir := t.TempDir()
	s, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	for v := range len(migrations) {
		want := fmt.Sprintf(`msg="migrate database" from=%d to=%d`, v, v+1)
		if n := strings.Count(buf.String(), want); n != 1 {
			t.Errorf("the log holds %q %d times, want once:\n%s", want, n, buf.String())
		}
	}

	buf.Reset()
	again, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	again.Close()
	if strings.Contains(buf.String(), "migrate database") {
		t.Errorf("a database that is up to date logged a migration:\n%s", buf.String())
	}
}

// TheMigrationKeepsEverything checks that a filled database of version 2,
// the version a house runs before the session epoch and the recording
// numbers that are never reused, comes through migrations 3 and 4 with every
// row and every hit of the index as it was.
//
// The database is the one of a house at the deployment, so this is the test
// of the data loss that must not happen.
func TestTheMigrationKeepsEverything(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sudr.db")
	// The same pragmas as the store's own connections, so that a cascade
	// of the foreign key would happen here as it would in the house.
	db, err := sql.Open("sqlite", (&url.URL{
		Scheme:   "file",
		Path:     path,
		OmitHost: true,
		RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)",
	}).String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	// The two versions before the session epoch, and what a house holds:
	// jobs in every state, a gap where a recording was deleted,
	// transcripts, a shared one, the index, the turns and the accounts.
	const before = 2
	fill := append(slices.Clone(migrations[:before]),
		fmt.Sprintf(`PRAGMA user_version = %d`, before),
		`INSERT INTO account (username, display_name, password_hash, provider_name, is_admin, is_disabled, created_at) VALUES
			('alice', 'Alice', 'hash-a', NULL, 1, 0, '2026-11-01T09:00:00.000000000Z'),
			('bob', 'Bob', '', 'bob@example.com', 0, 0, '2026-11-02T09:00:00.000000000Z')`,
		`INSERT INTO job (id, owner, name, state, position, bytes, upload_path, language, vocabulary,
			audio_seconds, created_at, started_at, finished_at, elapsed, attempts, error,
			audio_state, archived_to, archive_error, shared) VALUES
			(1, 'alice', 'shared.wav', 'done', 0, 100, '/u/alice/1', 'de', 'Fjord', 61.5,
				'2026-11-03T09:00:00.000000000Z', '2026-11-03T09:01:00.000000000Z', '2026-11-03T09:02:00.000000000Z', 12.5, 1, '',
				'archived', 'https://dav.example.com/1.wav', '', 1),
			(2, 'bob', 'own.m4a', 'done', 0, 200, '/u/bob/2', 'auto', '', 30,
				'2026-11-04T09:00:00.000000000Z', '2026-11-04T09:01:00.000000000Z', '2026-11-04T09:02:00.000000000Z', 7, 1, '',
				'archive-pending', '', 'the server said no', 0),
			(3, 'alice', 'waits.mp3', 'queued', 0, 300, '/u/alice/3', 'auto', '', 10,
				'2026-11-05T09:00:00.000000000Z', NULL, NULL, NULL, 0, '', 'kept', '', '', 0),
			(4, 'alice', 'waits too.ogg', 'queued', 1, 400, '/u/alice/4', 'en', '', 20,
				'2026-11-05T09:00:01.000000000Z', NULL, NULL, NULL, 0, '', 'kept', '', '', 0),
			(5, 'alice', 'held.flac', 'paused', 2, 500, '/u/alice/5', 'auto', '', 40,
				'2026-11-05T09:00:02.000000000Z', NULL, NULL, NULL, 0, '', 'kept', '', '', 0),
			(6, 'bob', 'at the engine.wav', 'running', 0, 600, '/u/bob/6', 'auto', '', 50,
				'2026-11-05T09:00:03.000000000Z', '2026-11-05T09:10:00.000000000Z', NULL, NULL, 2, '', 'kept', '', '', 0),
			(8, 'alice', 'broken.amr', 'failed', 0, 800, '/u/alice/8', 'auto', '', 5,
				'2026-11-05T09:00:04.000000000Z', '2026-11-05T09:11:00.000000000Z', '2026-11-05T09:12:00.000000000Z', 1, 3, 'the engine failed',
				'kept', '', '', 0),
			(9, 'bob', 'stopped.webm', 'canceled', 0, 900, '/u/bob/9', 'auto', '', 6,
				'2026-11-05T09:00:05.000000000Z', NULL, '2026-11-05T09:13:00.000000000Z', NULL, 0, '', 'deleted', '', '', 0)`,
		`INSERT INTO transcript (job_id, language, duration, words) VALUES (1, 'de', 61.5, 9), (2, 'en', 30, 6)`,
		`INSERT INTO segment_fts (job_id, start, text) VALUES
			(1, 0, 'Der Fjord liegt still'),
			(1, 12.5, 'und das Boot fährt hinaus'),
			(2, 0, 'the boat leaves the harbor'),
			(2, 4.25, 'and the fjord is calm')`,
		`INSERT INTO turn (owner, last_start) VALUES ('alice', '2026-11-03T09:01:00.000000000Z'), ('bob', '2026-11-05T09:10:00.000000000Z')`,
	)
	for _, q := range fill {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("fill the old database: %v\n%s", err, q)
		}
	}

	// snapshot is every row and every hit of the index, as text.
	queries := []string{
		`SELECT * FROM job ORDER BY id`,
		`SELECT * FROM transcript ORDER BY job_id`,
		`SELECT rowid, job_id, start, text FROM segment_fts ORDER BY rowid`,
		// The columns of version 2: the migration adds session_epoch,
		// which is checked on its own below.
		`SELECT username, display_name, password_hash, provider_name, is_admin, is_disabled, created_at FROM account ORDER BY username`,
		`SELECT * FROM turn ORDER BY owner`,
		`SELECT rowid, job_id, start FROM segment_fts WHERE segment_fts MATCH 'fjord' ORDER BY rowid`,
		`SELECT rowid, job_id, start FROM segment_fts WHERE segment_fts MATCH 'boot OR boat' ORDER BY rowid`,
		`SELECT rowid, job_id, start FROM segment_fts WHERE segment_fts MATCH 'fahrt' ORDER BY rowid`,
	}
	snapshot := func() map[string][]string {
		t.Helper()
		out := map[string][]string{}
		for _, q := range queries {
			out[q] = dumpRows(t, db, q)
		}
		return out
	}
	old := snapshot()
	if len(old[queries[0]]) != 8 || len(old[queries[5]]) != 2 || len(old[queries[7]]) != 1 {
		t.Fatalf("the old database is not filled as meant: %v", old)
	}

	s, err := Open(dir, nil)
	if err != nil {
		t.Fatalf("open the old database: %v", err)
	}
	defer s.Close()

	now := snapshot()
	for _, q := range queries {
		if !slices.Equal(old[q], now[q]) {
			t.Errorf("%s\nbefore: %v\nafter:  %v", q, old[q], now[q])
		}
	}
	// Every account starts at epoch 0: the sessions of the house before the
	// deployment carry no epoch, and the new ones start counting there.
	if epochs := dumpRows(t, db, `SELECT username, session_epoch FROM account ORDER BY username`); !slices.Equal(epochs, []string{
		`[]interface {}{"alice", 0}`,
		`[]interface {}{"bob", 0}`,
	}) {
		t.Errorf("the session epochs are %v, want 0 for alice and bob", epochs)
	}
	if v := dumpRows(t, db, `PRAGMA user_version`); !slices.Equal(v, []string{`[]interface {}{4}`}) {
		t.Errorf("the schema version is %v, want 4", v)
	}
	if broken := dumpRows(t, db, `PRAGMA foreign_key_check`); len(broken) != 0 {
		t.Errorf("the foreign keys are broken: %v", broken)
	}
	if _, err := db.Exec(`INSERT INTO segment_fts (segment_fts) VALUES ('integrity-check')`); err != nil {
		t.Errorf("the index is broken: %v", err)
	}

	// The next recording takes a number above every number the house has
	// given, and the deleted 7 stays given.
	j, err := s.CreateJob(context.Background(), NewJob{Owner: "carol", Name: "new.wav", UploadPath: "/u/carol/new"})
	if err != nil {
		t.Fatalf("create after the migration: %v", err)
	}
	if j.ID != 10 {
		t.Errorf("the first recording after the migration has the number %d, want 10", j.ID)
	}
}

// dumpRows gives every row of a query as text, one line per row.
func dumpRows(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		values := make([]any, len(cols))
		places := make([]any, len(cols))
		for i := range values {
			places[i] = &values[i]
		}
		if err := rows.Scan(places...); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprintf("%#v", values))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
