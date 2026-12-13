package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/crypto/bcrypt"

	"sre-platform/backend/internal/api"
	"sre-platform/backend/internal/auth"
	"sre-platform/backend/internal/store"
)

const (
	testOrigin     = "http://app.test"
	testSetupToken = "dummy-setup-token-for-tests"
	testPassword   = "correct horse battery"
)

// fakeClock starts at real time because MemoryStore stamps Session.CreatedAt
// with time.Now(); the server's clock must be comparable to it.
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

// env is one API server over an in-memory store, driven through its real
// http.Handler.
type env struct {
	t     *testing.T
	cfg   api.Config
	st    *store.MemoryStore
	srv   *api.Server
	h     http.Handler
	clock *fakeClock
}

// newEnv builds a Server with the first-admin flow enabled (setup token set,
// signup closed, Secure cookies); mutate adjusts the Config. register runs
// before Handler() so a test can add routes through Public/Protected.
func newEnv(t *testing.T, mutate func(*api.Config), register func(*api.Server)) *env {
	t.Helper()
	return newEnvOn(t, store.NewMemoryStore(), mutate, register)
}

func newEnvOn(t *testing.T, st store.Full, mutate func(*api.Config), register func(*api.Server)) *env {
	t.Helper()
	return newEnvWith(t, st, mutate, nil, register)
}

// newEnvWith is newEnvOn plus a hook on the Deps, for tests that need the
// settings service or the ticket store.
func newEnvWith(t *testing.T, st store.Full, mutate func(*api.Config), mutateDeps func(*api.Deps), register func(*api.Server)) *env {
	t.Helper()
	cfg := api.Config{
		SetupToken:     testSetupToken,
		AllowedOrigins: []string{testOrigin},
		CookieSecure:   true,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	clock := newClock()
	deps := api.Deps{Store: st, Hasher: auth.NewHasher(bcrypt.MinCost), Now: clock.Now}
	if mutateDeps != nil {
		mutateDeps(&deps)
	}
	srv := api.New(cfg, deps)
	if register != nil {
		register(srv)
	}
	e := &env{t: t, cfg: cfg, srv: srv, h: srv.Handler(), clock: clock}
	e.st, _ = st.(*store.MemoryStore)
	return e
}

type reqOpt func(*http.Request)

func withCookie(c *http.Cookie) reqOpt { return func(r *http.Request) { r.AddCookie(c) } }
func withOrigin(o string) reqOpt {
	return func(r *http.Request) {
		if o == "" {
			r.Header.Del("Origin")
		} else {
			r.Header.Set("Origin", o)
		}
	}
}
func withRemote(addr string) reqOpt { return func(r *http.Request) { r.RemoteAddr = addr } }
func withHeader(k, v string) reqOpt { return func(r *http.Request) { r.Header.Set(k, v) } }

// newRequest builds a request as the browser (via the Next proxy) would send
// it: JSON body, allowlisted Origin, a stable public client address.
func newRequest(method, path string, body any, opts ...reqOpt) *http.Request {
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	case []byte:
		rd = bytes.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			panic(err)
		}
		rd = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(method, path, rd)
	r.RemoteAddr = "198.51.100.10:4000"
	r.Header.Set("Origin", testOrigin)
	if rd != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	for _, o := range opts {
		o(r)
	}
	return r
}

func (e *env) do(method, path string, body any, opts ...reqOpt) *httptest.ResponseRecorder {
	e.t.Helper()
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, newRequest(method, path, body, opts...))
	return w
}

// firstAdmin signs up the first admin through the API and returns the response.
func (e *env) firstAdmin(email string) *httptest.ResponseRecorder {
	e.t.Helper()
	w := e.do("POST", "/auth/signup", map[string]string{
		"email": email, "password": testPassword, "name": "Admin", "setup_token": testSetupToken,
	})
	if w.Code != http.StatusCreated {
		e.t.Fatalf("first admin signup = %d: %s", w.Code, w.Body)
	}
	return w
}

// seedUser inserts a user directly with a real hash of testPassword.
func (e *env) seedUser(email, role string) store.User {
	e.t.Helper()
	hash, err := auth.NewHasher(bcrypt.MinCost).Hash(testPassword)
	if err != nil {
		e.t.Fatal(err)
	}
	u, err := e.st.CreateUser(context.Background(), email, hash, "Seeded", role)
	if err != nil {
		e.t.Fatal(err)
	}
	return u
}

