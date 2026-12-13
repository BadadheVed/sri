package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"sre-platform/backend/internal/store"
)

const (
	DefaultIdleTimeout     = 12 * time.Hour
	DefaultAbsoluteTimeout = 7 * 24 * time.Hour

	// The __Host- prefix makes browsers refuse the cookie unless it is
	// Secure, Path=/ and has no Domain, so a sibling subdomain cannot plant
	// or shadow it. Browsers drop it entirely over plain HTTP, hence the
	// unprefixed name when Secure is off (local development).
	secureCookieName   = "__Host-sage_session"
	insecureCookieName = "sage_session"
)

// ErrNoSession means the request carries no valid session: no cookie, an
// unknown or expired token, or a disabled user.
var ErrNoSession = errors.New("auth: no valid session")

// SessionManager issues and resolves server-side sessions. The client holds
// a random token; the store only ever sees sha256(token), so a database
// leak does not hand out live sessions.
type SessionManager struct {
	Store  store.AuthStore
	Secure bool
	// IdleTimeout slides on every request; AbsoluteTimeout caps a session's
	// life from creation no matter how active it is.
	IdleTimeout, AbsoluteTimeout time.Duration
	Now                          func() time.Time
}

func NewSessionManager(st store.AuthStore, secure bool, now func() time.Time) *SessionManager {
	if now == nil {
		now = time.Now
	}
	return &SessionManager{
		Store: st, Secure: secure,
		IdleTimeout: DefaultIdleTimeout, AbsoluteTimeout: DefaultAbsoluteTimeout,
		Now: now,
	}
}

func (sm *SessionManager) CookieName() string {
	if sm.Secure {
		return secureCookieName
	}
	return insecureCookieName
}

const maxUserAgentBytes = 256

// storableUserAgent makes a client-supplied User-Agent safe for a TEXT
// column: invalid UTF-8 would fail the insert (and so the login) and an
// unbounded value would bloat the sessions table.
func storableUserAgent(ua string) string {
	ua = strings.ToValidUTF8(ua, "")
	if len(ua) > maxUserAgentBytes {
		// Cut at a rune boundary so the result is still valid UTF-8.
		cut := maxUserAgentBytes
		for cut > 0 && !utf8.RuneStart(ua[cut]) {
			cut--
		}
		ua = ua[:cut]
	}
	return ua
}

// earlier is min for times; the min builtin only orders numbers and strings.
func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// Login starts a new session for userID and sets its cookie. Any session the
// request presented is deleted, so a token planted before sign-in (session
// fixation) is useless afterwards.
func (sm *SessionManager) Login(ctx context.Context, w http.ResponseWriter, r *http.Request, userID string) error {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return fmt.Errorf("session token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	expires := sm.Now().Add(min(sm.IdleTimeout, sm.AbsoluteTimeout))
	if err := sm.Store.CreateSession(ctx, userID, hashToken(token), expires, storableUserAgent(r.UserAgent())); err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	if c, err := r.Cookie(sm.CookieName()); err == nil && c.Value != "" {
		if err := sm.Store.DeleteSession(ctx, hashToken(c.Value)); err != nil {
			return fmt.Errorf("delete presented session: %w", err)
		}
	}
	sm.setCookie(w, token, int(sm.AbsoluteTimeout.Seconds()))
	return nil
}

// Resolve returns the user behind the request's session cookie and slides
// its expiry. ErrNoSession covers every "not signed in" case; other errors
// are store failures.
func (sm *SessionManager) Resolve(ctx context.Context, r *http.Request) (store.User, error) {
	c, err := r.Cookie(sm.CookieName())
	if err != nil || c.Value == "" {
		return store.User{}, ErrNoSession
	}
	hash := hashToken(c.Value)
	now := sm.Now()
	// Look up first: TouchSession does not check expiry, so touching an
	// unresolved token could revive an expired session.
	sess, user, err := sm.Store.SessionByTokenHash(ctx, hash, now)
	if errors.Is(err, store.ErrNotFound) {
		return store.User{}, ErrNoSession
	}
	if err != nil {
		return store.User{}, fmt.Errorf("resolve session: %w", err)
	}
	newExpiry := earlier(sess.CreatedAt.Add(sm.AbsoluteTimeout), now.Add(sm.IdleTimeout))
	if !newExpiry.After(now) {
		return store.User{}, ErrNoSession
	}
	if err := sm.Store.TouchSession(ctx, hash, now, newExpiry); err != nil {
		return store.User{}, fmt.Errorf("touch session: %w", err)
	}
	return user, nil
}

// Logout deletes the presented session (if any) and clears the cookie.
func (sm *SessionManager) Logout(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	if c, err := r.Cookie(sm.CookieName()); err == nil && c.Value != "" {
		if err := sm.Store.DeleteSession(ctx, hashToken(c.Value)); err != nil {
			return fmt.Errorf("delete session: %w", err)
		}
	}
	sm.setCookie(w, "", -1)
	return nil
}

func (sm *SessionManager) setCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     sm.CookieName(),
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   sm.Secure,
		SameSite: http.SameSiteLaxMode,
	})
}
