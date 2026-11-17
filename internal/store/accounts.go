// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	sqlite "modernc.org/sqlite"
)

// The result codes of SQLite for a constraint that was broken. The driver
// gives them in the error and does not name them, so they are written down
// here: 1555 for a primary key and 2067 for a unique column.
const (
	sqliteConstraintPrimaryKey = 1555
	sqliteConstraintUnique     = 2067
)

// isUniqueViolation tells whether an error is the refusal of a name that is
// already taken.
//
// The driver answers with its own error type, which carries the result code
// of SQLite. The code is the one of the constraint, so the check does not
// read the message, which is written for a person.
func isUniqueViolation(err error) bool {
	var e *sqlite.Error
	if !errors.As(err, &e) {
		return false
	}
	switch e.Code() {
	case sqliteConstraintPrimaryKey, sqliteConstraintUnique:
		return true
	}
	return false
}

// ErrAccountExists is the error of a second account with the same name or the
// same provider's name. The caller turns it into a sentence, so this text
// stays inside the package.
var ErrAccountExists = errors.New("store: the account is already there")

// ErrNoAccount is the error of a write to an account that is not there. An
// UPDATE that matches no row reports no error of its own, so the store turns
// it into this one.
var ErrNoAccount = errors.New("store: no such account")

// Account is a person of the household.
//
// The username is the slug the person is known by in the paths and in the
// columns of the jobs, and it never changes. The display name is what the
// interface shows. The password hash is empty when the account has no
// password of its own, and the provider's name is empty when the account is
// only local (spec §2).
type Account struct {
	Username     string
	DisplayName  string
	PasswordHash string
	ProviderName string
	IsAdmin      bool
	IsDisabled   bool
	CreatedAt    time.Time
	// SessionEpoch is the epoch of the sessions of the account. A session
	// cookie that carries another one is over.
	SessionEpoch int64
}

// The SQL of the account table.
const (
	accountColumns = `username, display_name, password_hash, provider_name, is_admin, is_disabled, created_at, session_epoch`

	accountSQL = `SELECT ` + accountColumns + ` FROM account WHERE username = ?`

	accountByProviderSQL = `SELECT ` + accountColumns + ` FROM account WHERE provider_name = ?`

	makeAccountSQL = `INSERT INTO account (username, display_name, password_hash, provider_name, is_admin, is_disabled, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`

	// makeFirstAccountSQL inserts the first account only when there is none.
	// The check and the insert are one statement, so that they cannot
	// happen in between.
	makeFirstAccountSQL = `INSERT INTO account (username, display_name, password_hash, provider_name, is_admin, is_disabled, created_at)
		SELECT ?, ?, ?, ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM account)`

	renameAccountSQL = `UPDATE account SET display_name = ? WHERE username = ?`

	setPasswordSQL = `UPDATE account SET password_hash = ? WHERE username = ?`

	setProviderSQL = `UPDATE account SET provider_name = ? WHERE username = ?`

	setAdminSQL = `UPDATE account SET is_admin = ? WHERE username = ?`

	setDisabledSQL = `UPDATE account SET is_disabled = ? WHERE username = ?`

	raiseEpochSQL = `UPDATE account SET session_epoch = session_epoch + 1 WHERE username = ?`

	listAccountsSQL = `SELECT ` + accountColumns + ` FROM account ORDER BY username`

	countAccountsSQL = `SELECT COUNT(*) FROM account`

	countsByOwnerSQL = `SELECT owner, COUNT(*) FROM job GROUP BY owner`
)

// Account gives the account of a username, when there is one.
//
// The second answer is false when there is no such account, which is not an
// error: a person who has not been here has no account.
func (s *Store) Account(ctx context.Context, username string) (Account, bool, error) {
	var a Account
	a, err := s.scanAccountRows(s.account.QueryRowContext(ctx, username))
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, false, nil
	}
	if err != nil {
		return Account{}, false, fmt.Errorf("store: read the account %s: %w", username, err)
	}
	return a, true, nil
}

