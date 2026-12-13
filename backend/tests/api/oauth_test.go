package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"sre-platform/backend/internal/api"
	"sre-platform/backend/internal/auth"
	"sre-platform/backend/internal/store"
)

// Secrets that must never appear in a redirect, a response body or a log line.
const (
	oauthClientSecret = "client-secret-dummy-0000"
	oauthAccessToken  = "access-token-dummy-1111"
	oauthProviderText = "PROVIDER-ERROR-TEXT-2222"
	oauthGoodCode     = "authorization-code-dummy-3333"
)

// fakeIdP stands in for GitHub and Google: token, user, emails and userinfo
// endpoints. It checks the PKCE verifier against the challenge the test saw
// in the authorize redirect, like a real provider would.
type fakeIdP struct {
	t   *testing.T
	srv *httptest.Server

	mu         sync.Mutex
	challenge  string
	tokenFail  bool
	tokenCalls int
	userBody   string
	emailsBody string
	googleBody string
	profile5xx bool
	clientID   string
}

func newFakeIdP(t *testing.T) *fakeIdP {
	f := &fakeIdP{
		t:          t,
		userBody:   `{"id": 4242, "login": "octocat", "name": "Octo Cat"}`,
		emailsBody: `[{"email":"Octo@Example.com","primary":true,"verified":true}]`,
		googleBody: `{"sub":"google-sub-1","email":"Person@Example.com","email_verified":true,"name":"A Person"}`,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		f.tokenCalls++
		id, secret, hasBasic := r.BasicAuth()
		if !hasBasic {
			id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
		}
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		pkceOK := f.challenge != "" && base64.RawURLEncoding.EncodeToString(sum[:]) == f.challenge
		if f.tokenFail || r.PostForm.Get("code") != oauthGoodCode || secret != oauthClientSecret || id == "" || !pkceOK {
			http.Error(w, `{"error":"invalid_grant","error_description":"`+oauthProviderText+`"}`, http.StatusBadRequest)
			return
		}
		f.clientID = id
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"` + oauthAccessToken + `","token_type":"bearer"}`))
	})
	profile := func(body func() string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			defer f.mu.Unlock()
			if r.Header.Get("Authorization") != "Bearer "+oauthAccessToken {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if f.profile5xx {
				http.Error(w, oauthProviderText, http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(body()))
		}
	}
	mux.HandleFunc("/gh/user", profile(func() string { return f.userBody }))
	mux.HandleFunc("/gh/emails", profile(func() string { return f.emailsBody }))
	mux.HandleFunc("/google/userinfo", profile(func() string { return f.googleBody }))
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIdP) set(fn func(*fakeIdP)) { f.mu.Lock(); defer f.mu.Unlock(); fn(f) }

func (f *fakeIdP) urls() map[string]auth.OAuthURLs {
	return map[string]auth.OAuthURLs{
		"github": {Auth: f.srv.URL + "/gh/authorize", Token: f.srv.URL + "/token", Profile: f.srv.URL + "/gh/user", Emails: f.srv.URL + "/gh/emails"},
		"google": {Auth: f.srv.URL + "/google/authorize", Token: f.srv.URL + "/token", Profile: f.srv.URL + "/google/userinfo"},
	}
}

type oauthEnv struct {
	*env
	idp *fakeIdP
}

type oauthOpts struct {
	signup       bool
	insecure     bool
	githubOnly   bool
	mutateConfig func(*api.OAuthConfig)
}

func newOAuthEnv(t *testing.T, o oauthOpts) *oauthEnv {
	t.Helper()
	idp := newFakeIdP(t)
	e := newEnvWith(t, store.NewMemoryStore(), func(c *api.Config) {
		c.AllowSignup = o.signup
		c.CookieSecure = !o.insecure
		c.OAuth = api.OAuthConfig{
			RedirectBase: testOrigin,
			GitHub:       api.OAuthProviderConfig{ClientID: "gh-client-id", ClientSecret: oauthClientSecret},
			Google:       api.OAuthProviderConfig{ClientID: "google-client-id", ClientSecret: oauthClientSecret},
		}
		if o.githubOnly {
			c.OAuth.Google = api.OAuthProviderConfig{}
		}
		if o.mutateConfig != nil {
			o.mutateConfig(&c.OAuth)
		}
	}, func(d *api.Deps) {
		d.OAuthHTTP = idp.srv.Client()
		d.OAuthURLs = idp.urls()
	}, nil)
	return &oauthEnv{env: e, idp: idp}
}

// flow is one browser's trip: the start response and the cookie it set.
type flow struct {
	w      *httptest.ResponseRecorder
	loc    *url.URL
	cookie *http.Cookie
}

func (o *oauthEnv) start(provider, next string) flow {
	o.t.Helper()
	path := "/auth/oauth/" + provider + "/start"
	if next != "" {
		path += "?next=" + url.QueryEscape(next)
	}
	w := o.do("GET", path, nil, withOrigin(""))
	if w.Code != http.StatusFound {
		o.t.Fatalf("start %s = %d: %s", provider, w.Code, w.Body)
	}
	loc, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		o.t.Fatal(err)
	}
	f := flow{w: w, loc: loc}
	for _, c := range w.Result().Cookies() {
		if c.Name == "sage_oauth" {
			f.cookie = c
		}
	}
	if f.cookie == nil {
		o.t.Fatalf("start set no sage_oauth cookie: %v", w.Header())
	}
	o.idp.set(func(i *fakeIdP) { i.challenge = loc.Query().Get("code_challenge") })
	return f
}

func (o *oauthEnv) callback(provider string, q url.Values, opts ...reqOpt) *httptest.ResponseRecorder {
	o.t.Helper()
	return o.do("GET", "/auth/oauth/"+provider+"/callback?"+q.Encode(), nil, append([]reqOpt{withOrigin("")}, opts...)...)
}

// finish completes a started flow with the right state and code.
func (o *oauthEnv) finish(provider string, f flow, opts ...reqOpt) *httptest.ResponseRecorder {
	o.t.Helper()
	return o.callback(provider, url.Values{"code": {oauthGoodCode}, "state": {f.loc.Query().Get("state")}}, append([]reqOpt{withCookie(f.cookie)}, opts...)...)
}

// signIn runs start + callback for a provider.
func (o *oauthEnv) signIn(provider, next string, opts ...reqOpt) *httptest.ResponseRecorder {
	o.t.Helper()
	return o.finish(provider, o.start(provider, next), opts...)
}

func wantRedirect(t *testing.T, w *httptest.ResponseRecorder, loc string) {
	t.Helper()
	if w.Code != http.StatusFound || w.Header().Get("Location") != loc {
		t.Fatalf("got %d Location %q, want 302 %q (body %s)", w.Code, w.Header().Get("Location"), loc, w.Body)
	}
}

// wantOAuthError asserts a failed callback: a 302 to the sign-in page with
// exactly the code, no session cookie, the flow cookie cleared, and nothing
// secret in any header or body.
func wantOAuthError(t *testing.T, w *httptest.ResponseRecorder, code string) {
	t.Helper()
	wantRedirect(t, w, "/sign-in?error="+code)
	for _, c := range w.Result().Cookies() {
		if strings.HasSuffix(c.Name, "sage_session") {
			t.Errorf("failure set a session cookie: %v", c)
		}
	}
	wantNoSecrets(t, w)
}

func wantNoSecrets(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	all := w.Header().Get("Location") + w.Body.String()
	for _, v := range w.Header().Values("Set-Cookie") {
		if strings.HasPrefix(v, "sage_oauth=") || strings.HasPrefix(v, "__Host-sage_session") || strings.HasPrefix(v, "sage_session") {
			continue
		}
		all += v
	}
	for _, secret := range []string{oauthClientSecret, oauthAccessToken, oauthProviderText, oauthGoodCode, "example.com"} {
		if strings.Contains(all, secret) {
			t.Errorf("response leaks %q: Location %q body %q", secret, w.Header().Get("Location"), w.Body)
		}
	}
}

func flowCookieCleared(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == "sage_oauth" {
			if c.MaxAge >= 0 || c.Value != "" || c.Path != "/api/auth/oauth" {
				t.Errorf("flow cookie not cleared properly: %+v", c)
			}
			return
		}
	}
	t.Error("callback did not clear the sage_oauth cookie")
}

func (o *oauthEnv) linkedUser(provider, subject string) (store.User, bool) {
	o.t.Helper()
	u, err := o.st.UserByOAuthIdentity(context.Background(), provider, subject)
	if errors.Is(err, store.ErrNotFound) {
		return store.User{}, false
	}
	if err != nil {
		o.t.Fatal(err)
	}
	return u, true
}

// ---- enablement ----

func TestOAuth_UnconfiguredProvidersAre404AndReportedOff(t *testing.T) {
	e := newEnv(t, nil, nil)
	for _, provider := range []string{"github", "google", "gitlab"} {
		for _, path := range []string{"/start", "/callback?code=x&state=y"} {
			w := e.do("GET", "/auth/oauth/"+provider+path, nil)
			wantError(t, w, http.StatusNotFound, "not_found")
		}
	}
	got := decode[map[string]bool](t, e.do("GET", "/auth/providers", nil))
	if got["github"] || got["google"] {
		t.Fatalf("providers = %v, want both off", got)
	}
}

func TestOAuth_ProviderIsOnOnlyWhenFullyConfigured(t *testing.T) {
	both := api.OAuthProviderConfig{ClientID: "id", ClientSecret: "secret"}
	cases := map[string]struct {
		cfg            api.OAuthConfig
		github, google bool
	}{
		"both configured":  {api.OAuthConfig{RedirectBase: "http://localhost:3000", GitHub: both, Google: both}, true, true},
		"https base":       {api.OAuthConfig{RedirectBase: "https://sage.example.com/", GitHub: both}, true, false},
		"only google":      {api.OAuthConfig{RedirectBase: "http://localhost:3000", Google: both}, false, true},
		"github no secret": {api.OAuthConfig{RedirectBase: "http://localhost:3000", GitHub: api.OAuthProviderConfig{ClientID: "id"}}, false, false},
		"github no id":     {api.OAuthConfig{RedirectBase: "http://localhost:3000", GitHub: api.OAuthProviderConfig{ClientSecret: "s"}}, false, false},
		"no base":          {api.OAuthConfig{GitHub: both, Google: both}, false, false},
		"ftp base":         {api.OAuthConfig{RedirectBase: "ftp://localhost", GitHub: both, Google: both}, false, false},
		"scheme-less base": {api.OAuthConfig{RedirectBase: "localhost:3000", GitHub: both, Google: both}, false, false},
		"junk base":        {api.OAuthConfig{RedirectBase: "not a url", GitHub: both, Google: both}, false, false},
		"javascript base":  {api.OAuthConfig{RedirectBase: "javascript:alert(1)", GitHub: both}, false, false},
		"base with query":  {api.OAuthConfig{RedirectBase: "http://localhost:3000?x=1", GitHub: both}, false, false},
		"base with user":   {api.OAuthConfig{RedirectBase: "http://u:p@localhost:3000", GitHub: both}, false, false},
		"base no host":     {api.OAuthConfig{RedirectBase: "http://", GitHub: both}, false, false},
	}
	for name, tc := range cases {
		e := newEnv(t, func(c *api.Config) { c.OAuth = tc.cfg }, nil)
		got := decode[map[string]bool](t, e.do("GET", "/auth/providers", nil))
		if got["github"] != tc.github || got["google"] != tc.google {
			t.Errorf("%s: providers = github %v google %v, want %v %v", name, got["github"], got["google"], tc.github, tc.google)
		}
		for provider, on := range map[string]bool{"github": tc.github, "google": tc.google} {
			code := e.do("GET", "/auth/oauth/"+provider+"/start", nil).Code
			if on && code != http.StatusFound || !on && code != http.StatusNotFound {
				t.Errorf("%s: %s start = %d, want enabled=%v", name, provider, code, on)
			}
		}
	}
}

func TestOAuth_ProvidersEndpointReportsEnabled(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{githubOnly: true})
	got := decode[map[string]bool](t, o.do("GET", "/auth/providers", nil))
	if !got["github"] || got["google"] {
		t.Fatalf("providers = %v", got)
	}
	wantError(t, o.do("GET", "/auth/oauth/google/start", nil), http.StatusNotFound, "not_found")
}

// ---- start ----

func TestOAuthStart_RedirectsToProviderWithStateAndPKCE(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{})
	for provider, tc := range map[string]struct{ path, clientID, scope string }{
		"github": {"/gh/authorize", "gh-client-id", "read:user user:email"},
		"google": {"/google/authorize", "google-client-id", "openid email profile"},
	} {
		f := o.start(provider, "")
		if f.loc.Host != strings.TrimPrefix(o.idp.srv.URL, "http://") || f.loc.Path != tc.path {
			t.Errorf("%s: redirected to %s", provider, f.loc)
		}
		q := f.loc.Query()
		for k, want := range map[string]string{
			"response_type":         "code",
			"client_id":             tc.clientID,
			"redirect_uri":          testOrigin + "/api/auth/oauth/" + provider + "/callback",
			"code_challenge_method": "S256",
			"scope":                 tc.scope,
		} {
			if q.Get(k) != want {
				t.Errorf("%s: %s = %q, want %q", provider, k, q.Get(k), want)
			}
		}
		if len(q.Get("state")) != 43 || len(q.Get("code_challenge")) != 43 {
			t.Errorf("%s: state %q / challenge %q are not 32-byte values", provider, q.Get("state"), q.Get("code_challenge"))
		}
		if strings.Contains(f.loc.RawQuery, oauthClientSecret) {
			t.Errorf("%s: the client secret is in the authorize URL", provider)
		}
		if cc := f.w.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("Cache-Control = %q", cc)
		}
	}
}

func TestOAuthStart_EveryStartIsFresh(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{})
	a, b := o.start("github", ""), o.start("github", "")
	if a.loc.Query().Get("state") == b.loc.Query().Get("state") ||
		a.loc.Query().Get("code_challenge") == b.loc.Query().Get("code_challenge") ||
		a.cookie.Value == b.cookie.Value {
		t.Fatal("two starts shared a state, challenge or cookie")
	}
}

func TestOAuthStart_FlowCookieAttributes(t *testing.T) {
	for _, secure := range []bool{true, false} {
		o := newOAuthEnv(t, oauthOpts{insecure: !secure})
		c := o.start("github", "/clusters").cookie
		if c.Name != "sage_oauth" || c.Path != "/api/auth/oauth" || c.MaxAge != 600 ||
			!c.HttpOnly || c.Secure != secure || c.SameSite != http.SameSiteLaxMode || c.Domain != "" {
			t.Errorf("secure=%v: cookie = %+v", secure, c)
		}
		if strings.Contains(c.Value, oauthClientSecret) {
			t.Error("the client secret is in the flow cookie")
		}
	}
}

func TestOAuthStart_IsRateLimited(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{})
	var last *httptest.ResponseRecorder
	for i := 0; i < 200; i++ {
		last = o.do("GET", "/auth/oauth/github/start", nil)
		if last.Code == http.StatusTooManyRequests {
			if last.Header().Get("Retry-After") == "" || errorCode(t, last) != "rate_limited" {
				t.Fatalf("429 lacks Retry-After or the error envelope: %v %s", last.Header(), last.Body)
			}
			// Another address is unaffected.
			if w := o.do("GET", "/auth/oauth/github/start", nil, withRemote("198.51.100.99:1")); w.Code != http.StatusFound {
				t.Errorf("other client = %d", w.Code)
			}
			return
		}
		if last.Code != http.StatusFound {
			t.Fatalf("request %d = %d", i, last.Code)
		}
	}
	t.Fatal("200 starts from one address were never limited")
}

func TestOAuthCallback_IsRateLimited(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{})
	for i := 0; i < 200; i++ {
		w := o.callback("github", url.Values{"code": {"x"}, "state": {"y"}})
		if i == 0 {
			wantOAuthError(t, w, "oauth_state")
			continue
		}
		if w.Header().Get("Location") == "/sign-in?error=oauth_failed" {
			wantOAuthError(t, w, "oauth_failed")
			return
		}
	}
	t.Fatal("callbacks were never limited")
}

// ---- next ----

func TestOAuthNext_SanitisedAndFollowedAfterSignIn(t *testing.T) {
	long512 := "/" + strings.Repeat("a", 511)
	cases := map[string]struct{ next, want string }{
		"plain path":                {"/clusters", "/clusters"},
		"path with query":           {"/incidents?state=open", "/incidents?state=open"},
		"512 characters":            {long512, long512},
		"none":                      {"", "/overview"},
		"protocol-relative":         {"//evil.com", "/overview"},
		"protocol-relative path":    {"//evil.com/overview", "/overview"},
		"backslash":                 {`/\evil.com`, "/overview"},
		"absolute":                  {"https://evil.com", "/overview"},
		"embedded scheme":           {"/r?to=https://evil.com", "/overview"},
		"javascript":                {"javascript:alert(1)", "/overview"},
		"no leading slash":          {"overview", "/overview"},
		"newline":                   {"/a\nSet-Cookie: x=1", "/overview"},
		"tab":                       {"/\t/evil.com", "/overview"},
		"513 characters":            {long512 + "a", "/overview"},
		"leading space":             {" /overview", "/overview"},
		"encoded backslash is data": {"/a%5Cb", "/a%5Cb"},
	}
	for name, tc := range cases {
		o := newOAuthEnv(t, oauthOpts{signup: true})
		o.seedUser("existing@example.com", store.RoleAdmin)
		w := o.signIn("github", tc.next)
		if w.Code != http.StatusFound || w.Header().Get("Location") != tc.want {
			t.Errorf("%s: got %d %q, want %q", name, w.Code, w.Header().Get("Location"), tc.want)
		}
	}
}

// The cookie is client-held, so the callback sanitises next again.
func TestOAuthNext_ForgedCookieNextIsDroppedAtCallback(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{signup: true})
	o.seedUser("existing@example.com", store.RoleAdmin)
	f := o.start("github", "/clusters")

	raw, err := base64.RawURLEncoding.DecodeString(f.cookie.Value)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	m["n"] = "//evil.com"
	forged, _ := json.Marshal(m)
	f.cookie = &http.Cookie{Name: "sage_oauth", Value: base64.RawURLEncoding.EncodeToString(forged)}

	wantRedirect(t, o.finish("github", f), "/overview")
}

// ---- callback failures ----

func TestOAuthCallback_StateChecks(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{signup: true})
	o.seedUser("existing@example.com", store.RoleAdmin)
	f := o.start("github", "")
	state := f.loc.Query().Get("state")
	code := url.Values{"code": {oauthGoodCode}}

	withState := func(s string) url.Values { v := url.Values{"code": code["code"]}; v.Set("state", s); return v }
	t.Run("no cookie", func(t *testing.T) {
		wantOAuthError(t, o.callback("github", withState(state)), "oauth_state")
	})
	t.Run("state mismatch", func(t *testing.T) {
		w := o.callback("github", withState("not-the-state"), withCookie(f.cookie))
		wantOAuthError(t, w, "oauth_state")
		flowCookieCleared(t, w)
	})
	t.Run("missing state", func(t *testing.T) {
		wantOAuthError(t, o.callback("github", code, withCookie(f.cookie)), "oauth_state")
	})
	t.Run("state from another flow", func(t *testing.T) {
		other := o.start("github", "")
		wantOAuthError(t, o.callback("github", withState(other.loc.Query().Get("state")), withCookie(f.cookie)), "oauth_state")
	})
	t.Run("garbage cookie", func(t *testing.T) {
		wantOAuthError(t, o.callback("github", withState(state), withCookie(&http.Cookie{Name: "sage_oauth", Value: "garbage"})), "oauth_state")
	})
	t.Run("cookie from the other provider", func(t *testing.T) {
		g := o.start("google", "")
		wantOAuthError(t, o.callback("github", withState(g.loc.Query().Get("state")), withCookie(g.cookie)), "oauth_state")
	})
	if o.idp.tokenCalls != 0 {
		t.Errorf("the token endpoint was called %d times before state was verified", o.idp.tokenCalls)
	}
}

func TestOAuthCallback_ReplayedFlowFindsNoCookie(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{signup: true})
	o.seedUser("existing@example.com", store.RoleAdmin)
	f := o.start("github", "")
	first := o.finish("github", f)
	if first.Code != http.StatusFound || first.Header().Get("Location") != "/overview" {
		t.Fatalf("first use = %d %s", first.Code, first.Header().Get("Location"))
	}
	flowCookieCleared(t, first)
	// The browser applied the deletion, so the replay carries no cookie.
	wantOAuthError(t, o.callback("github", url.Values{"code": {oauthGoodCode}, "state": {f.loc.Query().Get("state")}}), "oauth_state")
}

func TestOAuthCallback_ProviderDeniedOrNoCode(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{signup: true})
	f := o.start("github", "")
	state := f.loc.Query().Get("state")

	// The user pressed Cancel at the provider. The provider's description is
	// not echoed.
	w := o.callback("github", url.Values{"error": {"access_denied"}, "error_description": {oauthProviderText}, "state": {state}}, withCookie(f.cookie))
	wantOAuthError(t, w, "oauth_denied")
	flowCookieCleared(t, w)

	w = o.callback("github", url.Values{"state": {state}}, withCookie(f.cookie))
	wantOAuthError(t, w, "oauth_denied")
	flowCookieCleared(t, w)
}

func TestOAuthCallback_TokenExchangeFailure(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{signup: true})
	o.seedUser("existing@example.com", store.RoleAdmin)

	t.Run("provider rejects the code", func(t *testing.T) {
		f := o.start("github", "")
		w := o.callback("github", url.Values{"code": {"wrong-code"}, "state": {f.loc.Query().Get("state")}}, withCookie(f.cookie))
		wantOAuthError(t, w, "oauth_failed")
		flowCookieCleared(t, w)
	})
	t.Run("wrong PKCE verifier", func(t *testing.T) {
		f := o.start("github", "")
		// A challenge from some other flow: the verifier in the cookie no
		// longer matches it.
		o.idp.set(func(i *fakeIdP) { i.challenge = "A" + i.challenge[1:] })
		wantOAuthError(t, o.finish("github", f), "oauth_failed")
	})
	t.Run("token endpoint down", func(t *testing.T) {
		f := o.start("github", "")
		o.idp.set(func(i *fakeIdP) { i.tokenFail = true })
		defer o.idp.set(func(i *fakeIdP) { i.tokenFail = false })
		wantOAuthError(t, o.finish("github", f), "oauth_failed")
	})
}

func TestOAuthCallback_ProfileFailure(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{signup: true})
	o.seedUser("existing@example.com", store.RoleAdmin)
	f := o.start("github", "")
	o.idp.set(func(i *fakeIdP) { i.profile5xx = true })
	wantOAuthError(t, o.finish("github", f), "oauth_failed")
}

func TestOAuthCallback_UnverifiedOrMissingEmailIsDenied(t *testing.T) {
	cases := map[string]struct {
		provider string
		set      func(*fakeIdP)
	}{
		"google unverified": {"google", func(i *fakeIdP) {
			i.googleBody = `{"sub":"g1","email":"p@example.com","email_verified":false,"name":"P"}`
		}},
		"google no email": {"google", func(i *fakeIdP) { i.googleBody = `{"sub":"g1","email_verified":true}` }},
		"github primary unverified": {"github", func(i *fakeIdP) {
			i.emailsBody = `[{"email":"a@example.com","primary":true,"verified":false},{"email":"b@example.com","primary":false,"verified":true}]`
		}},
		"github no verified primary": {"github", func(i *fakeIdP) { i.emailsBody = `[]` }},
	}
	for name, tc := range cases {
		o := newOAuthEnv(t, oauthOpts{signup: true})
		o.seedUser("existing@example.com", store.RoleAdmin)
		f := o.start(tc.provider, "")
		o.idp.set(tc.set)
		wantOAuthError(t, o.finish(tc.provider, f), "oauth_unverified_email")
		if n, _ := o.st.CountUsers(context.Background()); n != 1 {
			t.Errorf("%s: a user was created (count %d)", name, n)
		}
	}
}

// ---- account decisions ----

func TestOAuthCallback_LinkedIdentitySignsIn(t *testing.T) {
	for provider, subject := range map[string]string{"github": "4242", "google": "google-sub-1"} {
		o := newOAuthEnv(t, oauthOpts{})
		viewer := o.seedUser("someone@example.com", store.RoleViewer)
		if err := o.st.LinkOAuthIdentity(context.Background(), provider, subject, viewer.ID); err != nil {
			t.Fatal(err)
		}
		w := o.signIn(provider, "/clusters")
		wantRedirect(t, w, "/clusters")
		flowCookieCleared(t, w)
		session := sessionCookie(t, w)

		// The email at the provider (Octo@Example.com) is not the account's:
		// the link is by subject, so it is still that account.
		me := o.do("GET", "/auth/me", nil, withCookie(session))
		mustStatus(t, me, http.StatusOK)
		if got := decode[map[string]string](t, me); got["id"] != viewer.ID || got["role"] != "viewer" {
			t.Errorf("%s: signed in as %v, want %s", provider, got, viewer.ID)
		}
	}
}

func TestOAuthCallback_LinkedAdminKeepsRole(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{})
	admin := o.seedUser("admin@example.com", store.RoleAdmin)
	_ = o.st.LinkOAuthIdentity(context.Background(), "github", "4242", admin.ID)
	w := o.signIn("github", "")
	me := decode[map[string]string](t, o.do("GET", "/auth/me", nil, withCookie(sessionCookie(t, w))))
	if me["role"] != "admin" {
		t.Errorf("role = %q, want the linked admin's own role", me["role"])
	}
}

func TestOAuthCallback_SessionCookieMatchesPasswordLogin(t *testing.T) {
	for _, secure := range []bool{true, false} {
		o := newOAuthEnv(t, oauthOpts{insecure: !secure})
		u := o.seedUser("someone@example.com", store.RoleViewer)
		_ = o.st.LinkOAuthIdentity(context.Background(), "github", "4242", u.ID)

		viaPassword := o.loginAs("someone@example.com")
		viaOAuth := sessionCookie(t, o.signIn("github", ""))
		if viaOAuth.Name != viaPassword.Name || viaOAuth.Path != viaPassword.Path || viaOAuth.MaxAge != viaPassword.MaxAge ||
			viaOAuth.HttpOnly != viaPassword.HttpOnly || viaOAuth.Secure != viaPassword.Secure ||
			viaOAuth.SameSite != viaPassword.SameSite || viaOAuth.Domain != viaPassword.Domain {
			t.Errorf("secure=%v: oauth cookie %+v differs from password cookie %+v", secure, viaOAuth, viaPassword)
		}
		if viaOAuth.Value == viaPassword.Value {
			t.Error("two sign-ins share a session token")
		}
	}
}

func TestOAuthCallback_RotatesPresentedSession(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{})
	u := o.seedUser("someone@example.com", store.RoleViewer)
	_ = o.st.LinkOAuthIdentity(context.Background(), "github", "4242", u.ID)
	old := o.loginAs("someone@example.com")

	fresh := sessionCookie(t, o.signIn("github", "", withCookie(old)))
	if fresh.Value == old.Value {
		t.Fatal("the session token was not rotated")
	}
	if w := o.do("GET", "/auth/me", nil, withCookie(old)); w.Code != http.StatusUnauthorized {
		t.Errorf("the pre-sign-in session still works: %d", w.Code)
	}
	if w := o.do("GET", "/auth/me", nil, withCookie(fresh)); w.Code != http.StatusOK {
		t.Errorf("the new session does not work: %d", w.Code)
	}
}

func TestOAuthCallback_DisabledUserIsDenied(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{signup: true})
	u := o.seedUser("someone@example.com", store.RoleViewer)
	_ = o.st.LinkOAuthIdentity(context.Background(), "github", "4242", u.ID)
	now := time.Now()
	u.DisabledAt = &now
	o.st.Users[u.ID] = u

	wantOAuthError(t, o.signIn("github", ""), "oauth_disabled_user")
}

// The account-takeover case: the provider says the email is verified, but the
// account is not theirs to claim just because the address matches.
func TestOAuthCallback_SameEmailUnlinkedIsNotLinked(t *testing.T) {
	for name, existing := range map[string]string{
		"exact":          "octo@example.com",
		"different case": "OCTO@example.com",
	} {
		o := newOAuthEnv(t, oauthOpts{signup: true})
		o.seedUser("admin@example.com", store.RoleAdmin)
		victim := o.seedUser(existing, store.RoleViewer)

		wantOAuthError(t, o.signIn("github", ""), "oauth_email_in_use")
		if _, linked := o.linkedUser("github", "4242"); linked {
			t.Errorf("%s: an identity was linked to an account by email", name)
		}
		if n, _ := o.st.CountUsers(context.Background()); n != 2 {
			t.Errorf("%s: user count = %d, want 2", name, n)
		}
		_ = victim
	}
}

func TestOAuthCallback_SameEmailAsAdminIsNotLinked(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{signup: true})
	o.seedUser("octo@example.com", store.RoleAdmin)
	wantOAuthError(t, o.signIn("github", ""), "oauth_email_in_use")
	if _, linked := o.linkedUser("github", "4242"); linked {
		t.Fatal("an identity was linked to the admin by email")
	}
}

func TestOAuthCallback_SignupOpenCreatesAViewer(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{signup: true})
	o.seedUser("admin@example.com", store.RoleAdmin)

	w := o.signIn("github", "/incidents")
	wantRedirect(t, w, "/incidents")
	session := sessionCookie(t, w)

	u, linked := o.linkedUser("github", "4242")
	if !linked {
		t.Fatal("no identity was linked")
	}
	if u.Role != store.RoleViewer {
		t.Errorf("role = %q, want viewer", u.Role)
	}
	if u.PasswordHash != "" {
		t.Errorf("an OAuth-only user has a password hash %q", u.PasswordHash)
	}
	if u.Email != "octo@example.com" {
		t.Errorf("email = %q, want it lower-cased", u.Email)
	}
	if u.DisplayName != "Octo Cat" {
		t.Errorf("name = %q", u.DisplayName)
	}
	me := o.do("GET", "/auth/me", nil, withCookie(session))
	mustStatus(t, me, http.StatusOK)
	if got := decode[map[string]string](t, me); got["email"] != "octo@example.com" || got["role"] != "viewer" {
		t.Errorf("me = %v", got)
	}

	// Signing in again finds the same account rather than creating another.
	wantRedirect(t, o.signIn("github", ""), "/overview")
	if n, _ := o.st.CountUsers(context.Background()); n != 2 {
		t.Errorf("user count = %d, want 2", n)
	}
	// The password login cannot be used with no password.
	w = o.do("POST", "/auth/login", map[string]string{"email": "octo@example.com", "password": testPassword})
	wantError(t, w, http.StatusUnauthorized, "invalid_credentials")
}

func TestOAuthCallback_GoogleSignupUsesProfile(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{signup: true})
	o.seedUser("admin@example.com", store.RoleAdmin)
	wantRedirect(t, o.signIn("google", ""), "/overview")
	u, linked := o.linkedUser("google", "google-sub-1")
	if !linked || u.Email != "person@example.com" || u.DisplayName != "A Person" || u.Role != store.RoleViewer {
		t.Fatalf("user = %+v linked=%v", u, linked)
	}
}

func TestOAuthCallback_SignupNameIsCleaned(t *testing.T) {
	cases := map[string]struct{ body, want string }{
		"empty name uses the address": {`{"sub":"s","email":"pat@example.com","email_verified":true,"name":""}`, "pat"},
		"control characters removed":  {"{\"sub\":\"s\",\"email\":\"pat@example.com\",\"email_verified\":true,\"name\":\"Pat\\u0000\\nLee\"}", "PatLee"},
		"long name is cut":            {`{"sub":"s","email":"pat@example.com","email_verified":true,"name":"` + strings.Repeat("é", 150) + `"}`, strings.Repeat("é", 100)},
	}
	for name, tc := range cases {
		o := newOAuthEnv(t, oauthOpts{signup: true})
		o.seedUser("admin@example.com", store.RoleAdmin)
		f := o.start("google", "")
		o.idp.set(func(i *fakeIdP) { i.googleBody = tc.body })
		wantRedirect(t, o.finish("google", f), "/overview")
		u, _ := o.linkedUser("google", "s")
		if u.DisplayName != tc.want {
			t.Errorf("%s: name = %q, want %q", name, u.DisplayName, tc.want)
		}
	}
}

func TestOAuthCallback_SignupClosedIsDenied(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{signup: false})
	o.seedUser("admin@example.com", store.RoleAdmin)
	wantOAuthError(t, o.signIn("github", ""), "oauth_signup_closed")
	if n, _ := o.st.CountUsers(context.Background()); n != 1 {
		t.Errorf("user count = %d, want 1", n)
	}
	if _, linked := o.linkedUser("github", "4242"); linked {
		t.Error("an identity was linked")
	}
}

// OAuth never creates an admin: with no users the first admin comes from the
// setup-token sign-up, even when sign-up is open.
func TestOAuthCallback_NeverCreatesTheFirstAdmin(t *testing.T) {
	for _, signup := range []bool{true, false} {
		o := newOAuthEnv(t, oauthOpts{signup: signup})
		wantOAuthError(t, o.signIn("github", ""), "oauth_signup_closed")
		if n, _ := o.st.CountUsers(context.Background()); n != 0 {
			t.Errorf("signup=%v: %d users were created on an empty system", signup, n)
		}
		if _, linked := o.linkedUser("github", "4242"); linked {
			t.Errorf("signup=%v: an identity was linked", signup)
		}
	}
}

func TestOAuthCallback_NeverCreatesAnAdmin(t *testing.T) {
	o := newOAuthEnv(t, oauthOpts{signup: true})
	o.seedUser("admin@example.com", store.RoleAdmin)
	for _, p := range []string{"github", "google"} {
		wantRedirect(t, o.signIn(p, ""), "/overview")
	}
	for _, u := range o.st.Users {
		if u.Email != "admin@example.com" && u.Role != store.RoleViewer {
			t.Errorf("%s got role %q", u.Email, u.Role)
		}
	}
}

// One failed signup must leave the address usable for the next callback.
type failingOAuthStore struct {
	*store.MemoryStore
	failNext bool
}

func (s *failingOAuthStore) CreateOAuthUser(ctx context.Context, provider, subject, email, name string) (store.User, error) {
	if s.failNext {
		s.failNext = false
		return store.User{}, errors.New("pq: could not link octo@example.com (password=hunter2)")
	}
	return s.MemoryStore.CreateOAuthUser(ctx, provider, subject, email, name)
}

func TestOAuthCallback_StoreFailureIsGeneric(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	idp := newFakeIdP(t)
	st := &failingOAuthStore{MemoryStore: store.NewMemoryStore(), failNext: true}
	e := newEnvWith(t, st, func(c *api.Config) {
		c.AllowSignup = true
		c.OAuth = api.OAuthConfig{RedirectBase: testOrigin, GitHub: api.OAuthProviderConfig{ClientID: "gh-client-id", ClientSecret: oauthClientSecret}}
	}, func(d *api.Deps) { d.OAuthHTTP = idp.srv.Client(); d.OAuthURLs = idp.urls() }, nil)
	o := &oauthEnv{env: e, idp: idp}
	hash, _ := auth.NewHasher(4).Hash(testPassword)
	if _, err := st.CreateUser(context.Background(), "admin@example.com", hash, "Admin", store.RoleAdmin); err != nil {
		t.Fatal(err)
	}

	w := o.signIn("github", "")
	wantOAuthError(t, w, "oauth_failed")
	if strings.Contains(w.Body.String(), "hunter2") {
		t.Error("store error reached the client")
	}
	if strings.Contains(logs.String(), "hunter2") || strings.Contains(logs.String(), "octo@example.com") {
		t.Errorf("log carries store detail or an email: %s", logs.String())
	}
	sessionCookie(t, o.signIn("github", ""))
}

// ---- logging ----

func TestOAuth_LogsCarryNoCodesTokensOrEmails(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	o := newOAuthEnv(t, oauthOpts{signup: false})
	o.seedUser("admin@example.com", store.RoleAdmin)
	o.seedUser("octo@example.com", store.RoleViewer)

	o.signIn("github", "/clusters") // email in use
	f := o.start("github", "")      // state mismatch
	o.callback("github", url.Values{"code": {oauthGoodCode}, "state": {"x"}}, withCookie(f.cookie))
	f = o.start("github", "") // exchange failure
	o.callback("github", url.Values{"code": {"wrong-" + oauthGoodCode}, "state": {f.loc.Query().Get("state")}}, withCookie(f.cookie))
	o.callback("github", url.Values{"error": {"access_denied"}, "error_description": {oauthProviderText}})

	out := logs.String()
	for _, secret := range []string{oauthGoodCode, oauthAccessToken, oauthClientSecret, oauthProviderText, "example.com", f.loc.Query().Get("state"), f.loc.Query().Get("code_challenge")} {
		if secret != "" && strings.Contains(out, secret) {
			t.Errorf("log contains %q:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, "github") {
		t.Errorf("failures should name the provider in the log:\n%s", out)
	}
}
