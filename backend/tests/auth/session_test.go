package auth_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"sre-platform/backend/internal/auth"
	"sre-platform/backend/internal/store"
)

// fakeClock is a settable clock starting at real time, because MemoryStore
// stamps Session.CreatedAt with time.Now().
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock { return &fakeClock{t: time.Now().UTC()} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// recordingStore records every token hash the session manager hands the
// store, so tests can prove the raw token never reaches persistence.
type recordingStore struct {
	*store.MemoryStore
	mu   sync.Mutex
	args [][]byte
	uas  []string
}

func (s *recordingStore) record(b []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.args = append(s.args, bytes.Clone(b))
}

func (s *recordingStore) CreateSession(ctx context.Context, userID string, tokenHash []byte, expiresAt time.Time, ua string) error {
	s.record(tokenHash)
	s.mu.Lock()
	s.uas = append(s.uas, ua)
	s.mu.Unlock()
	return s.MemoryStore.CreateSession(ctx, userID, tokenHash, expiresAt, ua)
}

func (s *recordingStore) SessionByTokenHash(ctx context.Context, tokenHash []byte, now time.Time) (store.Session, store.User, error) {
	s.record(tokenHash)
	return s.MemoryStore.SessionByTokenHash(ctx, tokenHash, now)
}

func (s *recordingStore) TouchSession(ctx context.Context, tokenHash []byte, now, exp time.Time) error {
	s.record(tokenHash)
	return s.MemoryStore.TouchSession(ctx, tokenHash, now, exp)
}

func (s *recordingStore) DeleteSession(ctx context.Context, tokenHash []byte) error {
	s.record(tokenHash)
	return s.MemoryStore.DeleteSession(ctx, tokenHash)
}

func newUser(t *testing.T, st store.AuthStore, email, role string) store.User {
	t.Helper()
	u, err := st.CreateUser(context.Background(), email, "x", "Test", role)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// login issues a session and returns the cookie the client received.
func login(t *testing.T, sm *auth.SessionManager, userID string, presented *http.Cookie) *http.Cookie {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	if presented != nil {
		r.AddCookie(presented)
	}
	w := httptest.NewRecorder()
	if err := sm.Login(context.Background(), w, r, userID); err != nil {
		t.Fatal(err)
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("want one Set-Cookie, got %d", len(cookies))
	}
	return cookies[0]
}

func resolve(sm *auth.SessionManager, c *http.Cookie) (store.User, error) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if c != nil {
		r.AddCookie(c)
	}
	return sm.Resolve(context.Background(), r)
}

func TestSession_OnlyTheHashReachesTheStore(t *testing.T) {
	st := &recordingStore{MemoryStore: store.NewMemoryStore()}
	clock := newClock()
	sm := auth.NewSessionManager(st, true, clock.Now)
	u := newUser(t, st, "a@example.com", store.RoleViewer)

	c := login(t, sm, u.ID, nil)
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil || len(raw) != 32 {
		t.Fatalf("token is not 32 bytes of base64url: %q (%v)", c.Value, err)
	}
	if got, err := resolve(sm, c); err != nil || got.ID != u.ID {
		t.Fatalf("resolve = %+v, %v", got, err)
	}
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.AddCookie(c)
	if err := sm.Logout(context.Background(), httptest.NewRecorder(), r); err != nil {
		t.Fatal(err)
	}

	want := sha256.Sum256([]byte(c.Value))
	if len(st.args) < 4 {
		t.Fatalf("expected create, lookup, touch and delete calls, got %d", len(st.args))
	}
	for i, arg := range st.args {
		if !bytes.Equal(arg, want[:]) {
			t.Errorf("call %d: store got %x, want sha256(token)", i, arg)
		}
		if bytes.Contains(arg, []byte(c.Value)) || bytes.Contains(arg, raw) {
			t.Errorf("call %d: raw token reached the store", i)
		}
	}
}

// The user agent is client-controlled text that ends up in a Postgres TEXT
// column: invalid UTF-8 would fail the insert (a 500 at login) and an
// unbounded value would bloat the table.
func TestSession_UserAgentIsSanitisedBeforeStorage(t *testing.T) {
	st := &recordingStore{MemoryStore: store.NewMemoryStore()}
	sm := auth.NewSessionManager(st, true, newClock().Now)
	u := newUser(t, st, "a@example.com", store.RoleViewer)
	for _, ua := range []string{"\xff\xfebroken\xc3", strings.Repeat("é", 1000), "Mozilla/5.0 (X11)"} {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.Header.Set("User-Agent", ua)
		if err := sm.Login(context.Background(), httptest.NewRecorder(), r, u.ID); err != nil {
			t.Fatal(err)
		}
	}
	if len(st.uas) != 3 {
		t.Fatalf("recorded %d user agents", len(st.uas))
	}
	for _, got := range st.uas {
		if !utf8.ValidString(got) || len(got) > 256 {
			t.Errorf("stored user agent is not valid UTF-8 within 256 bytes: %d bytes, valid=%v", len(got), utf8.ValidString(got))
		}
	}
	if st.uas[2] != "Mozilla/5.0 (X11)" {
		t.Errorf("an ordinary user agent was altered: %q", st.uas[2])
	}
}

func TestSession_TokensAreUnique(t *testing.T) {
	st := store.NewMemoryStore()
	sm := auth.NewSessionManager(st, true, newClock().Now)
	u := newUser(t, st, "a@example.com", store.RoleViewer)
	a := login(t, sm, u.ID, nil)
	b := login(t, sm, u.ID, nil)
	if a.Value == b.Value {
		t.Fatal("two logins produced the same token")
	}
}

func TestSession_IdleExpiryAndSliding(t *testing.T) {
	st := store.NewMemoryStore()
	clock := newClock()
	sm := auth.NewSessionManager(st, true, clock.Now)
	u := newUser(t, st, "a@example.com", store.RoleViewer)
	c := login(t, sm, u.ID, nil)

	// Activity every 11h keeps a 12h idle window alive well past 12h total.
	for range 3 {
		clock.Advance(11 * time.Hour)
		if _, err := resolve(sm, c); err != nil {
			t.Fatalf("session died despite activity at %v: %v", clock.Now(), err)
		}
	}
	clock.Advance(12*time.Hour + time.Second)
	if _, err := resolve(sm, c); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("idle session still valid: %v", err)
	}
}