// AccountByProvider gives the account that carries the provider's name, when
// there is one.
//
// The provider's name is compared as it is: it is the provider's name and not
// ours to fold (spec §3.1).
func (s *Store) AccountByProvider(ctx context.Context, provider string) (Account, bool, error) {
	a, err := s.scanAccountRows(s.r.QueryRowContext(ctx, accountByProviderSQL, provider))
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, false, nil
	}
	if err != nil {
		return Account{}, false, fmt.Errorf("store: read the account of the provider: %w", err)
	}
	return a, true, nil
}

// nullIfEmpty gives the value of the provider's name, or NULL when the
// account has none.
//
// The column is unique, and SQLite holds every NULL in a unique column apart
// from the others: an empty string would collide with every other local
// account (spec §2).
func nullIfEmpty(name string) any {
	if name == "" {
		return nil
	}
	return name
}

// scanAccountRows reads one row of the account table, from a query or from
// a list of them.
//
// The provider's name is NULL for a local account, and the moment comes back
// as the text the store writes.
func (s *Store) scanAccountRows(row scanner) (Account, error) {
	var (
		a        Account
		provider sql.NullString
		created  string
		admin    int
		disabled int
	)
	if err := row.Scan(&a.Username, &a.DisplayName, &a.PasswordHash, &provider, &admin, &disabled, &created, &a.SessionEpoch); err != nil {
		return Account{}, err
	}
	a.ProviderName = provider.String
	a.IsAdmin = admin != 0
	a.IsDisabled = disabled != 0
	moment, err := parseMoment(created)
	if err != nil {
		return Account{}, err
	}
	a.CreatedAt = moment
	return a, nil
}

// MakeAccount makes an account.
//
// The name and the provider's name are unique, so a second account with the
// same one is refused. The provider's name of a local account is NULL and
// not the empty string: SQLite holds every NULL in a unique column apart
// from the others, and an empty string would collide with every other local
// account.
func (s *Store) MakeAccount(ctx context.Context, a Account) (Account, error) {
	provider := nullIfEmpty(a.ProviderName)
	created := a.CreatedAt
	if created.IsZero() {
		created = s.moment()
	}
	_, err := s.w.ExecContext(ctx, makeAccountSQL,
		a.Username, a.DisplayName, a.PasswordHash, provider, a.IsAdmin, a.IsDisabled, stamp(created))
	if err != nil {
		if isUniqueViolation(err) {
			return Account{}, ErrAccountExists
		}
		return Account{}, fmt.Errorf("store: make the account %s: %w", a.Username, err)
	}
	a.CreatedAt = created
	return a, nil
}

// MakeFirstAccount makes the first account, when there is none.
//
// The insert and the check are one statement, so that two people who find
// the first-run page at the same time cannot both become the first admin:
// the second one inserts nothing and is told that the account is already
// there (spec §3.2).
func (s *Store) MakeFirstAccount(ctx context.Context, a Account) (Account, error) {
	provider := nullIfEmpty(a.ProviderName)
	created := a.CreatedAt
	if created.IsZero() {
		created = s.moment()
	}
	res, err := s.w.ExecContext(ctx, makeFirstAccountSQL,
		a.Username, a.DisplayName, a.PasswordHash, provider, a.IsAdmin, a.IsDisabled, stamp(created))
	if err != nil {
		if isUniqueViolation(err) {
			return Account{}, ErrAccountExists
		}
		return Account{}, fmt.Errorf("store: make the first account: %w", err)
	}
	// Nothing was inserted when an account was already there.
	rows, err := res.RowsAffected()
	if err != nil {
		return Account{}, fmt.Errorf("store: make the first account: %w", err)
	}
	if rows == 0 {
		return Account{}, ErrAccountExists
	}
	a.CreatedAt = created
	return a, nil
}

