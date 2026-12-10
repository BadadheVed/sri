package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"sre-platform/backend/internal/api"
	"sre-platform/backend/internal/auth"
	"sre-platform/backend/internal/store"
)

type userJSON struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
	Role  string `json:"role"`
}

type authResponse struct {
	User userJSON `json:"user"`
}

// keysOf returns the sorted top-level keys of a JSON object, so a test can
// assert the wire shape exactly (no extra field can slip in).
func keysOf(t *testing.T, raw []byte) []string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("not a JSON object: %q", raw)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func TestProviders_Shape(t *testing.T) {
	e := newEnv(t, func(c *api.Config) {
		c.AllowSignup = true
		c.OAuth = api.OAuthConfig{RedirectBase: testOrigin, GitHub: api.OAuthProviderConfig{ClientID: "id", ClientSecret: "secret"}}
	}, nil)

	w := e.do("GET", "/auth/providers", nil, withOrigin(""))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if got := strings.Join(keysOf(t, w.Body.Bytes()), ","); got != "github,google,needs_setup,password,signup_open" {
		t.Fatalf("keys = %s", got)
	}
	got := decode[map[string]bool](t, w)
	want := map[string]bool{"password": true, "github": true, "google": false, "signup_open": true, "needs_setup": true}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}

	e.firstAdmin("admin@example.com")
	w = e.do("GET", "/auth/providers", nil)
	if decode[map[string]bool](t, w)["needs_setup"] {
		t.Error("needs_setup still true after the first user exists")
	}
}

func TestProviders_SignupClosedByDefault(t *testing.T) {
	e := newEnv(t, nil, nil)
	got := decode[map[string]bool](t, e.do("GET", "/auth/providers", nil))
	if got["signup_open"] || got["github"] || got["google"] || !got["password"] {
		t.Fatalf("providers = %v", got)
	}
}