func TestSession_AbsoluteCapBeatsSliding(t *testing.T) {
	st := store.NewMemoryStore()
	clock := newClock()
	sm := auth.NewSessionManager(st, true, clock.Now)
	u := newUser(t, st, "a@example.com", store.RoleViewer)
	c := login(t, sm, u.ID, nil)

	// 15 x 11h = 165h, still inside the 168h (7d) cap.
	for i := range 15 {
		clock.Advance(11 * time.Hour)
		if _, err := resolve(sm, c); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	clock.Advance(11 * time.Hour) // 176h: the idle window would allow it, the cap does not
	if _, err := resolve(sm, c); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("session outlived the absolute cap: %v", err)
	}
}

func TestSession_TimeoutsOverridable(t *testing.T) {
	st := store.NewMemoryStore()
	clock := newClock()
	sm := auth.NewSessionManager(st, true, clock.Now)
	sm.IdleTimeout = time.Minute
	u := newUser(t, st, "a@example.com", store.RoleViewer)
	c := login(t, sm, u.ID, nil)
	clock.Advance(2 * time.Minute)
	if _, err := resolve(sm, c); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("overridden idle timeout ignored: %v", err)
	}
}

func TestSession_MissingOrUnknownCookie(t *testing.T) {
	st := store.NewMemoryStore()
	sm := auth.NewSessionManager(st, true, newClock().Now)
	if _, err := resolve(sm, nil); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("no cookie: %v", err)
	}
	bogus := &http.Cookie{Name: sm.CookieName(), Value: "AAAA"}
	if _, err := resolve(sm, bogus); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("unknown token: %v", err)
	}
}

