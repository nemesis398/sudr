// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// Segment is one piece of the text of a transcript, with the seconds it
// begins at. The index holds one row per segment, so that a hit can say
// where it is (spec §4.8).
type Segment struct {
	Start float64
	Text  string
}

// TranscriptRow is what a list needs of a transcript: the language of the
// recording, how long it is and how many words it has. The words themselves
// live in the engine's answer on disk (spec §9).
type TranscriptRow struct {
	Language string
	Duration float64
	Words    int
}

// Listed is a recording with its transcript, the way a list shows it.
type Listed struct {
	Job        Job
	Transcript TranscriptRow
}

// Totals are the numbers of a person's own recordings: how many there are,
// how many words their transcripts hold and how many minutes of audio they
// have.
type Totals struct {
	Recordings int
	Words      int
	Minutes    int
}

// Totals gives the numbers of a person's own recordings.
//
// One query holds the three: the recordings are the jobs of the person, the
// words are in the transcripts and the seconds are in the jobs. A recording
// without a transcript is counted and has no words.
func (s *Store) Totals(ctx context.Context, owner string) (Totals, error) {
	var (
		t       Totals
		seconds float64
	)
	err := s.r.QueryRowContext(ctx, totalsSQL, owner).Scan(&t.Recordings, &t.Words, &seconds)
	if err != nil {
		return Totals{}, fmt.Errorf("store: read the totals of %s: %w", owner, err)
	}
	// The minutes are rounded to the nearest, so that a recording of half a
	// minute does not vanish from the numbers.
	t.Minutes = int(seconds/60 + 0.5)
	return t, nil
}

// SaveTranscript saves the transcript of a recording: the recording is done,
// it has a transcript, and every segment of its text has a row in the index.
// All of it happens in one transaction, so that a search never finds a
// transcript that is not there (spec §9).
func (s *Store) SaveTranscript(ctx context.Context, id int64, t TranscriptRow, segs []Segment, elapsed float64) error {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx,
		`UPDATE job SET state = ?, finished_at = ?, elapsed = ? WHERE id = ?`,
		StateDone, stamp(s.moment()), elapsed, id)
	if err != nil {
		return fmt.Errorf("store: finish the recording %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: finish the recording %d: %w", id, err)
	}
	if n == 0 {
		return ErrNotFound
	}

	// The old index rows go first: a recording that is saved again holds the
	// rows of the new text and not the ones of the old.
	if _, err := tx.ExecContext(ctx, `DELETE FROM segment_fts WHERE job_id = ?`, id); err != nil {
		return fmt.Errorf("store: index the recording %d: %w", id, err)
	}

	// The transcript row is written again when the recording is saved again:
	// a recording that is transcribed twice has one transcript, the last one.
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO transcript (job_id, language, duration, words) VALUES (?, ?, ?, ?)
		 ON CONFLICT(job_id) DO UPDATE SET
			language = excluded.language, duration = excluded.duration, words = excluded.words`,
		id, t.Language, t.Duration, t.Words); err != nil {
		return fmt.Errorf("store: save the transcript of the recording %d: %w", id, err)
	}

	// One index row per segment, so that a hit can point at the line it is
	// in.
	for _, seg := range segs {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO segment_fts (job_id, start, text) VALUES (?, ?, ?)`,
			id, seg.Start, stripMarks(seg.Text)); err != nil {
			return fmt.Errorf("store: index the recording %d: %w", id, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: save the transcript of the recording %d: %w", id, err)
	}
	return nil
}

// Transcript reads what a list needs of the transcript of a recording.
func (s *Store) Transcript(ctx context.Context, id int64) (TranscriptRow, error) {
	var t TranscriptRow
	err := s.r.QueryRowContext(ctx,
		`SELECT language, duration, words FROM transcript WHERE job_id = ?`, id).
		Scan(&t.Language, &t.Duration, &t.Words)
	if errors.Is(err, sql.ErrNoRows) {
		return TranscriptRow{}, ErrNotFound
	}
	if err != nil {
		return TranscriptRow{}, fmt.Errorf("store: read the transcript of the recording %d: %w", id, err)
	}
	return t, nil
}

// Visible reads one recording as the viewer may see it: the viewer's own
// recording in any state, or another person's recording that is done and
// shared. Everything else is not there, so that a number tells nobody
// anything (spec §5.4).
func (s *Store) Visible(ctx context.Context, viewer string, id int64) (Job, error) {
	j, err := s.Job(ctx, id)
	if err != nil {
		return Job{}, err
	}
	if j.Owner == viewer {
		return j, nil
	}
	if j.State == StateDone && j.Shared {
		return j, nil
	}
	return Job{}, ErrNotFound
}

