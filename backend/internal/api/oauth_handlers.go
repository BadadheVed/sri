package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"sre-platform/backend/internal/auth"
	"sre-platform/backend/internal/store"
)

// Failure codes the sign-in page understands (?error=<code>). They name what
// happened, never what the provider said.
const (
	oauthDenied          = "oauth_denied"
	oauthState           = "oauth_state"
	oauthUnverifiedEmail = "oauth_unverified_email"
	oauthEmailInUse      = "oauth_email_in_use"
	oauthSignupClosed    = "oauth_signup_closed"
	oauthFailed          = "oauth_failed"
	oauthDisabledUser    = "oauth_disabled_user"
)

const (
	defaultAfterSignIn = "/overview"
	// A real authorization code is well under 1 KiB; the cap keeps a forged
	// callback from sending a huge value on to the provider.
	maxOAuthCodeLen    = 2048
	maxOAuthSubjectLen = 255
)

// newOAuthProviders returns the providers that are fully configured: client
// id and secret both set, and a valid base URL to build the callback from.
// Anything less is off, not half on.
func newOAuthProviders(cfg OAuthConfig, deps Deps) map[string]*auth.OAuthProvider {
	base, baseOK := oauthRedirectBase(cfg.RedirectBase)
	out := map[string]*auth.OAuthProvider{}
	for name, c := range map[string]OAuthProviderConfig{auth.ProviderGitHub: cfg.GitHub, auth.ProviderGoogle: cfg.Google} {
		if c.ClientID == "" && c.ClientSecret == "" {
			continue
		}
		switch {
		case c.ClientID == "" || c.ClientSecret == "":
			slog.Warn("oauth provider disabled: it needs both a client id and a client secret", "provider", name)
			continue
		case !baseOK:
			slog.Warn("oauth provider disabled: OAUTH_REDIRECT_BASE must be an http(s) URL such as http://localhost:3000", "provider", name)
			continue
		}
		p, err := auth.NewOAuthProvider(name, c.ClientID, c.ClientSecret, base+"/api/auth/oauth/"+name+"/callback", deps.OAuthURLs[name], deps.OAuthHTTP)
		if err != nil {
			slog.Warn("oauth provider disabled", "provider", name, "reason", "setup")
			continue
		}
		out[name] = p
	}
	return out
}

// oauthRedirectBase accepts an http(s) URL with a host and nothing that would
// corrupt "<base>/api/auth/oauth/...": no credentials, query or fragment. A
// trailing slash is dropped.
func oauthRedirectBase(raw string) (string, bool) {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" {
		return "", false
	}
	return raw, true
}

// oauthProvider resolves the {provider} path parameter, answering 404 for an
// unknown or unconfigured one so a probe cannot tell the two apart.
func (s *Server) oauthProvider(w http.ResponseWriter, r *http.Request) (*auth.OAuthProvider, bool) {
	p := s.oauth[chi.URLParam(r, "provider")]
	if p == nil {
		WriteError(w, http.StatusNotFound, "not_found", "There is no such endpoint.")
		return nil, false
	}
	return p, true
}

func (s *Server) handleOAuthStart(w http.ResponseWriter, r *http.Request) {
	provider, ok := s.oauthProvider(w, r)
	if !ok {
		return
	}
	if !s.allow(w, s.oauthIP, "ip:"+s.clientIP(r)) {
		return
	}
	name := chi.URLParam(r, "provider")
	flow, err := auth.NewOAuthFlow(name, r.URL.Query().Get("next"))
	if err != nil {
		InternalError(w, "oauth start: new flow", err)
		return
	}
	auth.SetOAuthCookie(w, flow, s.cfg.CookieSecure)
	redirect(w, provider.AuthCodeURL(flow.State, flow.Verifier))
}