// RenameAccount gives the account a new display name.
//
// The username never changes: it is a path and a column, and changing it
// would take the recordings with it (spec §4).
func (s *Store) RenameAccount(ctx context.Context, username, displayName string) error {
	return s.exec(ctx, "rename the account "+username, renameAccountSQL, displayName, username)
}

// SetPassword gives the account a password hash, or takes it away when the
// hash is empty.
func (s *Store) SetPassword(ctx context.Context, username, hash string) error {
	return s.exec(ctx, "set the password of "+username, setPasswordSQL, hash, username)
}

// SetProvider gives the account the provider's name, or takes it away when
// the name is empty.
//
// A name that another account already carries is refused: two accounts are
// never merged, because a merge takes one person's recordings into another's
// account (spec §3.3).
func (s *Store) SetProvider(ctx context.Context, username, provider string) error {
	value := nullIfEmpty(provider)
	err := s.exec(ctx, "set the provider of "+username, setProviderSQL, value, username)
	if isUniqueViolation(err) {
		return ErrAccountExists
	}
	return err
}

// SetAdmin makes the account an admin, or takes the flag away.
func (s *Store) SetAdmin(ctx context.Context, username string, admin bool) error {
	return s.exec(ctx, "set the admin flag of "+username, setAdminSQL, admin, username)
}

// SetDisabled switches the account off, or lets it in again.
//
// A switched-off account cannot sign in with either door, and its rows stay
// where they are (spec §2).
func (s *Store) SetDisabled(ctx context.Context, username string, disabled bool) error {
	return s.exec(ctx, "set the disabled flag of "+username, setDisabledSQL, disabled, username)
}

// RaiseEpoch ends every session of the account, on every device.
//
// The cookie of a session carries the epoch it was signed with, and a cookie
// whose epoch is not the account's is refused.
func (s *Store) RaiseEpoch(ctx context.Context, username string) error {
	return s.exec(ctx, "end the sessions of "+username, raiseEpochSQL, username)
}

// ListAccounts gives every account of the household, by username.
//
// The household is the list of accounts and not the list of recordings, so a
// person who has not recorded anything is in it too (spec §5).
func (s *Store) ListAccounts(ctx context.Context) ([]Account, error) {
	rows, err := s.r.QueryContext(ctx, listAccountsSQL)
	if err != nil {
		return nil, fmt.Errorf("store: list the accounts: %w", err)
	}
	defer rows.Close()
	out := []Account{}
	for rows.Next() {
		a, err := s.scanAccountRows(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list the accounts: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list the accounts: %w", err)
	}
	return out, nil
}

// CountsByOwner counts the recordings of every person, for the panel of the
// admin.
//
// The people who have no recording are not in the map: the household is the
// list of the accounts, and the count of the ones without a recording is
// zero.
func (s *Store) CountsByOwner(ctx context.Context) (map[string]int, error) {
	rows, err := s.r.QueryContext(ctx, countsByOwnerSQL)
	if err != nil {
		return nil, fmt.Errorf("store: count the recordings: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var owner string
		var n int
		if err := rows.Scan(&owner, &n); err != nil {
			return nil, fmt.Errorf("store: count the recordings: %w", err)
		}
		out[owner] = n
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: count the recordings: %w", err)
	}
	return out, nil
}

// CountAccounts counts the accounts of the household.
//
// The sign-in page asks whether there is an account at all, and a count says
// that without bringing the rows of the household along.
func (s *Store) CountAccounts(ctx context.Context) (int, error) {
	var n int
	if err := s.r.QueryRowContext(ctx, countAccountsSQL).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count the accounts: %w", err)
	}
	return n, nil
}

// exec runs a write that changes one account, and says ErrNoAccount when the
// account is not there.
//
// The name of the write is in the text of the error, so that the log says
// which write failed.
func (s *Store) exec(ctx context.Context, what, query string, args ...any) error {
	res, err := s.w.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("store: %s: %w", what, err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: %s: %w", what, err)
	}
	if rows == 0 {
		return ErrNoAccount
	}
	return nil
}
