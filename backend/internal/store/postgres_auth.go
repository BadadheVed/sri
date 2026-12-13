package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// SQLSTATE codes the store translates into its sentinel errors.
const (
	pgForeignKeyViolation = "23503"
	pgUniqueViolation     = "23505"
	pgInvalidText         = "22P02" // e.g. a non-UUID string passed where a UUID column is compared
)

func pgErrCode(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

// isNoRowsOrBadID covers "nothing matched" and "the id was not even a valid
// UUID": for a lookup both mean the thing does not exist.
func isNoRowsOrBadID(err error) bool {
	return errors.Is(err, pgx.ErrNoRows) || pgErrCode(err) == pgInvalidText
}

// nullIfEmpty maps "" to SQL NULL for optional text columns.
func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// pgx returns timestamptz in the local zone; the memory store uses UTC, so
// normalise here and callers see the same values from both.
func utc(t time.Time) time.Time { return t.UTC() }

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// firstAdminLockKey serialises CreateFirstAdmin across connections and
// replicas. The unique index on lower(email) cannot do it: racers with
// different emails would otherwise each see an empty table and each insert.
// CreateUser takes the same key in shared mode, because a user that commits
// between CreateFirstAdmin's NOT EXISTS check and its insert would let both
// succeed; shared locks do not conflict with each other, so ordinary sign-ups
// still run in parallel.
const firstAdminLockKey int64 = 0x5a67_0004_0001

// userColumns assumes the users table is aliased "u"; INSERT ... RETURNING
// cannot use that alias, hence the unaliased twin.
const (
	userColumns   = `u.id::text, u.email, u.display_name, COALESCE(u.password_hash, ''), u.role, u.disabled_at, u.created_at`
	returningUser = `id::text, email, display_name, COALESCE(password_hash, ''), role, disabled_at, created_at`
)

func scanUser(row pgx.Row) (User, error) {
	var u User
	if err := row.Scan(&u.ID, &u.Email, &u.DisplayName, &u.PasswordHash, &u.Role, &u.DisabledAt, &u.CreatedAt); err != nil {
		return User{}, err
	}
	u.CreatedAt = utc(u.CreatedAt)
	u.DisabledAt = utcPtr(u.DisabledAt)
	return u, nil
}

func (s *PostgresStore) CreateFirstAdmin(ctx context.Context, email, passwordHash, displayName string) (User, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, firstAdminLockKey); err != nil {
		return User{}, err
	}
	// After the lock is granted, this statement's snapshot includes any user
	// committed by a racer that held it first.
	u, err := scanUser(tx.QueryRow(ctx,
		`INSERT INTO users (email, display_name, password_hash, role)
		 SELECT $1::text, $2::text, $3::text, 'admin'
		 WHERE NOT EXISTS (SELECT 1 FROM users)
		 RETURNING `+returningUser, email, displayName, nullIfEmpty(passwordHash)))
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrSetupClosed
	}
	if err != nil {
		return User{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return User{}, err
	}
	return u, nil
}

