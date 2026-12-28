package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

func (r userRepo) GetByUsername(ctx context.Context, username string) (User, error) {
	u, err := scanUser(r.s.queryRow(ctx,
		`SELECT `+userCols+` FROM users WHERE username = $1 AND deleted_at IS NULL`, username))
	return u, r.s.mapErr(err)
}

// GetByUsernameAnyCase answers the live user whose username is username, or
// else the one live user whose username differs from it only in upper and
// lower case. No such user is ErrNotFound, and several without the exact one
// are ErrConflict, so a caller never picks among them. The database folds
// the case: SQLite folds the ASCII letters only, and Postgres the letters
// its locale knows, which are the ASCII letters under the C locale.
func (r userRepo) GetByUsernameAnyCase(ctx context.Context, username string) (User, error) {
	rows, err := r.s.query(ctx,
		`SELECT `+userCols+` FROM users WHERE lower(username) = lower($1) AND deleted_at IS NULL
			ORDER BY CASE WHEN username = $2 THEN 0 ELSE 1 END, id LIMIT 2`, username, username)
	if err != nil {
		return User{}, err
	}
	defer func() { _ = rows.Close() }()
	var found []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return User{}, err
		}
		found = append(found, u)
	}
	switch err := rows.Err(); {
	case err != nil:
		return User{}, r.s.mapErr(err)
	case len(found) == 0:
		return User{}, ErrNotFound
	case len(found) > 1 && found[0].Username != username:
		return User{}, ErrConflict
	}
	return found[0], nil
}

// ListNameVariants lists the usernames that several live users have in
// different upper and lower case, as an older strazad could store them, next
// to each other and at most 20.
func (r userRepo) ListNameVariants(ctx context.Context) ([]string, error) {
	rows, err := r.s.query(ctx, `SELECT username FROM users WHERE deleted_at IS NULL AND lower(username) IN (
			SELECT lower(username) FROM users WHERE deleted_at IS NULL GROUP BY lower(username) HAVING count(*) > 1)
		ORDER BY lower(username), username LIMIT 20`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

// nameFree answers ErrConflict when a live user other than id has the
// username username in any upper and lower case. It holds the name until tx
// ends, on Postgres with a lock of the name and on SQLite with the write
// lock of the file, so of two writes that take one name at the same time the
// second sees the first. Two users an older strazad stored under such names
// stay, and each can still be written.
func (r userRepo) nameFree(ctx context.Context, tx *sql.Tx, username, id string) error {
	// A SQLite transaction that reads first and writes later fails at once
	// when another process wrote in between. This write changes no row and
	// waits for the lock like any other.
	hold, args := `UPDATE users SET username = username WHERE 0`, []any(nil)
	if r.s.d == dialectPostgres {
		hold = `SELECT ` + idleBoundSQL + `, pg_advisory_xact_lock(hashtext('users.username'), hashtext(lower($2)))`
		args = []any{idleBound(), username}
	}
	if _, err := tx.ExecContext(ctx, hold, args...); err != nil {
		return r.s.mapErr(err)
	}
	var holder string
	err := tx.QueryRowContext(ctx, r.s.q(`SELECT username FROM users WHERE lower(username) = lower($1) AND id <> $2 AND deleted_at IS NULL LIMIT 1`), username, id).Scan(&holder)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return r.s.mapErr(err)
	}
	return fmt.Errorf("%w: the user %q has the username %q in another case or the same", ErrConflict, holder, username)
}
