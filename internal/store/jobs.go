// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
)

// inWaiting is the list of the states in which a recording still waits for
// the engine: queued, paused or running (spec §5.2). The query puts it in
// parentheses.
const inWaiting = "'" + StateQueued + "','" + StatePaused + "','" + StateRunning + "'"

// inLine is the list of the states in which a recording waits in the line of
// its person: queued or paused. A running recording is at the engine and has
// no place in the line any more. The query puts it in parentheses.
const inLine = "'" + StateQueued + "','" + StatePaused + "'"

// querier is what runs a query: the pool of the reads or a transaction.
//
// The two have the same method, so that the same query is written once and
// runs in both.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// readJobs reads the rows of a query into recordings.
//
// The scanner is the one of the store, so that a row is read the same way
// everywhere.
func readJobs(rows *sql.Rows) ([]Job, error) {
	reader := newJobReader()
	out := []Job{}
	for rows.Next() {
		j, err := reader.scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// jobsOf reads every recording of a person out of a pool or a transaction.
func jobsOf(ctx context.Context, q querier, owner string) ([]Job, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+jobColumns+` FROM job j WHERE j.owner = ?`, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return readJobs(rows)
}

// Job reads one recording by its number.
func (s *Store) Job(ctx context.Context, id int64) (Job, error) {
	row := s.r.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM job j WHERE j.id = ?`, id)
	j, err := newJobReader().scan(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("store: read the recording %d: %w", id, err)
	}
	return j, nil
}

// Own reads one recording of one person. A recording of somebody else is not
// there, so that a number tells nobody anything (spec §5.4).
func (s *Store) Own(ctx context.Context, owner string, id int64) (Job, error) {
	j, err := s.Job(ctx, id)
	if err != nil {
		return Job{}, err
	}
	if j.Owner != owner {
		return Job{}, ErrNotFound
	}
	return j, nil
}

// CreateJob puts a recording into the queue of its person. A recording that
// goes to the front takes the place before the first waiting one, one that
// goes to the end takes the place after the last. The eleventh recording of
// a person is refused, because ten may wait (spec §5.2).
func (s *Store) CreateJob(ctx context.Context, n NewJob) (Job, error) {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, fmt.Errorf("store: begin: %w", err)
	}
	defer tx.Rollback()

	var waiting int
	err = tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM job WHERE owner = ? AND state IN (`+inWaiting+`)`, n.Owner).Scan(&waiting)
	if err != nil {
		return Job{}, fmt.Errorf("store: count the queue of %s: %w", n.Owner, err)
	}
	if waiting >= MaxWaiting {
		return Job{}, ErrQueueFull
	}

	position, err := nextPosition(ctx, tx, n.Owner, n.Front)
	if err != nil {
		return Job{}, err
	}
	language := n.Language
	if language == "" {
		language = "auto"
	}
	// The columns the caller does not set keep the defaults of the schema.
	// The name carries no marks of the search: they are private-use
	// characters, and a name that holds one would show a <mark> in the page
	// (spec §4.8).
	// The number comes from job_seq and not from the rowid, so that the
	// number of a deleted recording is never given again.
	var id int64
	if err := tx.QueryRowContext(ctx, `UPDATE job_seq SET last = last + 1 RETURNING last`).Scan(&id); err != nil {
		return Job{}, fmt.Errorf("store: number the recording: %w", err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO job (
			id, owner, name, state, position, bytes, upload_path, language,
			audio_seconds, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, n.Owner, stripMarks(n.Name), StateQueued, position, n.Bytes, n.UploadPath, language,
		n.AudioSeconds, stamp(s.moment()))
	if err != nil {
		return Job{}, fmt.Errorf("store: create the recording: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Job{}, fmt.Errorf("store: create the recording: %w", err)
	}
	return s.Job(ctx, id)
}

// nextPosition is where a new recording of owner goes: before the first
// waiting one, or after the last. The first recording of a person takes 0.
func nextPosition(ctx context.Context, tx *sql.Tx, owner string, front bool) (int64, error) {
	if front {
		return frontPosition(ctx, tx, owner)
	}
	var last sql.NullInt64
	err := tx.QueryRowContext(ctx,
		`SELECT MAX(position) FROM job WHERE owner = ? AND state IN (`+inWaiting+`)`, owner).Scan(&last)
	if err != nil {
		return 0, fmt.Errorf("store: read the queue of %s: %w", owner, err)
	}
	if !last.Valid {
		return 0, nil
	}
	return last.Int64 + 1, nil
}

// JobsOf gives every recording of one person, the ones at the engine among
// them.
//
// The danger zone of the profile needs the whole list and not only the
// waiting one: it takes away everything the person has.
func (s *Store) JobsOf(ctx context.Context, owner string) ([]Job, error) {
	out, err := jobsOf(ctx, s.r, owner)
	if err != nil {
		return nil, fmt.Errorf("store: the recordings of %s: %w", owner, err)
	}
	return out, nil
}

// CountsByState counts the recordings of every state, for the panel of the
// admin.
//
// The states that have no recording are not in the map: the panel says zero
// for them.
func (s *Store) CountsByState(ctx context.Context) (map[string]int, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT state, COUNT(*) FROM job GROUP BY state`)
	if err != nil {
		return nil, fmt.Errorf("store: count the recordings: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var state string
		var n int
		if err := rows.Scan(&state, &n); err != nil {
			return nil, fmt.Errorf("store: count the recordings: %w", err)
		}
		out[state] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: count the recordings: %w", err)
	}
	return out, nil
}

// Running gives the recordings that are in the running state, the oldest
// first.
//
// A recording that is running and that no worker holds is a job that hung:
// the worker died and the recording waits for a person (spec §5.2).
func (s *Store) Running(ctx context.Context) ([]Job, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT `+jobColumns+` FROM job j WHERE j.state = ? ORDER BY j.id`, StateRunning)
	if err != nil {
		return nil, fmt.Errorf("store: the running recordings: %w", err)
	}
	defer rows.Close()
	out, err := readJobs(rows)
	if err != nil {
		return nil, fmt.Errorf("store: the running recordings: %w", err)
	}
	return out, nil
}

// Queue is the waiting list of one person: the recording at the engine
// first, then the ones in line, in their order (spec §5.2).
func (s *Store) Queue(ctx context.Context, owner string) ([]Job, error) {
	rows, err := s.queue.QueryContext(ctx, owner)
	if err != nil {
		return nil, fmt.Errorf("store: the queue of %s: %w", owner, err)
	}
	defer rows.Close()
	out, err := readJobs(rows)
	if err != nil {
		return nil, fmt.Errorf("store: the queue of %s: %w", owner, err)
	}
	return out, nil
}

// WaitingByOwner counts the waiting recordings of every person, for the
// household view of the queue (spec §5.2).
func (s *Store) WaitingByOwner(ctx context.Context) (map[string]int, error) {
	rows, err := s.r.QueryContext(ctx,
		`SELECT owner, COUNT(*) FROM job WHERE state IN (`+inWaiting+`) GROUP BY owner`)
	if err != nil {
		return nil, fmt.Errorf("store: count the waiting recordings: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var (
			owner string
			n     int
		)
		if err := rows.Scan(&owner, &n); err != nil {
			return nil, fmt.Errorf("store: count the waiting recordings: %w", err)
		}
		out[owner] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: count the waiting recordings: %w", err)
	}
	return out, nil
}

// SetPaused pauses a recording or lets it run again. A paused recording
// keeps its place in the queue and the worker skips it (spec §5.2).
func (s *Store) SetPaused(ctx context.Context, owner string, id int64, paused bool) error {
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

	// A recording at the engine and a finished one are not pausable.
	to := ""
	switch {
	case paused && state == StateQueued:
		to = StatePaused
	case paused && state == StatePaused:
		// it is already paused
	case !paused && state == StatePaused:
		to = StateQueued
	case !paused && state == StateQueued:
		// it is already in the line
	default:
		return ErrState
	}
	if to != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE job SET state = ? WHERE id = ?`, to, id); err != nil {
			return fmt.Errorf("store: pause the recording %d: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: pause the recording %d: %w", id, err)
	}
	return nil
}

// Move moves a recording up or down in the queue of its person. A negative
// delta moves it that many places up, a positive one that many places down.
// At the end of the queue there is nothing to move to, and that is not an
// error: the row stays where it is.
func (s *Store) Move(ctx context.Context, owner string, id int64, delta int) error {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer tx.Rollback()

	var (
		other    string
		state    string
		position int64
	)
	err = tx.QueryRowContext(ctx, `SELECT owner, state, position FROM job WHERE id = ?`, id).
		Scan(&other, &state, &position)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("store: read the recording %d: %w", id, err)
	}
	if other != owner {
		return ErrNotFound
	}
	if state != StateQueued && state != StatePaused {
		return ErrState
	}
	if delta == 0 {
		return nil
	}

	// The neighbour is the recording just before or just after this one in
	// the line of the person. The recording walks that many places, one
	// neighbour at a time. The count is the magnitude of the delta, in
	// unsigned arithmetic, so that the smallest int does not overflow.
	steps := uint64(delta)
	if delta < 0 {
		steps = -uint64(delta)
	}
	for range steps {
		var neighbour *sql.Row
		if delta < 0 {
			neighbour = tx.QueryRowContext(ctx, `SELECT id, position FROM job WHERE owner = ? AND state IN (`+
				inLine+`) AND position < ? ORDER BY position DESC LIMIT 1`, owner, position)
		} else {
			neighbour = tx.QueryRowContext(ctx, `SELECT id, position FROM job WHERE owner = ? AND state IN (`+
				inLine+`) AND position > ? ORDER BY position ASC LIMIT 1`, owner, position)
		}
		var (
			neighbourID       int64
			neighbourPosition int64
		)
		err = neighbour.Scan(&neighbourID, &neighbourPosition)
		if errors.Is(err, sql.ErrNoRows) {
			// There is nothing left in that direction.
			break
		}
		if err != nil {
			return fmt.Errorf("store: read the queue of %s: %w", owner, err)
		}
		// The two change hands.
		if _, err := tx.ExecContext(ctx, `UPDATE job SET position = ? WHERE id = ?`, neighbourPosition, id); err != nil {
			return fmt.Errorf("store: move the recording %d: %w", id, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE job SET position = ? WHERE id = ?`, position, neighbourID); err != nil {
			return fmt.Errorf("store: move the recording %d: %w", id, err)
		}
		position = neighbourPosition
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: move the recording %d: %w", id, err)
	}
	return nil
}

// Reorder puts the recordings of the queue of a person in a new order. The
// list has to be exactly the recordings of that queue, the ones in line and
// the one at the engine, because that is what the queue shows. A list that
// leaves one out, brings one along that is not there, or names another
// person's recording is refused, because the queue in the browser is not the
// queue in the database any more (spec §5.2).
func (s *Store) Reorder(ctx context.Context, owner string, ids []int64) error {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx,
		`SELECT id, position FROM job WHERE owner = ? AND state IN (`+inWaiting+`)`, owner)
	if err != nil {
		return fmt.Errorf("store: read the queue of %s: %w", owner, err)
	}
	var (
		places    = map[int64]bool{}
		positions []int64
	)
	for rows.Next() {
		var (
			id       int64
			position int64
		)
		if err := rows.Scan(&id, &position); err != nil {
			rows.Close()
			return fmt.Errorf("store: read the queue of %s: %w", owner, err)
		}
		places[id] = true
		positions = append(positions, position)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: read the queue of %s: %w", owner, err)
	}

	if len(ids) != len(places) {
		return ErrStale
	}
	seen := map[int64]bool{}
	for _, id := range ids {
		if !places[id] || seen[id] {
			return ErrStale
		}
		seen[id] = true
	}
	// The recordings keep the places they have and only change hands: the
	// place of a recording that is not in the queue is not touched.
	slices.Sort(positions)
	for i, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE job SET position = ? WHERE id = ?`, positions[i], id); err != nil {
			return fmt.Errorf("store: reorder the queue of %s: %w", owner, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: reorder the queue of %s: %w", owner, err)
	}
	return nil
}

// Claim takes the next recording for a worker. Every person's first queued
// recording is a candidate, and the one whose person's last recording
// started longest ago wins; a person who never had one goes first. A tie
// goes to the recording that was uploaded first (spec §5.2).
func (s *Store) Claim(ctx context.Context) (Job, error) {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, fmt.Errorf("store: begin: %w", err)
	}
	defer tx.Rollback()

	var (
		id    int64
		owner string
	)
	err = tx.QueryRowContext(ctx, `
		SELECT j.id, j.owner
		FROM job j
		LEFT JOIN turn t ON t.owner = j.owner
		WHERE j.state = 'queued'
		  AND j.position = (SELECT MIN(k.position) FROM job k WHERE k.owner = j.owner AND k.state = 'queued')
		ORDER BY (t.owner IS NOT NULL), t.last_start, j.created_at, j.id
		LIMIT 1`).Scan(&id, &owner)
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrEmpty
	}
	if err != nil {
		return Job{}, fmt.Errorf("store: look for a recording: %w", err)
	}

	now := stamp(s.moment())
	if _, err := tx.ExecContext(ctx,
		`UPDATE job SET state = 'running', started_at = ?, attempts = attempts + 1 WHERE id = ?`, now, id); err != nil {
		return Job{}, fmt.Errorf("store: take the recording %d: %w", id, err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT OR REPLACE INTO turn (owner, last_start) VALUES (?, ?)`, owner, now); err != nil {
		return Job{}, fmt.Errorf("store: take the recording %d: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return Job{}, fmt.Errorf("store: take the recording %d: %w", id, err)
	}
	return s.Job(ctx, id)
}