func (s *PostgresStore) CreateUser(ctx context.Context, email, passwordHash, displayName, role string) (User, error) {
	if err := validRole(role); err != nil {
		return User{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return User{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Held until commit, so CreateFirstAdmin cannot take its exclusive lock and
	// run its NOT EXISTS check while this insert is uncommitted.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared($1)`, firstAdminLockKey); err != nil {
		return User{}, err
	}
	u, err := scanUser(tx.QueryRow(ctx,
		`INSERT INTO users (email, display_name, password_hash, role) VALUES ($1,$2,$3,$4) RETURNING `+returningUser,
		email, displayName, nullIfEmpty(passwordHash), role))
	if pgErrCode(err) == pgUniqueViolation {
		return User{}, ErrEmailTaken
	}
	if err != nil {
		return User{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return User{}, err
	}
	return u, nil
}

func (s *PostgresStore) CreateOAuthUser(ctx context.Context, provider, subject, email, displayName string) (User, error) {
	var user User
	err := pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared($1)`, firstAdminLockKey); err != nil {
			return err
		}
		u, err := scanUser(tx.QueryRow(ctx,
			`INSERT INTO users (email, display_name, role)
			 SELECT $1::text, $2::text, 'viewer' WHERE EXISTS (SELECT 1 FROM users)
			 RETURNING `+returningUser, email, displayName))
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return ErrSetupRequired
		case pgErrCode(err) == pgUniqueViolation:
			return ErrEmailTaken
		case err != nil:
			return err
		}
		if err := linkOAuthIdentity(ctx, tx, provider, subject, u.ID); err != nil {
			return err
		}
		user = u
		return nil
	})
	if err != nil {
		return User{}, err
	}
	return user, nil
}

func (s *PostgresStore) UserByEmail(ctx context.Context, email string) (User, error) {
	u, err := scanUser(s.pool.QueryRow(ctx,
		`SELECT `+userColumns+` FROM users u WHERE lower(u.email) = lower($1)`, email))
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

func (s *PostgresStore) UserByID(ctx context.Context, id string) (User, error) {
	u, err := scanUser(s.pool.QueryRow(ctx, `SELECT `+userColumns+` FROM users u WHERE u.id = $1`, id))
	if isNoRowsOrBadID(err) {
		return User{}, ErrNotFound
	}
	return u, err
}

func (s *PostgresStore) CountUsers(ctx context.Context) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, `SELECT count(*)::int FROM users`).Scan(&n)
	return n, err
}

func (s *PostgresStore) CreateSession(ctx context.Context, userID string, tokenHash []byte, expiresAt time.Time, userAgent string) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO sessions (token_hash, user_id, expires_at, user_agent) VALUES ($1,$2,$3,$4)`,
		tokenHash, userID, expiresAt, userAgent)
	switch pgErrCode(err) {
	case pgUniqueViolation:
		return ErrConflict
	case pgForeignKeyViolation, pgInvalidText:
		return ErrNotFound
	}
	return err
}

func (s *PostgresStore) SessionByTokenHash(ctx context.Context, tokenHash []byte, now time.Time) (Session, User, error) {
	var (
		sess Session
		u    User
	)
	err := s.pool.QueryRow(ctx,
		`SELECT s.user_id::text, s.created_at, s.last_seen_at, s.expires_at, `+userColumns+`
		 FROM sessions s JOIN users u ON u.id = s.user_id
		 WHERE s.token_hash = $1 AND s.expires_at > $2 AND u.disabled_at IS NULL`,
		tokenHash, now,
	).Scan(&sess.UserID, &sess.CreatedAt, &sess.LastSeenAt, &sess.ExpiresAt,
		&u.ID, &u.Email, &u.DisplayName, &u.PasswordHash, &u.Role, &u.DisabledAt, &u.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, User{}, ErrNotFound
	}
	if err != nil {
		return Session{}, User{}, err
	}
	sess.CreatedAt, sess.LastSeenAt, sess.ExpiresAt = utc(sess.CreatedAt), utc(sess.LastSeenAt), utc(sess.ExpiresAt)
	u.CreatedAt, u.DisabledAt = utc(u.CreatedAt), utcPtr(u.DisabledAt)
	return sess, u, nil
}

func (s *PostgresStore) TouchSession(ctx context.Context, tokenHash []byte, now, newExpiresAt time.Time) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE sessions SET last_seen_at = $2, expires_at = $3 WHERE token_hash = $1`,
		tokenHash, now, newExpiresAt)
	return err
}

func (s *PostgresStore) DeleteSession(ctx context.Context, tokenHash []byte) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash)
	return err
}

func (s *PostgresStore) DeleteUserSessions(ctx context.Context, userID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, userID)
	if pgErrCode(err) == pgInvalidText {
		return nil // not a valid id, so there is nothing to delete
	}
	return err
}

func (s *PostgresStore) UserByOAuthIdentity(ctx context.Context, provider, subject string) (User, error) {
	u, err := scanUser(s.pool.QueryRow(ctx,
		`SELECT `+userColumns+` FROM oauth_identities o JOIN users u ON u.id = o.user_id
		 WHERE o.provider = $1 AND o.subject = $2`, provider, subject))
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

func (s *PostgresStore) LinkOAuthIdentity(ctx context.Context, provider, subject, userID string) error {
	return linkOAuthIdentity(ctx, s.pool, provider, subject, userID)
}

func linkOAuthIdentity(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, provider, subject, userID string) error {
	_, err := db.Exec(ctx,
		`INSERT INTO oauth_identities (provider, subject, user_id) VALUES ($1,$2,$3)`,
		provider, subject, userID)
	switch pgErrCode(err) {
	case pgUniqueViolation:
		return ErrConflict
	case pgForeignKeyViolation, pgInvalidText:
		return ErrNotFound
	}
	return err
}