// Recent is the list of the finished recordings of a person: the done, the
// failed and the canceled ones, and in the household view the done ones that
// others shared. The newest is first.
//
// n limits the list. A number of zero or less gives all of them.
func (s *Store) Recent(ctx context.Context, viewer string, household bool, n int) ([]Listed, error) {
	return s.list(ctx, viewer, household, n,
		[]string{StateDone, StateFailed, StateCanceled})
}

// Transcripts is the list of the transcripts a person may see: the done ones
// of the viewer, and in the household view the done ones that others shared.
// The newest is first.
func (s *Store) Transcripts(ctx context.Context, viewer string, household bool) ([]Listed, error) {
	return s.list(ctx, viewer, household, 0, doneOnly)
}

// doneOnly are the states of a list that holds only the finished recordings.
// The statement of a list binds three states, so that one statement serves
// both lists, and a list of one state binds it three times.
var doneOnly = []string{StateDone, StateDone, StateDone}

// list is the recordings of one view with their transcripts. The states are
// the ones the list holds, and n limits the list: a number of zero or less
// gives all of them.
func (s *Store) list(ctx context.Context, viewer string, household bool, n int, states []string) ([]Listed, error) {
	stmt := s.listOwn
	args := []any{viewer, states[0], states[1], states[2], limitOf(n)}
	if household {
		stmt = s.listHouse
		args = []any{viewer, states[0], states[1], states[2], StateDone, limitOf(n)}
	}

	rows, err := stmt.QueryContext(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read the list: %w", err)
	}
	defer rows.Close()
	reader := newListedReader()
	out := make([]Listed, 0, n)
	for rows.Next() {
		l, err := scanListed(reader, rows)
		if err != nil {
			return nil, fmt.Errorf("store: read the list: %w", err)
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read the list: %w", err)
	}
	return out, nil
}

// scanListed reads a recording with its transcript from a row of a list.
//
// The transcript of a recording that is not done is not there, and its
// columns are empty.
func scanListed(reader *jobReader, row scanner) (Listed, error) {
	j, err := reader.scan(row)
	if err != nil {
		return Listed{}, err
	}
	l := Listed{Job: j}
	if reader.language.Valid {
		l.Transcript = TranscriptRow{
			Language: reader.language.String,
			Duration: reader.duration.Float64,
			Words:    int(reader.words.Int64),
		}
	}
	return l, nil
}

// limitOf is the limit of a list: the number of recordings, or -1 for all of
// them, which is no limit in SQLite.
func limitOf(n int) int {
	if n > 0 {
		return n
	}
	return -1
}

// boundIDs are the question marks for a list of numbers and the numbers
// themselves, so that the numbers are bound and not written into a query.
func boundIDs(ids []int64) (string, []any) {
	marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return marks, args
}

// Delete removes a recording with its transcript and its index rows, and
// gives the recording back, so that the caller can delete its files. Only
// the owner may do it, and a recording that is at the engine stays
// (spec §5.4).
func (s *Store) Delete(ctx context.Context, owner string, id int64) (Job, error) {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, fmt.Errorf("store: begin: %w", err)
	}
	defer tx.Rollback()

	row := tx.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM job j WHERE j.id = ?`, id)
	j, err := newJobReader().scan(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("store: read the recording %d: %w", id, err)
	}
	if j.Owner != owner {
		return Job{}, ErrNotFound
	}
	if j.State == StateRunning {
		return Job{}, ErrRunning
	}

	// The index rows go first: an FTS5 table cannot carry a foreign key, so
	// they do not go with the job (spec §4.8).
	if _, err := tx.ExecContext(ctx, `DELETE FROM segment_fts WHERE job_id = ?`, id); err != nil {
		return Job{}, fmt.Errorf("store: delete the recording %d: %w", id, err)
	}
	// The transcript row goes with the job, which the schema says with
	// ON DELETE CASCADE.
	if _, err := tx.ExecContext(ctx, `DELETE FROM job WHERE id = ?`, id); err != nil {
		return Job{}, fmt.Errorf("store: delete the recording %d: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return Job{}, fmt.Errorf("store: delete the recording %d: %w", id, err)
	}
	return j, nil
}

// DeleteAll takes every recording of a person away, with their transcripts
// and their rows in the index, and gives the recordings back, so that the
// caller can delete their files.
//
// The account, the vocabulary and the archive settings stay: they are the
// person's settings and not a recording. What already went into the archive
// stays there too, because the server does not hold it any more (spec §4).
func (s *Store) DeleteAll(ctx context.Context, owner string) ([]Job, error) {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin: %w", err)
	}
	defer tx.Rollback()

	jobs, err := jobsOf(ctx, tx, owner)
	if err != nil {
		return nil, err
	}
	// The index rows go first: an FTS5 table cannot carry a foreign key, so
	// they do not go with the job (spec §4.8).
	if _, err := tx.ExecContext(ctx, `DELETE FROM segment_fts WHERE job_id IN (SELECT id FROM job WHERE owner = ?)`, owner); err != nil {
		return nil, fmt.Errorf("store: delete the recordings of %s: %w", owner, err)
	}
	// The transcript rows go with the job, which the schema says with
	// ON DELETE CASCADE.
	if _, err := tx.ExecContext(ctx, `DELETE FROM job WHERE owner = ?`, owner); err != nil {
		return nil, fmt.Errorf("store: delete the recordings of %s: %w", owner, err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: delete the recordings of %s: %w", owner, err)
	}
	return jobs, nil
}

// jobsOf reads every recording of a person out of a transaction.
func jobsOf(ctx context.Context, tx *sql.Tx, owner string) ([]Job, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+jobColumns+` FROM job j WHERE j.owner = ?`, owner)
	if err != nil {
		return nil, fmt.Errorf("store: read the recordings of %s: %w", owner, err)
	}
	defer rows.Close()
	reader := newJobReader()
	out := []Job{}
	for rows.Next() {
		j, err := reader.scan(rows)
		if err != nil {
			return nil, fmt.Errorf("store: read the recordings of %s: %w", owner, err)
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read the recordings of %s: %w", owner, err)
	}
	return out, nil
}

// SetShared shares a transcript with the household, or takes it back. Only
// the owner may do it, and only a transcript that is done (spec §5.4).
func (s *Store) SetShared(ctx context.Context, owner string, id int64, shared bool) error {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer tx.Rollback()

	var (
		other string
		state string
	)
	err = tx.QueryRowContext(ctx, `SELECT owner, state FROM job WHERE id = ?`, id).Scan(&other, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("store: read the recording %d: %w", id, err)
	}
	if other != owner {
		return ErrNotFound
	}
	if state != StateDone {
		return ErrState
	}

	flag := 0
	if shared {
		flag = 1
	}
	if _, err := tx.ExecContext(ctx, `UPDATE job SET shared = ? WHERE id = ?`, flag, id); err != nil {
		return fmt.Errorf("store: share the recording %d: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: share the recording %d: %w", id, err)
	}
	return nil
}

// SetAudio says where the recording of a job is: kept on the server, waiting
// for the archive, archived or deleted (spec §5.5).
func (s *Store) SetAudio(ctx context.Context, id int64, state, archivedTo, archiveError string) error {
	res, err := s.w.ExecContext(ctx,
		`UPDATE job SET audio_state = ?, archived_to = ?, archive_error = ? WHERE id = ?`,
		state, archivedTo, archiveError, id)
	if err != nil {
		return fmt.Errorf("store: set the recording of the job %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: set the recording of the job %d: %w", id, err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// PendingArchive is the list of the recordings that wait to be written into
// somebody's archive (spec §5.7).
func (s *Store) PendingArchive(ctx context.Context) ([]Job, error) {
	return s.pendingArchive(ctx, "")
}

// PendingFor is the list of the recordings of one person that wait to be
// written into an archive.
func (s *Store) PendingFor(ctx context.Context, owner string) ([]Job, error) {
	return s.pendingArchive(ctx, owner)
}

// pendingArchive are the recordings that wait for the archive. An empty
// owner means everybody's.
//
// Only a finished recording waits for the archive: a recording whose
// transcript is not saved yet stays on the server (spec §5.5).
func (s *Store) pendingArchive(ctx context.Context, owner string) ([]Job, error) {
	query := `SELECT ` + jobColumns + ` FROM job j WHERE j.audio_state = '` + AudioPending +
		`' AND state = '` + StateDone + `'`
	args := []any{}
	if owner != "" {
		query += ` AND owner = ?`
		args = append(args, owner)
	}
	query += ` ORDER BY id`

	rows, err := s.r.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read the recordings that wait for the archive: %w", err)
	}
	defer rows.Close()
	reader := newJobReader()
	var out []Job
	for rows.Next() {
		j, err := reader.scan(rows)
		if err != nil {
			return nil, fmt.Errorf("store: read the recordings that wait for the archive: %w", err)
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read the recordings that wait for the archive: %w", err)
	}
	return out, nil
}