// SetPrompt keeps the prompt that was sent with a recording, so that the
// queue can say which words it carried (spec §9).
func (s *Store) SetPrompt(ctx context.Context, id int64, prompt string) error {
	res, err := s.w.ExecContext(ctx, `UPDATE job SET vocabulary = ? WHERE id = ?`, prompt, id)
	if err != nil {
		return fmt.Errorf("store: set the prompt of the recording %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: set the prompt of the recording %d: %w", id, err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// Requeue puts a recording back into the queue where it was. The attempt
// that Claim counted is taken back when countAttempt is false: an attempt
// that never reached the engine is not a try (spec §5.2).
//
// Only a running recording goes back. ErrState says that it was in another
// state, so that a stale panel cannot put a recording back that a worker
// holds or that is done.
func (s *Store) Requeue(ctx context.Context, id int64, countAttempt bool) error {
	query := `UPDATE job SET state = 'queued', started_at = NULL WHERE id = ? AND state = 'running'`
	if !countAttempt {
		query = `UPDATE job SET state = 'queued', started_at = NULL, attempts = MAX(0, attempts - 1) WHERE id = ? AND state = 'running'`
	}
	res, err := s.w.ExecContext(ctx, query, id)
	if err != nil {
		return fmt.Errorf("store: requeue the recording %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: requeue the recording %d: %w", id, err)
	}
	if n == 0 {
		return ErrState
	}
	return nil
}

// Fail marks a recording as failed with the reason. The recording stays on
// the server, because a failed job has no transcript to stand in for it
// (spec §5.5).
func (s *Store) Fail(ctx context.Context, id int64, msg string) error {
	return s.finish(ctx, id, StateFailed, msg)
}

// MarkCanceled marks a recording as canceled. Its recording is deleted with
// it (spec §5.2).
func (s *Store) MarkCanceled(ctx context.Context, id int64) error {
	return s.finish(ctx, id, StateCanceled, "")
}

// CancelWaiting marks a recording that waits as canceled and says whether it
// did it. A recording that a worker took in the meantime is at the engine and
// does not wait any more, so the cancel has to stop it there (spec §5.2).
//
// The write is one statement with the state in it, so that a worker cannot
// take the recording between the reading of the state and this write.
func (s *Store) CancelWaiting(ctx context.Context, id int64) (bool, error) {
	res, err := s.w.ExecContext(ctx,
		`UPDATE job SET state = ?, error = '', finished_at = ? WHERE id = ? AND state IN (`+inLine+`)`,
		StateCanceled, stamp(s.moment()), id)
	if err != nil {
		return false, fmt.Errorf("store: cancel the recording %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: cancel the recording %d: %w", id, err)
	}
	return n > 0, nil
}

// finish ends a recording: the state, the reason and the moment it ended.
func (s *Store) finish(ctx context.Context, id int64, state, msg string) error {
	res, err := s.w.ExecContext(ctx,
		`UPDATE job SET state = ?, error = ?, finished_at = ? WHERE id = ?`,
		state, msg, stamp(s.moment()), id)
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
	return nil
}

// UploadPaths gives the files that the recordings point to, cleaned the way
// filepath.Clean does. A file in the upload directory that is not in the set belongs
// to no recording.
func (s *Store) UploadPaths(ctx context.Context) (map[string]bool, error) {
	rows, err := s.r.QueryContext(ctx, `SELECT upload_path FROM job`)
	if err != nil {
		return nil, fmt.Errorf("store: list the upload files: %w", err)
	}
	defer rows.Close()
	paths := map[string]bool{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, fmt.Errorf("store: list the upload files: %w", err)
		}
		paths[filepath.Clean(p)] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list the upload files: %w", err)
	}
	return paths, nil
}

// Recover puts the recordings that were running when the service stopped
// back into the queue of their person, at the front, and takes back the
// attempt that was interrupted (spec §5.2).
func (s *Store) Recover(ctx context.Context) ([]Job, error) {
	tx, err := s.w.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, `SELECT id, owner FROM job WHERE state = 'running' ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("store: look for the running recordings: %w", err)
	}
	type running struct {
		id    int64
		owner string
	}
	var list []running
	for rows.Next() {
		var r running
		if err := rows.Scan(&r.id, &r.owner); err != nil {
			rows.Close()
			return nil, fmt.Errorf("store: look for the running recordings: %w", err)
		}
		list = append(list, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: look for the running recordings: %w", err)
	}
	if len(list) == 0 {
		return nil, nil
	}

	// The recordings of one person go to the front of that person's queue
	// and keep their order among themselves, oldest first.
	//
	// The owners are sorted, so that the statements always come in the same
	// order. The order of the owners decides nothing: every owner has a
	// queue of their own.
	group := map[string][]running{}
	for _, r := range list {
		group[r.owner] = append(group[r.owner], r)
	}
	for _, owner := range slices.Sorted(maps.Keys(group)) {
		front, err := frontPosition(ctx, tx, owner)
		if err != nil {
			return nil, err
		}
		for i, r := range group[owner] {
			place := front - int64(len(group[owner])-1-i)
			if _, err := tx.ExecContext(ctx, `
				UPDATE job SET state = 'queued', started_at = NULL,
					attempts = MAX(0, attempts - 1), position = ?
				WHERE id = ?`, place, r.id); err != nil {
				return nil, fmt.Errorf("store: recover the recording %d: %w", r.id, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: recover: %w", err)
	}

	out := make([]Job, 0, len(list))
	for _, r := range list {
		j, err := s.Job(ctx, r.id)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, nil
}

// frontPosition is the place in front of the first recording that waits in
// the queue of owner.
func frontPosition(ctx context.Context, tx *sql.Tx, owner string) (int64, error) {
	var first sql.NullInt64
	err := tx.QueryRowContext(ctx,
		`SELECT MIN(position) FROM job WHERE owner = ? AND state IN (`+inWaiting+`)`, owner).Scan(&first)
	if err != nil {
		return 0, fmt.Errorf("store: read the queue of %s: %w", owner, err)
	}
	if !first.Valid {
		return 0, nil
	}
	return first.Int64 - 1, nil
}

// Attention counts the recordings of a person that want something: the ones
// that failed and the ones whose archive write failed. It gives the oldest
// of them, which is the one the bar links to (spec §4.4).
func (s *Store) Attention(ctx context.Context, owner string) (int, int64, error) {
	var (
		count int
		first sql.NullInt64
	)
	err := s.attention.QueryRowContext(ctx, owner, StateFailed, AudioPending).Scan(&count, &first)
	if err != nil {
		return 0, 0, fmt.Errorf("store: count the recordings that want attention: %w", err)
	}
	return count, first.Int64, nil
}
