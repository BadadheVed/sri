package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Sentinel errors shared by every store implementation, so callers branch on
// errors.Is and never on driver-specific text.
var (
	ErrNotFound      = errors.New("store: not found")
	ErrEmailTaken    = errors.New("store: email already in use")
	ErrSetupClosed   = errors.New("store: setup already completed")
	ErrSetupRequired = errors.New("store: setup is required")
	ErrConflict      = errors.New("store: conflict")
)

const (
	RoleAdmin  = "admin"
	RoleViewer = "viewer"
)

type User struct {
	ID, Email, DisplayName, Role string // Role: "admin" | "viewer"
	PasswordHash                 string `json:"-"` // "" for OAuth-only users; never serialized
	DisabledAt                   *time.Time
	CreatedAt                    time.Time
}

type Session struct {
	UserID                           string
	CreatedAt, LastSeenAt, ExpiresAt time.Time
}

type AuthStore interface {
	// CreateFirstAdmin is atomic: it returns ErrSetupClosed if ANY user exists,
	// so concurrent first sign-ups produce exactly one admin.
	CreateFirstAdmin(ctx context.Context, email, passwordHash, displayName string) (User, error)
	// CreateUser returns ErrEmailTaken when the email is in use (case-insensitive).
	CreateUser(ctx context.Context, email, passwordHash, displayName, role string) (User, error)
	// CreateOAuthUser creates a passwordless viewer and links the verified
	// identity atomically. It returns ErrSetupRequired on an empty system,
	// ErrEmailTaken for an existing email, or ErrConflict for an owned identity.
	CreateOAuthUser(ctx context.Context, provider, subject, email, displayName string) (User, error)
	// UserByEmail matches case-insensitively; ErrNotFound if there is no such user.
	UserByEmail(ctx context.Context, email string) (User, error)
	UserByID(ctx context.Context, id string) (User, error)
	CountUsers(ctx context.Context) (int, error)
	// CreateSession stores only the token hash. ErrConflict if the hash exists,
	// ErrNotFound if the user does not.
	CreateSession(ctx context.Context, userID string, tokenHash []byte, expiresAt time.Time, userAgent string) error
	// SessionByTokenHash returns ErrNotFound if the session is missing, expired
	// (expires_at <= now) or its user is disabled.
	SessionByTokenHash(ctx context.Context, tokenHash []byte, now time.Time) (Session, User, error)
	// TouchSession records activity and moves the expiry. It does not check
	// expiry itself: callers must resolve the session through
	// SessionByTokenHash (which rejects expired sessions) before touching, or
	// an expired session could be revived. A session that has since been
	// deleted (logout race) is not an error.
	TouchSession(ctx context.Context, tokenHash []byte, now, newExpiresAt time.Time) error
	// DeleteSession and DeleteUserSessions are idempotent: removing nothing is not an error.
	DeleteSession(ctx context.Context, tokenHash []byte) error
	DeleteUserSessions(ctx context.Context, userID string) error
	UserByOAuthIdentity(ctx context.Context, provider, subject string) (User, error) // ErrNotFound
	// LinkOAuthIdentity returns ErrConflict if (provider, subject) is already
	// linked, to anyone, and ErrNotFound if the user does not exist.
	LinkOAuthIdentity(ctx context.Context, provider, subject, userID string) error
}

// validRole is checked by both implementations so the in-memory fake rejects
// what the database CHECK constraint would.
func validRole(role string) error {
	if role != RoleAdmin && role != RoleViewer {
		return fmt.Errorf("invalid role %q: want %q or %q", role, RoleAdmin, RoleViewer)
	}
	return nil
}
