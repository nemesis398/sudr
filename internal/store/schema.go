// SPDX-License-Identifier: AGPL-3.0-or-later

package store

// schema is the first version of the database (spec §9): the recordings and
// their order, the moment each person's last recording started, the
// transcript of a recording and the search index over its segments.
//
// The tables and the columns are the ones the spec writes down, so that the
// spec and the database can be read against each other.
const schema = `
CREATE TABLE job (
    id             INTEGER PRIMARY KEY,
    owner          TEXT    NOT NULL,
    name           TEXT    NOT NULL,
    state          TEXT    NOT NULL,
    position       INTEGER NOT NULL,
    bytes          INTEGER NOT NULL,
    upload_path    TEXT    NOT NULL,
    language       TEXT    NOT NULL DEFAULT 'auto',
    vocabulary     TEXT    NOT NULL DEFAULT '',
    audio_seconds  REAL    NOT NULL,
    created_at     TEXT    NOT NULL,
    started_at     TEXT,
    finished_at    TEXT,
    elapsed        REAL,
    attempts       INTEGER NOT NULL DEFAULT 0,
    error          TEXT    NOT NULL DEFAULT '',
    audio_state    TEXT    NOT NULL DEFAULT 'kept',
    archived_to    TEXT    NOT NULL DEFAULT '',
    archive_error  TEXT    NOT NULL DEFAULT '',
    shared         INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX job_owner_state ON job(owner, state, position);

CREATE TABLE turn (
    owner       TEXT PRIMARY KEY,
    last_start  TEXT NOT NULL
);

CREATE TABLE transcript (
    job_id    INTEGER PRIMARY KEY REFERENCES job(id) ON DELETE CASCADE,
    language  TEXT    NOT NULL,
    duration  REAL    NOT NULL,
    words     INTEGER NOT NULL
);

CREATE VIRTUAL TABLE segment_fts USING fts5(
    job_id UNINDEXED,
    start  UNINDEXED,
    text,
    tokenize = 'unicode61 remove_diacritics 2'
);
`

// accountSchema is the second version of the database: the accounts of the
// people, made when they come in for the first time (spec §2).
//
// The provider's name is UNIQUE and nullable, and not an empty string:
// SQLite holds every NULL in a unique column apart from the others, so the
// local accounts, which have no provider's name, do not collide with each
// other. An empty string would collide with every other local account.
const accountSchema = `
CREATE TABLE account (
    username      TEXT PRIMARY KEY,
    display_name  TEXT NOT NULL,
    password_hash TEXT NOT NULL DEFAULT '',
    provider_name TEXT UNIQUE,
    is_admin      INTEGER NOT NULL DEFAULT 0,
    is_disabled   INTEGER NOT NULL DEFAULT 0,
    created_at    TEXT NOT NULL
);
`

// epochSchema is the third version of the database: the epoch of the
// sessions of an account.
//
// Every session cookie carries the epoch of its account from the moment it
// was signed, and the gate compares the two on every request. Raising the
// epoch ends every session of the account at once, on every device: the
// sign-out does it, a new password does it, and switching the account off
// does it.
const epochSchema = `
ALTER TABLE account ADD COLUMN session_epoch INTEGER NOT NULL DEFAULT 0;
`

// numberSchema is the fourth version of the database: the last recording
// number given, so that a number is never given twice.
//
// Without it, the job table numbers a recording with SQLite's rowid, the
// largest number plus one: deleting the newest recording handed its number
// to the next upload, of anybody, and an old link to the transcript or a late
// write of the archive then reached the other person's recording. The table
// is not rebuilt with AUTOINCREMENT instead, because a rebuild drops the job
// table on the live database, and with the foreign keys on that drop deletes
// every transcript. This table touches no row that exists.
//
// It holds one row, seeded with the largest number in use. A number above
// that one which was deleted before this version is not known to it and can
// be given once more; every number given after this version is kept. The
// trigger refuses a recording whose number did not come from here, so that a
// later INSERT cannot go back to the rowid by mistake.
const numberSchema = `
CREATE TABLE job_seq (last INTEGER NOT NULL);
INSERT INTO job_seq (last) SELECT COALESCE(MAX(id), 0) FROM job;
CREATE TRIGGER job_takes_its_number BEFORE INSERT ON job
WHEN NEW.id IS NOT (SELECT last FROM job_seq)
BEGIN
    SELECT RAISE(ABORT, 'a recording takes its number from job_seq');
END;
`
