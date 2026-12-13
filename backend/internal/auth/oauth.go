package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/endpoints"
)

// OAuth sign-in with GitHub and Google (authorization code flow with PKCE).
// This file is the provider-facing half: it builds the authorize URL, trades
// the code for a token, and reads back a verified identity. The HTTP handlers
// and the account decisions (who may sign in, who may be created) live in
// package api.

const (
	ProviderGitHub = "github"
	ProviderGoogle = "google"
)

// ErrOAuthUnverifiedEmail means the provider gave no email we can trust: none
// at all, or one the provider has not verified. Trusting an unverified address
// would let anyone claim an email they do not own.
var ErrOAuthUnverifiedEmail = errors.New("auth: oauth provider returned no verified email")

// errOAuthProvider carries a category only. Provider error bodies and tokens
// never go in an error: callers log these.
type errOAuthProvider struct{ step string }

func (e errOAuthProvider) Error() string { return "auth: oauth " + e.step + " failed" }

// OAuthProfile is the identity a provider vouches for. Email is verified (see
// ErrOAuthUnverifiedEmail) but not normalised; Subject is the provider's
// stable id for the person, the only thing an account is ever linked by.
type OAuthProfile struct{ Subject, Email, Name string }

// OAuthURLs overrides a provider's endpoints so tests can point at a fake
// server. A zero field means the provider's real URL. Emails is GitHub only.
type OAuthURLs struct{ Auth, Token, Profile, Emails string }

// maxProfileBytes bounds what we read from a provider: a profile is a few
// hundred bytes, and the body comes from a remote host.
const maxProfileBytes = 1 << 20

// outboundTimeout bounds each call to a provider so a stalled one cannot pin
// a request forever.
const outboundTimeout = 10 * time.Second

type OAuthProvider struct {
	name                 string
	cfg                  oauth2.Config
	profileURL, emailURL string
	client               *http.Client
}

// NewOAuthProvider configures one provider. client may be nil (a client with
// a timeout is used); tests pass the fake server's client.
func NewOAuthProvider(name, clientID, clientSecret, redirectURL string, urls OAuthURLs, client *http.Client) (*OAuthProvider, error) {
	p := &OAuthProvider{name: name, client: client}
	p.cfg = oauth2.Config{ClientID: clientID, ClientSecret: clientSecret, RedirectURL: redirectURL}
	switch name {
	case ProviderGitHub:
		p.cfg.Endpoint = endpoints.GitHub
		p.cfg.Scopes = []string{"read:user", "user:email"}
		p.profileURL, p.emailURL = "https://api.github.com/user", "https://api.github.com/user/emails"
	case ProviderGoogle:
		p.cfg.Endpoint = endpoints.Google
		p.cfg.Scopes = []string{"openid", "email", "profile"}
		p.profileURL = "https://openidconnect.googleapis.com/v1/userinfo"
	default:
		return nil, fmt.Errorf("auth: unknown oauth provider %q", name)
	}
	if urls.Auth != "" {
		p.cfg.Endpoint.AuthURL = urls.Auth
	}
	if urls.Token != "" {
		p.cfg.Endpoint.TokenURL = urls.Token
	}
	if urls.Profile != "" {
		p.profileURL = urls.Profile
	}
	if urls.Emails != "" {
		p.emailURL = urls.Emails
	}
	if p.client == nil {
		p.client = &http.Client{Timeout: outboundTimeout}
	}
	return p, nil
}

// AuthCodeURL is where to send the browser. The PKCE challenge is S256 of
// verifier; the verifier itself stays in the flow cookie.
func (p *OAuthProvider) AuthCodeURL(state, verifier string) string {
	return p.cfg.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier))
}

// Profile completes the flow: it trades code (with the PKCE verifier) for an
// access token and reads the signed-in person's identity with it. The token
// is used for these requests only and never stored.
func (p *OAuthProvider) Profile(ctx context.Context, code, verifier string) (OAuthProfile, error) {
	ctx, cancel := context.WithTimeout(ctx, outboundTimeout)
	defer cancel()
	tok, err := p.cfg.Exchange(context.WithValue(ctx, oauth2.HTTPClient, p.client), code, oauth2.VerifierOption(verifier))
	if err != nil || tok.AccessToken == "" {
		// err can quote the provider's response body; drop it.
		return OAuthProfile{}, errOAuthProvider{"token exchange"}
	}
	if p.name == ProviderGitHub {
		return p.githubProfile(ctx, tok.AccessToken)
	}
	return p.googleProfile(ctx, tok.AccessToken)
}

func (p *OAuthProvider) githubProfile(ctx context.Context, token string) (OAuthProfile, error) {
	var user struct {
		ID    int64   `json:"id"`
		Login string  `json:"login"`
		Name  *string `json:"name"`
	}
	if err := p.getJSON(ctx, p.profileURL, token, &user); err != nil || user.ID <= 0 {
		return OAuthProfile{}, errOAuthProvider{"profile"}
	}
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := p.getJSON(ctx, p.emailURL, token, &emails); err != nil {
		return OAuthProfile{}, errOAuthProvider{"emails"}
	}
	prof := OAuthProfile{Subject: strconv.FormatInt(user.ID, 10), Name: user.Login}
	if user.Name != nil && strings.TrimSpace(*user.Name) != "" {
		prof.Name = *user.Name
	}
	// Only the primary address, and only when GitHub has verified it: a
	// verified secondary address says nothing about which one the person
	// uses here.
	for _, e := range emails {
		if e.Primary && e.Verified && strings.TrimSpace(e.Email) != "" {
			prof.Email = e.Email
			return prof, nil
		}
	}
	return OAuthProfile{}, ErrOAuthUnverifiedEmail
}