func TestSignup_FirstAdmin(t *testing.T) {
	e := newEnv(t, nil, nil)
	w := e.do("POST", "/auth/signup", map[string]string{
		"email": "  Admin@Example.COM ", "password": testPassword, "name": "  Ada Admin ", "setup_token": testSetupToken,
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if got := strings.Join(keysOf(t, w.Body.Bytes()), ","); got != "user" {
		t.Fatalf("response keys = %s, want only user", got)
	}
	var body struct {
		User json.RawMessage `json:"user"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	if got := strings.Join(keysOf(t, body.User), ","); got != "email,id,name,role" {
		t.Fatalf("user keys = %s", got)
	}
	u := decode[authResponse](t, w).User
	if u.Role != "admin" || u.Email != "admin@example.com" || u.Name != "Ada Admin" || u.ID == "" {
		t.Fatalf("user = %+v", u)
	}

	c := sessionCookie(t, w)
	if c.Name != "__Host-sage_session" || !c.HttpOnly || !c.Secure || c.Path != "/" || c.Domain != "" || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookie attributes: %+v", c)
	}

	// The cookie is a working session.
	me := e.do("GET", "/auth/me", nil, withCookie(c))
	if me.Code != http.StatusOK || decode[userJSON](t, me).ID != u.ID {
		t.Fatalf("me with signup cookie: %d %s", me.Code, me.Body)
	}
}

func TestSignup_CookieNotSecureWhenConfigured(t *testing.T) {
	e := newEnv(t, func(c *api.Config) { c.CookieSecure = false }, nil)
	c := sessionCookie(t, e.firstAdmin("admin@example.com"))
	if c.Name != "sage_session" || c.Secure {
		t.Fatalf("cookie = %+v, want unprefixed and not Secure for plain-HTTP dev", c)
	}
}

func TestSignup_FirstAdminNeedsTheSetupToken(t *testing.T) {
	cases := []struct {
		name  string
		token any
		cfg   string
		code  string
	}{
		{"missing token", nil, testSetupToken, "setup_token_required"},
		{"empty token", "", testSetupToken, "setup_token_required"},
		{"wrong token", "not-the-token", testSetupToken, "setup_token_required"},
		{"prefix of the token", testSetupToken[:10], testSetupToken, "setup_token_required"},
		{"token plus suffix", testSetupToken + "x", testSetupToken, "setup_token_required"},
		// "" == "" must never pass: with no SETUP_TOKEN configured nobody
		// may create the first admin, whatever they send.
		{"unconfigured, empty sent", "", "", "setup_token_required"},
		{"unconfigured, missing", nil, "", "setup_token_required"},
		{"unconfigured, token sent", testSetupToken, "", "setup_token_required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, func(c *api.Config) { c.SetupToken = tc.cfg }, nil)
			body := map[string]any{"email": "admin@example.com", "password": testPassword, "name": "Admin"}
			if tc.token != nil {
				body["setup_token"] = tc.token
			}
			w := e.do("POST", "/auth/signup", body)
			if w.Code != http.StatusForbidden || errorCode(t, w) != tc.code {
				t.Fatalf("status %d: %s, want 403 %s", w.Code, w.Body, tc.code)
			}
			if len(w.Result().Cookies()) != 0 {
				t.Error("a refused signup must not set a cookie")
			}
			if n, _ := e.st.CountUsers(context.Background()); n != 0 {
				t.Fatalf("%d users created despite the refusal", n)
			}
		})
	}
}

// A missing, empty, unconfigured and wrong token share one code, so a client
// has a single case to handle; the message says which one it was.
func TestSignup_SetupTokenMessagesSayWhatToDo(t *testing.T) {
	post := func(e *env, token string) string {
		w := e.do("POST", "/auth/signup", map[string]string{"email": "a@example.com", "password": testPassword, "name": "A", "setup_token": token})
		return decode[errBody](t, w).Error.Message
	}
	unconfigured := post(newEnv(t, func(c *api.Config) { c.SetupToken = "" }, nil), "anything")
	missing := post(newEnv(t, nil, nil), "")
	wrong := post(newEnv(t, nil, nil), "nope")
	if !strings.Contains(unconfigured, "SETUP_TOKEN") {
		t.Errorf("unconfigured message does not name the variable to set: %q", unconfigured)
	}
	if unconfigured == missing || missing == wrong || unconfigured == wrong {
		t.Errorf("messages should differ: %q / %q / %q", unconfigured, missing, wrong)
	}
}

func TestSignup_ResponseNeverEchoesTheSetupToken(t *testing.T) {
	e := newEnv(t, nil, nil)
	w := e.do("POST", "/auth/signup", map[string]string{
		"email": "admin@example.com", "password": testPassword, "name": "Admin", "setup_token": "wrong-but-distinctive-token",
	})
	if strings.Contains(w.Body.String(), "wrong-but-distinctive-token") || strings.Contains(w.Body.String(), testSetupToken) {
		t.Fatalf("response leaks a setup token: %s", w.Body)
	}
}

// Sixteen simultaneous sign-ups, all holding the valid setup token and
// arriving from different addresses (so the rate limiter is not what stops
// them): the store's atomic CreateFirstAdmin must let exactly one win.
func TestSignup_ConcurrentFirstSignupsCreateExactlyOneAdmin(t *testing.T) {
	e := newEnv(t, nil, nil)
	const n = 16
	var (
		wg      sync.WaitGroup
		start   = make(chan struct{})
		mu      sync.Mutex
		results []int
		codes   []string
	)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			w := e.do("POST", "/auth/signup", map[string]string{
				"email": fmt.Sprintf("racer%d@example.com", i), "password": testPassword, "name": "Racer", "setup_token": testSetupToken,
			}, withRemote(fmt.Sprintf("198.51.100.%d:4000", i+1)))
			mu.Lock()
			defer mu.Unlock()
			results = append(results, w.Code)
			if w.Code != http.StatusCreated {
				codes = append(codes, errorCode(t, w))
			}
		}()
	}
	close(start)
	wg.Wait()

	created, forbidden := 0, 0
	for _, code := range results {
		switch code {
		case http.StatusCreated:
			created++
		case http.StatusForbidden:
			forbidden++
		default:
			t.Errorf("unexpected status %d", code)
		}
	}
	if created != 1 || forbidden != n-1 {
		t.Fatalf("created=%d forbidden=%d, want 1 and %d (codes %v)", created, forbidden, n-1, codes)
	}
	for _, c := range codes {
		if c != "setup_closed" && c != "signup_closed" {
			t.Errorf("loser got code %q, want setup_closed (or signup_closed if it saw the winner)", c)
		}
	}
	if users, _ := e.st.CountUsers(context.Background()); users != 1 {
		t.Fatalf("%d users, want 1", users)
	}
	for _, u := range e.st.Users {
		if u.Role != store.RoleAdmin {
			t.Errorf("the only user has role %q", u.Role)
		}
	}
}

func TestSignup_AfterSetupIsClosedUnlessAllowed(t *testing.T) {
	body := map[string]string{"email": "viewer@example.com", "password": testPassword, "name": "Vera"}

	closed := newEnv(t, nil, nil)
	closed.firstAdmin("admin@example.com")
	w := closed.do("POST", "/auth/signup", body)
	if w.Code != http.StatusForbidden || errorCode(t, w) != "signup_closed" {
		t.Fatalf("closed signup: %d %s", w.Code, w.Body)
	}
	// The setup token must not be a back door once an admin exists.
	withToken := map[string]string{"email": "viewer@example.com", "password": testPassword, "name": "Vera", "setup_token": testSetupToken}
	if w := closed.do("POST", "/auth/signup", withToken); w.Code != http.StatusForbidden {
		t.Fatalf("setup token created a second user: %d %s", w.Code, w.Body)
	}

	open := newEnv(t, func(c *api.Config) { c.AllowSignup = true }, nil)
	open.firstAdmin("admin@example.com")
	w = open.do("POST", "/auth/signup", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("open signup: %d %s", w.Code, w.Body)
	}
	if u := decode[authResponse](t, w).User; u.Role != "viewer" {
		t.Fatalf("self-service signup role = %q, want viewer", u.Role)
	}
	if sessionCookie(t, w).Value == "" {
		t.Fatal("no session cookie")
	}
	// Open signup must not let anyone claim admin by sending a role.
	w = open.do("POST", "/auth/signup", map[string]string{
		"email": "sneaky@example.com", "password": testPassword, "name": "Sly", "role": "admin",
	})
	if w.Code != http.StatusBadRequest || errorCode(t, w) != "bad_request" {
		t.Fatalf("role field accepted: %d %s", w.Code, w.Body)
	}
}

func TestSignup_DuplicateEmailIsConflictRegardlessOfCase(t *testing.T) {
	e := newEnv(t, func(c *api.Config) { c.AllowSignup = true }, nil)
	e.firstAdmin("admin@example.com")
	w := e.do("POST", "/auth/signup", map[string]string{"email": "ADMIN@Example.com", "password": testPassword, "name": "Dup"})
	if w.Code != http.StatusConflict || errorCode(t, w) != "account_exists" {
		t.Fatalf("duplicate: %d %s", w.Code, w.Body)
	}
	if msg := decode[errBody](t, w).Error.Message; strings.Contains(strings.ToLower(msg), "email") || strings.Contains(strings.ToLower(msg), "admin@") {
		t.Errorf("message %q says which field collided", msg)
	}
	if n, _ := e.st.CountUsers(context.Background()); n != 1 {
		t.Fatalf("%d users", n)
	}
}

func TestSignup_Validation(t *testing.T) {
	long := strings.Repeat("a", 250)
	cases := []struct {
		name string
		body map[string]string
		code string
	}{
		{"empty email", map[string]string{"email": "", "password": testPassword, "name": "A"}, "invalid_email"},
		{"no at sign", map[string]string{"email": "nope", "password": testPassword, "name": "A"}, "invalid_email"},
		{"display form", map[string]string{"email": "Bob <bob@example.com>", "password": testPassword, "name": "A"}, "invalid_email"},
		{"angle form", map[string]string{"email": "<bob@example.com>", "password": testPassword, "name": "A"}, "invalid_email"},
		{"two addresses", map[string]string{"email": "a@example.com, b@example.com", "password": testPassword, "name": "A"}, "invalid_email"},
		{"over 254 chars", map[string]string{"email": long + "@example.com", "password": testPassword, "name": "A"}, "invalid_email"},
		{"short password", map[string]string{"email": "a@example.com", "password": "short", "name": "A"}, "weak_password"},
		{"73 byte password", map[string]string{"email": "a@example.com", "password": strings.Repeat("p", 73), "name": "A"}, "weak_password"},
		{"blank password", map[string]string{"email": "a@example.com", "password": strings.Repeat(" ", 12), "name": "A"}, "weak_password"},
		{"name too long", map[string]string{"email": "a@example.com", "password": testPassword, "name": strings.Repeat("n", 101)}, "invalid_name"},
		{"name blank", map[string]string{"email": "a@example.com", "password": testPassword, "name": "   "}, "invalid_name"},
		{"name with control char", map[string]string{"email": "a@example.com", "password": testPassword, "name": "A\x00B"}, "invalid_name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, nil, nil)
			tc.body["setup_token"] = testSetupToken
			w := e.do("POST", "/auth/signup", tc.body)
			if w.Code != http.StatusBadRequest || errorCode(t, w) != tc.code {
				t.Fatalf("status %d: %s, want 400 %s", w.Code, w.Body, tc.code)
			}
			if n, _ := e.st.CountUsers(context.Background()); n != 0 {
				t.Fatal("a rejected signup created a user")
			}
		})
	}

	t.Run("weak password message says which rule", func(t *testing.T) {
		e := newEnv(t, nil, nil)
		w := e.do("POST", "/auth/signup", map[string]string{"email": "a@example.com", "password": "short", "name": "A", "setup_token": testSetupToken})
		if msg := decode[errBody](t, w).Error.Message; !strings.Contains(msg, "10") {
			t.Errorf("message %q does not state the minimum length", msg)
		}
	})

	t.Run("boundary values are accepted", func(t *testing.T) {
		e := newEnv(t, nil, nil)
		// 64 + 1 + 189 = 254, the longest address the API accepts.
		email := strings.Repeat("a", 64) + "@" + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 61)
		if len(email) != 254 {
			t.Fatalf("test setup: email is %d chars", len(email))
		}
		w := e.do("POST", "/auth/signup", map[string]string{
			"email": email, "password": strings.Repeat("p", 72), "name": strings.Repeat("n", 100), "setup_token": testSetupToken,
		})
		if w.Code != http.StatusCreated {
			t.Fatalf("254-char email, 72-byte password, 100-char name: %d %s", w.Code, w.Body)
		}
	})
}

func TestSignup_NormalisesEmailForLogin(t *testing.T) {
	e := newEnv(t, nil, nil)
	e.firstAdmin("  Mixed.Case@Example.COM ")
	for _, email := range []string{"mixed.case@example.com", "MIXED.CASE@EXAMPLE.COM", " Mixed.Case@Example.com "} {
		w := e.do("POST", "/auth/login", map[string]string{"email": email, "password": testPassword})
		if w.Code != http.StatusOK {
			t.Errorf("login as %q: %d %s", email, w.Code, w.Body)
		}
	}
	for _, u := range e.st.Users {
		if u.Email != "mixed.case@example.com" {
			t.Errorf("stored email %q is not normalised", u.Email)
		}
	}
}

func TestLogin_Success(t *testing.T) {
	e := newEnv(t, nil, nil)
	e.seedUser("viewer@example.com", store.RoleViewer)
	w := e.do("POST", "/auth/login", map[string]string{"email": "viewer@example.com", "password": testPassword})
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if got := strings.Join(keysOf(t, w.Body.Bytes()), ","); got != "user" {
		t.Fatalf("response keys = %s", got)
	}
	if u := decode[authResponse](t, w).User; u.Email != "viewer@example.com" || u.Role != "viewer" || u.Name != "Seeded" {
		t.Fatalf("user = %+v", u)
	}
	c := sessionCookie(t, w)
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookie attributes: %+v", c)
	}
}

// Unknown email, wrong password, disabled user and an OAuth-only user (no
// password hash) must be indistinguishable to the client: same status, same
// body, no cookie.
func TestLogin_FailuresAreIndistinguishable(t *testing.T) {
	e := newEnv(t, nil, nil)
	e.seedUser("real@example.com", store.RoleViewer)
	off := e.seedUser("disabled@example.com", store.RoleViewer)
	now := time.Now()
	u := e.st.Users[off.ID]
	u.DisabledAt = &now
	e.st.Users[off.ID] = u
	if _, err := e.st.CreateUser(context.Background(), "oauth@example.com", "", "OAuth", store.RoleViewer); err != nil {
		t.Fatal(err)
	}

	attempts := []struct{ name, email, password string }{
		{"unknown email", "ghost@example.com", testPassword},
		{"wrong password", "real@example.com", "this is the wrong one"},
		{"disabled user, right password", "disabled@example.com", testPassword},
		{"oauth-only user", "oauth@example.com", testPassword},
		{"oauth-only user, empty password", "oauth@example.com", ""},
		{"password over 72 bytes", "real@example.com", testPassword + strings.Repeat("x", 80)},
		{"malformed email", "not an email", testPassword},
		{"email with NUL", "real@example.com\u0000", testPassword},
		{"email with control character", "real@exam\x1fple.com", testPassword},
		{"email with invalid UTF-8", "real@exam\xffple.com", testPassword},
	}
	var first *httptest.ResponseRecorder
	for i, a := range attempts {
		w := e.do("POST", "/auth/login", map[string]string{"email": a.email, "password": a.password},
			withRemote(fmt.Sprintf("198.51.100.%d:1", 30+i))) // spread across IPs so the limiter stays out of it
		if w.Code != http.StatusUnauthorized || errorCode(t, w) != "invalid_credentials" {
			t.Fatalf("%s: %d %s", a.name, w.Code, w.Body)
		}
		if len(w.Result().Cookies()) != 0 {
			t.Errorf("%s: failed login set a cookie", a.name)
		}
		if first == nil {
			first = w
		} else if !bytes.Equal(first.Body.Bytes(), w.Body.Bytes()) {
			t.Errorf("%s: body %s differs from %s", a.name, w.Body, first.Body)
		}
	}
}

// A password that is the stored one plus junk past byte 72 must not verify:
// bcrypt ignores everything after byte 72, so without the explicit check a
// 72-byte password would accept any suffix.
func TestLogin_LongPasswordSuffixDoesNotVerify(t *testing.T) {
	e := newEnv(t, nil, nil)
	pw := strings.Repeat("p", 72)
	w := e.do("POST", "/auth/signup", map[string]string{"email": "a@example.com", "password": pw, "name": "A", "setup_token": testSetupToken})
	if w.Code != http.StatusCreated {
		t.Fatalf("signup: %d %s", w.Code, w.Body)
	}
	if w := e.do("POST", "/auth/login", map[string]string{"email": "a@example.com", "password": pw}); w.Code != http.StatusOK {
		t.Fatalf("exact 72-byte password rejected: %d", w.Code)
	}
	if w := e.do("POST", "/auth/login", map[string]string{"email": "a@example.com", "password": pw + "anything"}); w.Code != http.StatusUnauthorized {
		t.Fatalf("72-byte password + suffix accepted: %d", w.Code)
	}
}

func TestLogin_RotatesTheSessionItIsPresentedWith(t *testing.T) {
	e := newEnv(t, nil, nil)
	e.seedUser("v@example.com", store.RoleViewer)
	old := e.loginAs("v@example.com")

	w := e.do("POST", "/auth/login", map[string]string{"email": "v@example.com", "password": testPassword}, withCookie(old))
	if w.Code != http.StatusOK {
		t.Fatalf("login: %d %s", w.Code, w.Body)
	}
	fresh := sessionCookie(t, w)
	if fresh.Value == old.Value {
		t.Fatal("login reused the presented token")
	}
	if w := e.do("GET", "/auth/me", nil, withCookie(old)); w.Code != http.StatusUnauthorized {
		t.Fatalf("old cookie still works after login: %d", w.Code)
	}
	if w := e.do("GET", "/auth/me", nil, withCookie(fresh)); w.Code != http.StatusOK {
		t.Fatalf("new cookie rejected: %d", w.Code)
	}
}

func TestLogout_KillsTheSession(t *testing.T) {
	e := newEnv(t, nil, nil)
	e.seedUser("v@example.com", store.RoleViewer)
	c := e.loginAs("v@example.com")

	w := e.do("POST", "/auth/logout", nil, withCookie(c))
	if w.Code != http.StatusNoContent || w.Body.Len() != 0 {
		t.Fatalf("logout: %d %q", w.Code, w.Body)
	}
	cleared := w.Result().Cookies()
	if len(cleared) != 1 || cleared[0].Name != c.Name || cleared[0].Value != "" || cleared[0].MaxAge >= 0 {
		t.Fatalf("cookie not cleared: %+v", cleared)
	}
	if w := e.do("GET", "/auth/me", nil, withCookie(c)); w.Code != http.StatusUnauthorized {
		t.Fatalf("session survived logout: %d", w.Code)
	}
}

func TestLogout_NeedsASessionAndAnOrigin(t *testing.T) {
	e := newEnv(t, nil, nil)
	e.seedUser("v@example.com", store.RoleViewer)
	c := e.loginAs("v@example.com")
	if w := e.do("POST", "/auth/logout", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("logout without a session: %d", w.Code)
	}
	if w := e.do("POST", "/auth/logout", nil, withCookie(c), withOrigin("https://evil.example")); w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin logout: %d", w.Code)
	}
	if w := e.do("GET", "/auth/me", nil, withCookie(c)); w.Code != http.StatusOK {
		t.Fatal("a refused logout must leave the session alive")
	}
}

func TestMe_ReturnsABareUser(t *testing.T) {
	e := newEnv(t, nil, nil)
	admin := decode[authResponse](t, e.firstAdmin("admin@example.com")).User
	c := e.loginAs("admin@example.com")
	w := e.do("GET", "/auth/me", nil, withCookie(c))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if got := strings.Join(keysOf(t, w.Body.Bytes()), ","); got != "email,id,name,role" {
		t.Fatalf("me keys = %s, want a bare {id,email,name,role}", got)
	}
	if got := decode[userJSON](t, w); got != admin {
		t.Fatalf("me = %+v, want %+v", got, admin)
	}
}

func TestMe_RequiresASession(t *testing.T) {
	e := newEnv(t, nil, nil)
	w := e.do("GET", "/auth/me", nil)
	if w.Code != http.StatusUnauthorized || errorCode(t, w) != "unauthenticated" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// Login and signup are unauthenticated, so their only CSRF defence is the
// Origin check: a login CSRF would sign the victim into the attacker's account.
func TestLoginAndSignup_RejectCrossSiteRequests(t *testing.T) {
	e := newEnv(t, func(c *api.Config) { c.AllowSignup = true }, nil)
	e.firstAdmin("admin@example.com")
	login := map[string]string{"email": "admin@example.com", "password": testPassword}
	signup := map[string]string{"email": "new@example.com", "password": testPassword, "name": "New"}
	for _, path := range []string{"/auth/login", "/auth/signup"} {
		body := login
		if path == "/auth/signup" {
			body = signup
		}
		for name, opt := range map[string]reqOpt{
			"no origin":    withOrigin(""),
			"wrong origin": withOrigin("https://evil.example"),
			"null origin":  withOrigin("null"),
		} {
			w := e.do("POST", path, body, opt)
			if w.Code != http.StatusForbidden || errorCode(t, w) != "csrf_rejected" {
				t.Errorf("%s %s: %d %s", path, name, w.Code, w.Body)
			}
			if len(w.Result().Cookies()) != 0 {
				t.Errorf("%s %s: cookie set on a rejected request", path, name)
			}
		}
		w := e.do("POST", path, body, withHeader("Content-Type", "text/plain"))
		if w.Code != http.StatusUnsupportedMediaType {
			t.Errorf("%s with text/plain: %d", path, w.Code)
		}
	}
	if n, _ := e.st.CountUsers(context.Background()); n != 1 {
		t.Fatalf("%d users: a rejected signup got through", n)
	}
}

func TestRequestBodies_AreStrictAndBounded(t *testing.T) {
	e := newEnv(t, nil, nil)
	cases := []struct {
		name string
		body any
		code int
		err  string
	}{
		{"unknown field", `{"email":"a@example.com","password":"x","extra":1}`, 400, "bad_request"},
		{"not json", `not json`, 400, "bad_request"},
		{"array", `[]`, 400, "bad_request"},
		{"trailing data", `{"email":"a@example.com","password":"x"} {}`, 400, "bad_request"},
		{"wrong type", `{"email":1,"password":"x"}`, 400, "bad_request"},
		{"empty body", ``, 400, "bad_request"},
		{"over 64 KiB", `{"email":"` + strings.Repeat("a", 70<<10) + `","password":"x"}`, 413, "payload_too_large"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var body any = tc.body
			if tc.body == "" {
				body = nil
			}
			w := e.do("POST", "/auth/login", body)
			if w.Code != tc.code || errorCode(t, w) != tc.err {
				t.Fatalf("status %d: %s, want %d %s", w.Code, truncate(w.Body.String()), tc.code, tc.err)
			}
		})
	}
}

func truncate(s string) string {
	if len(s) > 200 {
		return s[:200] + "..."
	}
	return s
}

func TestRateLimit_LoginByIP(t *testing.T) {
	e := newEnv(t, nil, nil)
	body := map[string]string{"email": "ghost@example.com", "password": testPassword}
	var limited *httptest.ResponseRecorder
	attempts := 0
	for attempts < 200 && limited == nil {
		attempts++
		// A fresh email each time: only the IP limit can trigger.
		w := e.do("POST", "/auth/login", map[string]string{"email": fmt.Sprintf("u%d@example.com", attempts), "password": body["password"]})
		if w.Code == http.StatusTooManyRequests {
			limited = w
		} else if w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d %s", attempts, w.Code, w.Body)
		}
	}
	if limited == nil {
		t.Fatal("200 logins from one address were never limited")
	}
	if attempts < 5 {
		t.Fatalf("limited after only %d attempts: a typo or two must not lock people out", attempts)
	}
	assertRetryAfter(t, limited)
	if errorCode(t, limited) != "rate_limited" {
		t.Errorf("code = %s", limited.Body)
	}
	// Another address is unaffected.
	w := e.do("POST", "/auth/login", body, withRemote("198.51.100.99:1"))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("a different IP was limited too: %d", w.Code)
	}
	// And the window slides: later, the first address may try again.
	e.clock.Advance(time.Hour)
	if w := e.do("POST", "/auth/login", body); w.Code != http.StatusUnauthorized {
		t.Fatalf("still limited an hour later: %d", w.Code)
	}
}

func TestRateLimit_LoginByEmailAcrossAddresses(t *testing.T) {
	e := newEnv(t, nil, nil)
	e.seedUser("victim@example.com", store.RoleViewer)
	var limited *httptest.ResponseRecorder
	for i := range 100 {
		// A new address per attempt, and the email in a different case each time.
		email := "victim@example.com"
		if i%2 == 0 {
			email = "VICTIM@Example.com"
		}
		w := e.do("POST", "/auth/login", map[string]string{"email": email, "password": "guess number " + fmt.Sprint(i)},
			withRemote(fmt.Sprintf("198.51.100.%d:1", 100+i)))
		if w.Code == http.StatusTooManyRequests {
			limited = w
			break
		}
	}
	if limited == nil {
		t.Fatal("password guessing against one account from many addresses was never limited")
	}
	assertRetryAfter(t, limited)
	// Even the right password is refused while limited.
	w := e.do("POST", "/auth/login", map[string]string{"email": "victim@example.com", "password": testPassword}, withRemote("198.51.100.250:1"))
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("right password during lockout: %d", w.Code)
	}
}

func TestRateLimit_SignupByIP(t *testing.T) {
	e := newEnv(t, nil, nil)
	var limited *httptest.ResponseRecorder
	for i := range 100 {
		w := e.do("POST", "/auth/signup", map[string]string{"email": fmt.Sprintf("u%d@example.com", i), "password": "short", "name": "A"})
		if w.Code == http.StatusTooManyRequests {
			limited = w
			break
		}
	}
	if limited == nil {
		t.Fatal("signup spam from one address was never limited")
	}
	assertRetryAfter(t, limited)
}

func assertRetryAfter(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("status %d, want 429", w.Code)
	}
	var secs int
	if _, err := fmt.Sscanf(w.Header().Get("Retry-After"), "%d", &secs); err != nil || secs < 1 {
		t.Fatalf("Retry-After = %q, want whole seconds >= 1", w.Header().Get("Retry-After"))
	}
}

// Behind the Next proxy the TCP peer is private and X-Forwarded-For carries
// the real client appended on the right. Rotating the client-controlled
// leftmost entries must not dodge the limiter.
func TestRateLimit_ForgedForwardedForDoesNotDodgeTheLimit(t *testing.T) {
	e := newEnv(t, nil, nil)
	limited := false
	for i := range 200 {
		w := e.do("POST", "/auth/login", map[string]string{"email": fmt.Sprintf("u%d@example.com", i), "password": testPassword},
			withRemote("10.0.0.7:5555"),
			withHeader("X-Forwarded-For", fmt.Sprintf("1.1.%d.%d, 203.0.113.50", i/250, i%250)))
		if w.Code == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("rotating the leftmost X-Forwarded-For entry evaded the limiter")
	}
	// A different real client (rightmost) behind the same proxy is unaffected.
	w := e.do("POST", "/auth/login", map[string]string{"email": "z@example.com", "password": testPassword},
		withRemote("10.0.0.7:5555"), withHeader("X-Forwarded-For", "1.1.1.1, 203.0.113.51"))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("a different client behind the proxy was limited: %d", w.Code)
	}
}

// No response, success or failure, may contain a password hash, the raw
// password, or the session token (which belongs in the cookie alone).
func TestResponses_NeverLeakHashesOrTokens(t *testing.T) {
	e := newEnv(t, func(c *api.Config) { c.AllowSignup = true }, nil)
	var bodies []string
	capture := func(w *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		bodies = append(bodies, w.Body.String())
		for k, vs := range w.Header() {
			if k == "Set-Cookie" {
				continue
			}
			bodies = append(bodies, strings.Join(vs, " "))
		}
		return w
	}

	first := capture(e.firstAdmin("admin@example.com"))
	c := sessionCookie(t, first)
	capture(e.do("POST", "/auth/signup", map[string]string{"email": "admin@example.com", "password": testPassword, "name": "Dup"}))
	capture(e.do("POST", "/auth/signup", map[string]string{"email": "v@example.com", "password": testPassword, "name": "V"}, withRemote("198.51.100.20:1")))
	capture(e.do("POST", "/auth/login", map[string]string{"email": "admin@example.com", "password": testPassword}))
	capture(e.do("POST", "/auth/login", map[string]string{"email": "admin@example.com", "password": "wrong password!"}))
	capture(e.do("GET", "/auth/me", nil, withCookie(c)))
	capture(e.do("GET", "/auth/me", nil))
	capture(e.do("GET", "/auth/providers", nil))
	capture(e.do("POST", "/auth/logout", nil, withCookie(c)))

	var secrets []string
	for _, u := range e.st.Users {
		if u.PasswordHash == "" {
			t.Fatal("test setup: user has no password hash")
		}
		secrets = append(secrets, u.PasswordHash, u.PasswordHash[7:])
	}
	secrets = append(secrets, testPassword, testSetupToken, c.Value)
	for _, body := range bodies {
		lower := strings.ToLower(body)
		if strings.Contains(lower, "password_hash") || strings.Contains(lower, "passwordhash") || strings.Contains(body, "$2a$") {
			t.Errorf("response mentions a password hash: %s", body)
		}
		for _, s := range secrets {
			if strings.Contains(body, s) {
				t.Errorf("response contains a secret (%d chars): %s", len(s), body)
			}
		}
	}
}

func TestResponses_AreNotCacheable(t *testing.T) {
	e := newEnv(t, nil, nil)
	for _, w := range []*httptest.ResponseRecorder{
		e.do("GET", "/auth/providers", nil),
		e.do("GET", "/auth/me", nil),
		e.do("POST", "/auth/login", map[string]string{"email": "a@example.com", "password": "x"}),
	} {
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q on status %d, want no-store", got, w.Code)
		}
		if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("X-Content-Type-Options = %q", got)
		}
	}
}

// faultyStore fails CountUsers so we can see what a client learns from an
// internal error: nothing.
type faultyStore struct {
	*store.MemoryStore
}

func (f faultyStore) CountUsers(context.Context) (int, error) {
	return 0, fmt.Errorf("pq: connection to 10.1.2.3:5432 refused (password=hunter2)")
}

func TestInternalErrorsDoNotLeakDetails(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	e := newEnvOn(t, faultyStore{store.NewMemoryStore()}, nil, nil)
	w := e.do("GET", "/auth/providers", nil)
	if w.Code != http.StatusInternalServerError || errorCode(t, w) != "internal" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if strings.Contains(w.Body.String(), "hunter2") || strings.Contains(w.Body.String(), "10.1.2.3") {
		t.Fatalf("internal error detail reached the client: %s", w.Body)
	}
	// The detail is for the operator: it must be in the server log.
	if !strings.Contains(logs.String(), "providers: count users") {
		t.Errorf("failure was not logged: %q", logs.String())
	}
}

// Response time must not say whether an email has an account: unknown,
// disabled and OAuth-only accounts all pay for a bcrypt compare, like a wrong
// password does. Cost 10 makes bcrypt dominate every other cost by orders of
// magnitude, so a skipped compare shows up even on a noisy machine.
func TestLogin_FailurePathsCostAsMuchAsAWrongPassword(t *testing.T) {
	st := store.NewMemoryStore()
	hasher := auth.NewHasher(10)
	srv := api.New(api.Config{AllowedOrigins: []string{testOrigin}, CookieSecure: true}, api.Deps{Store: st, Hasher: hasher})
	hash, err := hasher.Hash(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := st.CreateUser(ctx, "real@example.com", hash, "Real", store.RoleViewer); err != nil {
		t.Fatal(err)
	}
	off, _ := st.CreateUser(ctx, "disabled@example.com", hash, "Off", store.RoleViewer)
	now := time.Now()
	du := st.Users[off.ID]
	du.DisabledAt = &now
	st.Users[off.ID] = du
	if _, err := st.CreateUser(ctx, "oauth@example.com", "", "OAuth", store.RoleViewer); err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	attempt := func(email string) time.Duration {
		best := time.Duration(1<<63 - 1)
		for i := range 3 {
			w := httptest.NewRecorder()
			// A new address per attempt keeps the rate limiter out of the timing.
			r := newRequest("POST", "/auth/login", map[string]string{"email": email, "password": "not the password"},
				withRemote(fmt.Sprintf("198.51.100.%d:1", 10+i)))
			start := time.Now()
			h.ServeHTTP(w, r)
			if d := time.Since(start); d < best {
				best = d
			}
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("%s: status %d", email, w.Code)
			}
		}
		return best
	}
	reference := attempt("real@example.com")
	for _, email := range []string{"ghost@example.com", "disabled@example.com", "oauth@example.com"} {
		if got := attempt(email); got < reference/3 {
			t.Errorf("%s fails in %v but a wrong password takes %v: timing reveals the account state", email, got, reference)
		}
	}
}

func TestSessionsExpire(t *testing.T) {
	e := newEnv(t, nil, nil)
	e.seedUser("v@example.com", store.RoleViewer)
	c := e.loginAs("v@example.com")
	e.clock.Advance(13 * time.Hour)
	if w := e.do("GET", "/auth/me", nil, withCookie(c)); w.Code != http.StatusUnauthorized {
		t.Fatalf("a session idle for 13h still works: %d", w.Code)
	}
}

// pgTextStore behaves like Postgres for text parameters: NUL and invalid
// UTF-8 are errors (SQLSTATE 22021), not "no such user".
type pgTextStore struct{ store.Full }

func (p pgTextStore) UserByEmail(ctx context.Context, email string) (store.User, error) {
	if strings.ContainsRune(email, 0) || !utf8.ValidString(email) {
		return store.User{}, errors.New("ERROR: invalid byte sequence for encoding UTF8: 0x00 (SQLSTATE 22021)")
	}
	return p.Full.UserByEmail(ctx, email)
}

// An email Postgres cannot even compare must take the dummy-compare path and
// answer the same generic 401 as any unknown email, not a 500 that tells the
// client which inputs reach the database.
func TestLogin_UnstorableEmailsGetTheGeneric401(t *testing.T) {
	mem := store.NewMemoryStore()
	e := newEnvOn(t, pgTextStore{mem}, nil, nil)
	e.st = mem
	e.seedUser("real@example.com", store.RoleViewer)

	ref := e.do("POST", "/auth/login", map[string]string{"email": "ghost@example.com", "password": testPassword}, withRemote("198.51.100.99:1"))
	for i, email := range []string{
		"real@example.com\u0000", "re\u0000al@example.com", "\u0000", "real@exam\x1fple.com",
		"real@\nexample.com", "real@exam\x7fple.com", "real@exam\xffple.com", "real@exam\u0085ple.com",
	} {
		body, err := json.Marshal(map[string]string{"email": email, "password": testPassword})
		if err != nil {
			t.Fatal(err)
		}
		w := e.do("POST", "/auth/login", body, withRemote(fmt.Sprintf("198.51.100.%d:1", 100+i)))
		if w.Code != http.StatusUnauthorized || errorCode(t, w) != "invalid_credentials" {
			t.Errorf("%q: %d %s, want the generic 401", email, w.Code, w.Body)
			continue
		}
		if !bytes.Equal(w.Body.Bytes(), ref.Body.Bytes()) {
			t.Errorf("%q: body %s differs from an unknown email's %s", email, w.Body, ref.Body)
		}
	}
	// Invalid UTF-8 cannot travel in a JSON string through json.Marshal
	// (it is replaced), so send the raw bytes too.
	raw := []byte("{\"email\":\"real@exam\xffple.com\",\"password\":\"" + testPassword + "\"}")
	w := e.do("POST", "/auth/login", raw, withRemote("198.51.100.200:1"))
	if w.Code != http.StatusUnauthorized || errorCode(t, w) != "invalid_credentials" {
		t.Errorf("raw invalid UTF-8: %d %s", w.Code, w.Body)
	}
}
