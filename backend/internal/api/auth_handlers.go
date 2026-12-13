package api

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"math"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"sre-platform/backend/internal/auth"
	"sre-platform/backend/internal/store"
)

const (
	maxEmailLen = 254 // RFC 5321 path limit
	maxNameLen  = 100 // characters
)

// userDTO is the wire shape of a user (contract.md). It is the only way a
// user reaches a response: store.User also carries the password hash.
type userDTO struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
	Role  string `json:"role"`
}

func newUserDTO(u store.User) userDTO {
	return userDTO{ID: u.ID, Email: u.Email, Name: u.DisplayName, Role: u.Role}
}

type providersDTO struct {
	Password   bool `json:"password"`
	GitHub     bool `json:"github"`
	Google     bool `json:"google"`
	SignupOpen bool `json:"signup_open"`
	NeedsSetup bool `json:"needs_setup"`
}

type signupRequest struct {
	Email      string `json:"email"`
	Password   string `json:"password"`
	Name       string `json:"name"`
	SetupToken string `json:"setup_token"`
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// registerPublicAuth wires the routes that work without a session. Login and
// signup still get the CSRF origin check: without a session to protect they
// are still exposed to login CSRF (signing a victim into the attacker's
// account), which the Protected group's CSRF check would not cover.
func (s *Server) registerPublicAuth(r chi.Router) {
	r.Get("/auth/providers", s.handleProviders)
	r.With(s.csrf).Post("/auth/signup", s.handleSignup)
	r.With(s.csrf).Post("/auth/login", s.handleLogin)
	// OAuth is two top-level browser navigations, so there is no Origin to
	// check; the state cookie and PKCE verifier are what bind the callback to
	// the browser that started it.
	r.Get("/auth/oauth/{provider}/start", s.handleOAuthStart)
	r.Get("/auth/oauth/{provider}/callback", s.handleOAuthCallback)
}

func (s *Server) registerProtectedAuth(r chi.Router) {
	r.Post("/auth/logout", s.handleLogout)
	r.Get("/auth/me", s.handleMe)
}

func (s *Server) handleProviders(w http.ResponseWriter, r *http.Request) {
	n, err := s.store.CountUsers(r.Context())
	if err != nil {
		InternalError(w, "providers: count users", err)
		return
	}
	WriteJSON(w, http.StatusOK, providersDTO{
		Password:   true,
		GitHub:     s.oauth[auth.ProviderGitHub] != nil,
		Google:     s.oauth[auth.ProviderGoogle] != nil,
		SignupOpen: s.cfg.AllowSignup,
		NeedsSetup: n == 0,
	})
}

func (s *Server) handleSignup(w http.ResponseWriter, r *http.Request) {
	if !s.allow(w, s.signupIP, "ip:"+s.clientIP(r)) {
		return
	}
	var req signupRequest
	if !DecodeJSON(w, r, &req) {
		return
	}
	email := normalizeEmail(req.Email)
	if !s.allow(w, s.signupEmail, "email:"+limiterKey(email)) {
		return
	}

	// Decide who may sign up before looking at anything else about the
	// request, and before the expensive password hash.
	n, err := s.store.CountUsers(r.Context())
	if err != nil {
		InternalError(w, "signup: count users", err)
		return
	}
	firstUser := n == 0
	switch {
	case firstUser:
		if !s.checkSetupToken(w, req.SetupToken) {
			return
		}
	case !s.cfg.AllowSignup:
		WriteError(w, http.StatusForbidden, "signup_closed", "Sign-up is closed. Ask an admin to create your account.")
		return
	}

	if !validEmail(email) {
		WriteError(w, http.StatusBadRequest, "invalid_email", "Enter a valid email address, such as name@example.com.")
		return
	}
	name, ok := cleanName(req.Name)
	if !ok {
		WriteError(w, http.StatusBadRequest, "invalid_name", "Enter your name, up to 100 characters.")
		return
	}
	if err := auth.ValidatePassword(req.Password); err != nil {
		WriteError(w, http.StatusBadRequest, "weak_password", err.Error())
		return
	}

	hash, err := s.hasher.Hash(req.Password)
	if err != nil {
		InternalError(w, "signup: hash password", err)
		return
	}
	var user store.User
	if firstUser {
		user, err = s.store.CreateFirstAdmin(r.Context(), email, hash, name)
	} else {
		user, err = s.store.CreateUser(r.Context(), email, hash, name, store.RoleViewer)
	}
	switch {
	case errors.Is(err, store.ErrSetupClosed):
		// Lost the race: another request created the first admin between our
		// count and our insert.
		WriteError(w, http.StatusForbidden, "setup_closed", "Setup is already complete. Sign in, or ask an admin to create your account.")
		return
	case errors.Is(err, store.ErrEmailTaken):
		WriteError(w, http.StatusConflict, "account_exists", "Could not create the account. If you already have one, sign in instead.")
		return
	case err != nil:
		InternalError(w, "signup: create user", err)
		return
	}

	if err := s.sessions.Login(r.Context(), w, r, user.ID); err != nil {
		InternalError(w, "signup: start session", err)
		return
	}
	WriteJSON(w, http.StatusCreated, struct {
		User userDTO `json:"user"`
	}{newUserDTO(user)})
}

// checkSetupToken guards the first-admin signup. It writes the refusal and
// returns false unless the server has a SETUP_TOKEN and the request carries
// it. With none configured nobody passes, not even an empty token.
func (s *Server) checkSetupToken(w http.ResponseWriter, given string) bool {
	switch {
	case s.cfg.SetupToken == "":
		WriteError(w, http.StatusForbidden, "setup_token_required", "This server has no setup token, so the first admin cannot be created. Set SETUP_TOKEN on the backend and restart it.")
	case given == "":
		WriteError(w, http.StatusForbidden, "setup_token_required", "Enter the setup token from your server configuration to create the first admin.")
	case !constantTimeEqual(given, s.cfg.SetupToken):
		WriteError(w, http.StatusForbidden, "setup_token_required", "That setup token does not match the one configured on the server.")
	default:
		return true
	}
	return false
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.allow(w, s.loginIP, "ip:"+s.clientIP(r)) {
		return
	}
	var req loginRequest
	if !DecodeJSON(w, r, &req) {
		return
	}
	email := normalizeEmail(req.Email)
	if !s.allow(w, s.loginEmail, "email:"+limiterKey(email)) {
		return
	}

	user, found, err := s.authenticate(r, email, req.Password)
	if err != nil {
		InternalError(w, "login: look up user", err)
		return
	}
	if !found {
		WriteError(w, http.StatusUnauthorized, "invalid_credentials", "The email or password is wrong.")
		return
	}
	if err := s.sessions.Login(r.Context(), w, r, user.ID); err != nil {
		InternalError(w, "login: start session", err)
		return
	}
	WriteJSON(w, http.StatusOK, struct {
		User userDTO `json:"user"`
	}{newUserDTO(user)})
}

// authenticate checks the credentials. Every way to fail (no such user,
// disabled user, OAuth-only user with no password, wrong password) does one
// full bcrypt compare and reports the same "not found", so neither the
// response nor its timing says which accounts exist. The error is non-nil
// only for store failures.
func (s *Server) authenticate(r *http.Request, email, password string) (store.User, bool, error) {
	var u store.User
	var err error
	if len(email) <= maxEmailLen && storableEmail(email) {
		u, err = s.store.UserByEmail(r.Context(), email)
	} else {
		err = store.ErrNotFound
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.hasher.VerifyDummy(password)
		return store.User{}, false, nil
	case err != nil:
		return store.User{}, false, err
	}
	// No valid password is over 72 bytes (sign-up refuses them); bcrypt would
	// ignore the excess, so a longer one is rejected here instead.
	if u.DisabledAt != nil || u.PasswordHash == "" || len(password) > auth.MaxPasswordBytes {
		s.hasher.VerifyDummy(password)
		return store.User{}, false, nil
	}
	if !s.hasher.Verify(u.PasswordHash, password) {
		return store.User{}, false, nil
	}
	return u, true, nil
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if err := s.sessions.Logout(r.Context(), w, r); err != nil {
		InternalError(w, "logout", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	u, ok := auth.UserFrom(r.Context())
	if !ok {
		// RequireSession always sets it; reaching here means a wiring bug.
		WriteError(w, http.StatusUnauthorized, "unauthenticated", "Sign in to continue.")
		return
	}
	WriteJSON(w, http.StatusOK, newUserDTO(u))
}

// allow spends one attempt of key from l. When the budget is gone it answers
// 429 with Retry-After and returns false.
func (s *Server) allow(w http.ResponseWriter, l *auth.Limiter, key string) bool {
	return s.allowWithMessage(w, l, key, "Too many attempts. Wait a few minutes and try again.")
}

// allowWithMessage is allow with a message that fits the endpoint's window.
func (s *Server) allowWithMessage(w http.ResponseWriter, l *auth.Limiter, key, message string) bool {
	if l.Allow(key) {
		return true
	}
	secs := int(math.Ceil(l.RetryAfter(key).Seconds()))
	w.Header().Set("Retry-After", strconv.Itoa(max(secs, 1)))
	WriteError(w, http.StatusTooManyRequests, "rate_limited", message)
	return false
}

// normalizeEmail lower-cases and trims. The store compares emails with
// lower() in Postgres and strings.ToLower in memory, which differ on some
// non-ASCII letters, so every email is normalised here before it reaches it.
func normalizeEmail(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// storableEmail reports whether email can be used as a database parameter: no
// NUL (Postgres raises SQLSTATE 22021, which would surface as a 500 and tell a
// prober which inputs reach the database), no other control character, and
// valid UTF-8. Such an address cannot belong to any account, so login treats
// it as unknown.
func storableEmail(email string) bool {
	if !utf8.ValidString(email) {
		return false
	}
	for _, r := range email {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// limiterKey bounds the length of an attacker-chosen email used as a map key.
func limiterKey(email string) string {
	if len(email) > maxEmailLen {
		return email[:maxEmailLen]
	}
	return email
}

// validEmail accepts a bare address only: net/mail also parses "Name <a@b>",
// comments and address lists, none of which belong in an account email.
func validEmail(email string) bool {
	if email == "" || len(email) > maxEmailLen {
		return false
	}
	a, err := mail.ParseAddress(email)
	return err == nil && a.Name == "" && a.Address == email
}

// cleanName trims a display name and checks its length and characters.
func cleanName(s string) (string, bool) {
	name := strings.TrimSpace(s)
	if name == "" || utf8.RuneCountInString(name) > maxNameLen {
		return "", false
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	return name, true
}

// constantTimeEqual compares secrets without leaking their length or the
// position of the first difference: both sides are hashed to equal length first.
func constantTimeEqual(a, b string) bool {
	ha, hb := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}