func (p *OAuthProvider) googleProfile(ctx context.Context, token string) (OAuthProfile, error) {
	var info struct {
		Sub           string `json:"sub"`
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
		Name          string `json:"name"`
	}
	if err := p.getJSON(ctx, p.profileURL, token, &info); err != nil || info.Sub == "" {
		return OAuthProfile{}, errOAuthProvider{"profile"}
	}
	if !info.EmailVerified || strings.TrimSpace(info.Email) == "" {
		return OAuthProfile{}, ErrOAuthUnverifiedEmail
	}
	return OAuthProfile{Subject: info.Sub, Email: info.Email, Name: info.Name}, nil
}

// getJSON GETs target with the bearer token and decodes at most
// maxProfileBytes of a 200 response into dst.
func (p *OAuthProvider) getJSON(ctx context.Context, target, token string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	// GitHub rejects API requests without a User-Agent.
	req.Header.Set("User-Agent", "sage-backend")
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxProfileBytes+1))
	if err != nil {
		return err
	}
	if len(body) > maxProfileBytes {
		return errors.New("response too large")
	}
	return json.Unmarshal(body, dst)
}

// ---- flow state: the sage_oauth cookie ----

const (
	oauthCookieName = "sage_oauth"
	// Scoped to the OAuth routes only, so it is not sent with other requests.
	oauthCookiePath = "/api/auth/oauth"
	oauthFlowTTL    = 10 * time.Minute
	// A real cookie is about 250 bytes; this is generous and bounds parsing.
	maxOAuthCookieBytes = 2048
	maxNextRunes        = 512
)

// OAuthFlow is what the browser must bring back to the callback: the random
// state it must echo, the PKCE verifier only this browser knows, and where to
// go afterwards.
type OAuthFlow struct {
	Provider string `json:"p"`
	State    string `json:"s"`
	Verifier string `json:"v"`
	Next     string `json:"n,omitempty"`
}

// NewOAuthFlow makes a fresh state (32 random bytes) and PKCE verifier. next
// is sanitised here, so an unsafe value never reaches the cookie.
func NewOAuthFlow(provider, next string) (OAuthFlow, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return OAuthFlow{}, fmt.Errorf("oauth state: %w", err)
	}
	return OAuthFlow{
		Provider: provider,
		State:    base64.RawURLEncoding.EncodeToString(raw),
		Verifier: oauth2.GenerateVerifier(),
		Next:     SafeNext(next),
	}, nil
}

// SetOAuthCookie stores the flow for ten minutes. SameSite=Lax is the
// strictest value that still lets the provider's redirect back (a cross-site
// top-level GET) carry the cookie. The cookie is not signed: an attacker who
// could set it could equally start a flow of their own, and the PKCE verifier
// is what binds a code to the browser that started the flow.
func SetOAuthCookie(w http.ResponseWriter, f OAuthFlow, secure bool) {
	raw, _ := json.Marshal(f)
	http.SetCookie(w, &http.Cookie{
		Name:     oauthCookieName,
		Value:    base64.RawURLEncoding.EncodeToString(raw),
		Path:     oauthCookiePath,
		MaxAge:   int(oauthFlowTTL.Seconds()),
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearOAuthCookie deletes the flow cookie. It is sent on every callback, so
// a state can be used once per browser.
func ClearOAuthCookie(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     oauthCookieName,
		Value:    "",
		Path:     oauthCookiePath,
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
}

var errOAuthCookie = errors.New("auth: missing or malformed oauth flow cookie")

// OAuthFlowFromRequest reads the flow cookie. Next is sanitised again: the
// cookie is client-held, so nothing in it is trusted.
func OAuthFlowFromRequest(r *http.Request) (OAuthFlow, error) {
	c, err := r.Cookie(oauthCookieName)
	if err != nil || c.Value == "" || len(c.Value) > maxOAuthCookieBytes {
		return OAuthFlow{}, errOAuthCookie
	}
	raw, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil {
		return OAuthFlow{}, errOAuthCookie
	}
	var f OAuthFlow
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil || f.Provider == "" || f.State == "" || f.Verifier == "" {
		return OAuthFlow{}, errOAuthCookie
	}
	f.Next = SafeNext(f.Next)
	return f, nil
}

// SafeNext returns raw if it is a path inside this app and "" otherwise. The
// rules match the frontend's safeNext (lib/safe-next.ts): a single leading
// slash, no "//", no backslash, no "://", no control characters, at most 512
// characters. Anything else is dropped rather than repaired, so the sign-in
// redirect cannot become an open redirect.
func SafeNext(raw string) string {
	if raw == "" || utf8.RuneCountInString(raw) > maxNextRunes || !utf8.ValidString(raw) {
		return ""
	}
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return ""
	}
	if strings.Contains(raw, `\`) || strings.Contains(raw, "://") {
		return ""
	}
	for _, r := range raw {
		// Browsers drop tabs and line breaks inside a URL, so "/<tab>/evil.com"
		// would become "//evil.com".
		if unicode.IsControl(r) {
			return ""
		}
	}
	if u, err := url.Parse(raw); err != nil || u.Scheme != "" || u.Host != "" {
		return ""
	}
	return raw
}