func TestSession_DisabledUserRejected(t *testing.T) {
	st := store.NewMemoryStore()
	sm := auth.NewSessionManager(st, true, newClock().Now)
	u := newUser(t, st, "a@example.com", store.RoleViewer)
	c := login(t, sm, u.ID, nil)
	now := time.Now()
	disabled := st.Users[u.ID]
	disabled.DisabledAt = &now
	st.Users[u.ID] = disabled
	if _, err := resolve(sm, c); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("disabled user still resolves: %v", err)
	}
}

func TestSession_LoginRotatesPresentedSession(t *testing.T) {
	st := store.NewMemoryStore()
	sm := auth.NewSessionManager(st, true, newClock().Now)
	u := newUser(t, st, "a@example.com", store.RoleViewer)
	old := login(t, sm, u.ID, nil)
	fresh := login(t, sm, u.ID, old)
	if fresh.Value == old.Value {
		t.Fatal("login reused the presented token")
	}
	if _, err := resolve(sm, old); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("presented session survived login: %v", err)
	}
	if _, err := resolve(sm, fresh); err != nil {
		t.Fatalf("new session invalid: %v", err)
	}
}

func TestSession_LogoutDeletesAndClears(t *testing.T) {
	st := store.NewMemoryStore()
	sm := auth.NewSessionManager(st, true, newClock().Now)
	u := newUser(t, st, "a@example.com", store.RoleViewer)
	c := login(t, sm, u.ID, nil)

	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.AddCookie(c)
	w := httptest.NewRecorder()
	if err := sm.Logout(context.Background(), w, r); err != nil {
		t.Fatal(err)
	}
	if _, err := resolve(sm, c); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("session survived logout: %v", err)
	}
	cleared := w.Result().Cookies()
	if len(cleared) != 1 || cleared[0].Name != c.Name || cleared[0].Value != "" || cleared[0].MaxAge >= 0 {
		t.Fatalf("cookie not cleared: %+v", cleared)
	}
	assertCookieAttrs(t, w.Header().Get("Set-Cookie"), true)
}

func assertCookieAttrs(t *testing.T, header string, secure bool) {
	t.Helper()
	for _, want := range []string{"Path=/", "HttpOnly", "SameSite=Lax"} {
		if !strings.Contains(header, want) {
			t.Errorf("Set-Cookie %q missing %s", header, want)
		}
	}
	if strings.Contains(header, "Domain=") {
		t.Errorf("Set-Cookie %q must not set Domain", header)
	}
	if got := strings.Contains(header, "; Secure"); got != secure {
		t.Errorf("Set-Cookie %q: Secure=%v, want %v", header, got, secure)
	}
}

func TestSession_CookieAttributes(t *testing.T) {
	for _, secure := range []bool{true, false} {
		st := store.NewMemoryStore()
		sm := auth.NewSessionManager(st, secure, newClock().Now)
		u := newUser(t, st, "a@example.com", store.RoleViewer)

		r := httptest.NewRequest(http.MethodPost, "/", nil)
		w := httptest.NewRecorder()
		if err := sm.Login(context.Background(), w, r, u.ID); err != nil {
			t.Fatal(err)
		}
		header := w.Header().Get("Set-Cookie")
		// The __Host- prefix is only honoured by browsers with Secure,
		// Path=/ and no Domain, so it is used exactly when Secure is on.
		wantName := "sage_session"
		if secure {
			wantName = "__Host-sage_session"
		}
		if sm.CookieName() != wantName || !strings.HasPrefix(header, wantName+"=") {
			t.Errorf("secure=%v: cookie %q, CookieName %q, want %q", secure, header, sm.CookieName(), wantName)
		}
		assertCookieAttrs(t, header, secure)
	}
}