func (s *Server) handleOAuthCallback(w http.ResponseWriter, r *http.Request) {
	provider, ok := s.oauthProvider(w, r)
	if !ok {
		return
	}
	name := chi.URLParam(r, "provider")
	// The flow is single use per browser: drop the cookie whatever happens.
	auth.ClearOAuthCookie(w, s.cfg.CookieSecure)
	fail := func(code string) { s.oauthFail(w, name, code) }

	if !s.oauthIP.Allow("ip:" + s.clientIP(r)) {
		fail(oauthFailed)
		return
	}

	q := r.URL.Query()
	flow, err := auth.OAuthFlowFromRequest(r)
	if err != nil || flow.Provider != name || !constantTimeEqual(flow.State, q.Get("state")) {
		fail(oauthState)
		return
	}
	// Cancelled at the provider, or no code at all. The provider's error text
	// is deliberately not carried anywhere.
	code := q.Get("code")
	if q.Get("error") != "" || code == "" {
		fail(oauthDenied)
		return
	}
	if len(code) > maxOAuthCodeLen {
		fail(oauthFailed)
		return
	}

	profile, err := provider.Profile(r.Context(), code, flow.Verifier)
	switch {
	case errors.Is(err, auth.ErrOAuthUnverifiedEmail):
		fail(oauthUnverifiedEmail)
		return
	case err != nil:
		fail(oauthFailed)
		return
	}
	email := normalizeEmail(profile.Email)
	if !validEmail(email) || !storableEmail(email) {
		fail(oauthUnverifiedEmail)
		return
	}
	if !validSubject(profile.Subject) {
		fail(oauthFailed)
		return
	}

	user, failCode := s.oauthAccount(r.Context(), name, profile.Subject, email, profile.Name)
	if failCode != "" {
		fail(failCode)
		return
	}
	// Same session issue as password login: a fresh token, any presented
	// session deleted, identical cookie attributes.
	if err := s.sessions.Login(r.Context(), w, r, user.ID); err != nil {
		slog.Error("oauth sign-in: start session", "provider", name, "error", err)
		fail(oauthFailed)
		return
	}
	slog.Info("oauth sign-in", "provider", name)
	next := flow.Next
	if next == "" {
		next = defaultAfterSignIn
	}
	redirect(w, next)
}

// oauthAccount decides which account a verified provider identity signs in as.
// It returns the user, or the failure code. In order:
//
//  1. The identity is already linked: that account (unless disabled).
//  2. The email belongs to an existing account that is not linked: refuse.
//     Linking by email would let anyone who controls a provider account with
//     that address (a provider may verify addresses loosely) take over the
//     account; linking needs the person to be signed in already.
//  3. Sign-up is open and the system already has users: create a viewer with
//     no password. OAuth never creates an admin, and never the first user, so
//     the setup-token path stays the only way in on an empty system.
//  4. Otherwise: closed.
func (s *Server) oauthAccount(ctx context.Context, provider, subject, email, name string) (store.User, string) {
	user, err := s.store.UserByOAuthIdentity(ctx, provider, subject)
	switch {
	case err == nil:
		if user.DisabledAt != nil {
			return store.User{}, oauthDisabledUser
		}
		return user, ""
	case !errors.Is(err, store.ErrNotFound):
		return store.User{}, s.oauthStoreFailure(provider, "lookup identity")
	}

	if _, err := s.store.UserByEmail(ctx, email); err == nil {
		return store.User{}, oauthEmailInUse
	} else if !errors.Is(err, store.ErrNotFound) {
		return store.User{}, s.oauthStoreFailure(provider, "lookup email")
	}

	n, err := s.store.CountUsers(ctx)
	if err != nil {
		return store.User{}, s.oauthStoreFailure(provider, "count users")
	}
	if !s.cfg.AllowSignup || n == 0 {
		return store.User{}, oauthSignupClosed
	}

	user, err = s.store.CreateUser(ctx, email, "", oauthDisplayName(name, email), store.RoleViewer)
	switch {
	case errors.Is(err, store.ErrEmailTaken):
		// Created by a concurrent request between our check and our insert.
		return store.User{}, oauthEmailInUse
	case err != nil:
		return store.User{}, s.oauthStoreFailure(provider, "create user")
	}
	if err := s.store.LinkOAuthIdentity(ctx, provider, subject, user.ID); err != nil {
		return store.User{}, s.oauthStoreFailure(provider, "link identity")
	}
	return user, ""
}

// oauthStoreFailure logs which step failed (not the error, which can quote
// values such as an email) and returns the generic failure code.
func (s *Server) oauthStoreFailure(provider, step string) string {
	slog.Error("oauth sign-in: store failure", "provider", provider, "step", step)
	return oauthFailed
}

// oauthFail sends the browser back to the sign-in page. The log line carries
// the provider and the category only: no code, token, state or email.
func (s *Server) oauthFail(w http.ResponseWriter, provider, code string) {
	slog.Warn("oauth sign-in refused", "provider", provider, "reason", code)
	redirect(w, "/sign-in?error="+code)
}

// redirect answers 302 with no body. no-referrer keeps the callback URL (which
// carries the authorization code) out of any Referer the next page sends.
func redirect(w http.ResponseWriter, location string) {
	w.Header().Set("Location", location)
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusFound)
}

func validSubject(s string) bool {
	if s == "" || len(s) > maxOAuthSubjectLen || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// oauthDisplayName cleans the provider's name for storage, falling back to the
// part of the email before the @ when there is none worth keeping.
func oauthDisplayName(name, email string) string {
	clean := func(s string) string {
		s = strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, strings.ToValidUTF8(s, "")))
		if utf8.RuneCountInString(s) > maxNameLen {
			s = string([]rune(s)[:maxNameLen])
		}
		return strings.TrimSpace(s)
	}
	if n := clean(name); n != "" {
		return n
	}
	local, _, _ := strings.Cut(email, "@")
	if n := clean(local); n != "" {
		return n
	}
	return "User"
}