func (e *env) cookieName() string {
	if e.cfg.CookieSecure {
		return "__Host-sage_session"
	}
	return "sage_session"
}

// loginAs signs the seeded user in and returns the session cookie.
func (e *env) loginAs(email string) *http.Cookie {
	e.t.Helper()
	w := e.do("POST", "/auth/login", map[string]string{"email": email, "password": testPassword})
	if w.Code != http.StatusOK {
		e.t.Fatalf("login %s = %d: %s", email, w.Code, w.Body)
	}
	return sessionCookie(e.t, w)
}

func sessionCookie(t *testing.T, w *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if strings.HasSuffix(c.Name, "sage_session") && c.Value != "" {
			return c
		}
	}
	t.Fatalf("no session cookie in response (headers: %v)", w.Header())
	return nil
}

func decode[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return v
}

type errBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func errorCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	b := decode[errBody](t, w)
	if b.Error.Code == "" || b.Error.Message == "" {
		t.Fatalf("not an error envelope: %s", w.Body)
	}
	return b.Error.Code
}

// walkedRoute is one concrete route found by chi.Walk, with path parameters
// and wildcards replaced so it can be requested.
type walkedRoute struct{ Method, Pattern, Path string }

func (r walkedRoute) String() string { return r.Method + " " + r.Pattern }

// walkRoutes lists every route registered on h (which must be a chi router).
// B4 reuses it, with the real routes registered, in its own default-deny test.
func walkRoutes(t *testing.T, h http.Handler) []walkedRoute {
	t.Helper()
	routes, ok := h.(chi.Routes)
	if !ok {
		t.Fatalf("handler %T is not a chi router, so it cannot be walked", h)
	}
	var out []walkedRoute
	err := chi.Walk(routes, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		out = append(out, walkedRoute{Method: method, Pattern: route, Path: concretePath(route)})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatal("walk found no routes: a default-deny test over nothing proves nothing")
	}
	return out
}

func concretePath(pattern string) string {
	p := strings.ReplaceAll(pattern, "/*", "/x")
	for {
		start := strings.Index(p, "{")
		if start < 0 {
			return p
		}
		end := strings.Index(p[start:], "}")
		if end < 0 {
			return p
		}
		p = p[:start] + "x" + p[start+end+1:]
	}
}

// assertDefaultDeny requests every walked route with no cookie, and then with
// a cookie that names no session, and fails unless it is refused with 401
// `unauthenticated`. Only routes in allow (keyed "METHOD /pattern") may answer
// anything else. The Origin header is deliberately present: the 401 must come
// from the session check, not from CSRF.
func assertDefaultDeny(t *testing.T, h http.Handler, cookieName string, allow map[string]bool) {
	t.Helper()
	bogus := &http.Cookie{Name: cookieName, Value: "bm90LWEtcmVhbC1zZXNzaW9uLXRva2Vu"}
	for _, rt := range walkRoutes(t, h) {
		if allow[rt.String()] {
			continue
		}
		for name, opts := range map[string][]reqOpt{"no cookie": nil, "unknown session": {withCookie(bogus)}} {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, newRequest(rt.Method, rt.Path, nil, opts...))
			if w.Code != http.StatusUnauthorized {
				t.Errorf("%s with %s: status %d, want 401 (route is reachable without a session)", rt, name, w.Code)
				continue
			}
			if code := errorCode(t, w); code != "unauthenticated" {
				t.Errorf("%s with %s: error code %q, want unauthenticated", rt, name, code)
			}
		}
	}
}

// assertForbiddenForCookie requests the given routes with cookie and fails
// unless each answers 403 `forbidden`: the role check, not the CSRF or
// session check, must be what stops a viewer.
func assertForbiddenForCookie(t *testing.T, h http.Handler, cookie *http.Cookie, routes []walkedRoute) {
	t.Helper()
	for _, rt := range routes {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, newRequest(rt.Method, rt.Path, nil, withCookie(cookie)))
		if w.Code != http.StatusForbidden || errorCode(t, w) != "forbidden" {
			t.Errorf("%s as %s: status %d body %s, want 403 forbidden", rt, cookie.Name, w.Code, w.Body)
		}
	}
}
