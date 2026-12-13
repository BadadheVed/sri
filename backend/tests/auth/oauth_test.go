package auth_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"sre-platform/backend/internal/auth"
)

func TestSafeNext_Accepts(t *testing.T) {
	for _, raw := range []string{"/overview", "/clusters?x=1", "/incidents/abc-123", "/settings/permissions#floor", "/", "/" + strings.Repeat("a", 511)} {
		if got := auth.SafeNext(raw); got != raw {
			t.Errorf("SafeNext(%q) = %q, want it unchanged", raw, got)
		}
	}
}

// Same rules as the frontend's safeNext: anything that could leave this app,
// or smuggle a header, is dropped (not repaired).
func TestSafeNext_Rejects(t *testing.T) {
	for name, raw := range map[string]string{
		"empty":                       "",
		"protocol-relative":           "//evil.com",
		"protocol-relative with path": "//evil.com/overview",
		"backslash after slash":       `/\evil.com`,
		"backslash anywhere":          `/overview\..\x`,
		"absolute https":              "https://evil.com",
		"absolute http":               "http://evil.com/overview",
		"javascript":                  "javascript:alert(1)",
		"data":                        "data:text/html,hi",
		"no leading slash":            "overview",
		"embedded scheme":             "/redirect?to=https://evil.com",
		"embedded scheme in fragment": "/overview#://x",
		"newline":                     "/overview\nSet-Cookie: x=1",
		"carriage return":             "/overview\r",
		"tab, which browsers strip":   "/\t/evil.com",
		"NUL":                         "/over\x00view",
		"DEL":                         "/over\x7fview",
		"leading space":               " /overview",
		"invalid UTF-8":               "/over\xffview",
		"513 characters":              "/" + strings.Repeat("a", 512),
	} {
		if got := auth.SafeNext(raw); got != "" {
			t.Errorf("%s: SafeNext(%q) = %q, want it dropped", name, raw, got)
		}
	}
}

func TestOAuthFlow_NewIsRandomAndWellFormed(t *testing.T) {
	a, err := auth.NewOAuthFlow("github", "/clusters")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := auth.NewOAuthFlow("github", "/clusters")
	if a.State == b.State || a.Verifier == b.Verifier {
		t.Fatal("two flows share a state or verifier")
	}
	// 32 random bytes, base64url without padding.
	if raw, err := base64.RawURLEncoding.DecodeString(a.State); err != nil || len(raw) != 32 {
		t.Errorf("state %q is not 32 random bytes: %v", a.State, err)
	}
	// RFC 7636: the verifier is 43-128 unreserved characters.
	if n := len(a.Verifier); n < 43 || n > 128 {
		t.Errorf("verifier length %d outside 43..128", n)
	}
	if a.Provider != "github" || a.Next != "/clusters" {
		t.Errorf("flow = %+v", a)
	}
	if c, _ := auth.NewOAuthFlow("github", "//evil.com"); c.Next != "" {
		t.Errorf("unsafe next kept: %q", c.Next)
	}
}

func TestOAuthCookie_RoundTrip(t *testing.T) {
	flow, _ := auth.NewOAuthFlow("google", "/incidents?x=1")
	rec := httptest.NewRecorder()
	auth.SetOAuthCookie(rec, flow, true)

	cookies := rec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("%d cookies set, want 1", len(cookies))
	}
	c := cookies[0]
	if c.Name != "sage_oauth" || c.Path != "/api/auth/oauth" || c.MaxAge != 600 ||
		!c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode {
		t.Errorf("cookie attributes = %+v", c)
	}

	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(c)
	got, err := auth.OAuthFlowFromRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if got != flow {
		t.Errorf("round trip = %+v, want %+v", got, flow)
	}
}

func TestOAuthCookie_SecureFollowsConfig(t *testing.T) {
	flow, _ := auth.NewOAuthFlow("github", "")
	rec := httptest.NewRecorder()
	auth.SetOAuthCookie(rec, flow, false)
	if rec.Result().Cookies()[0].Secure {
		t.Error("cookie is Secure although the config says plain HTTP")
	}
}

func TestOAuthCookie_ClearMatchesSetAttributes(t *testing.T) {
	rec := httptest.NewRecorder()
	auth.ClearOAuthCookie(rec, true)
	c := rec.Result().Cookies()[0]
	// A deletion only works if name and path match the cookie it removes.
	if c.Name != "sage_oauth" || c.Path != "/api/auth/oauth" || c.MaxAge >= 0 || !c.HttpOnly || !c.Secure {
		t.Errorf("clearing cookie = %+v", c)
	}
}

func TestOAuthFlowFromRequest_RejectsBadCookies(t *testing.T) {
	good, _ := auth.NewOAuthFlow("github", "/overview")
	enc := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	for name, value := range map[string]string{
		"not base64":        "%%%",
		"not json":          base64.RawURLEncoding.EncodeToString([]byte("nope")),
		"missing state":     enc(map[string]string{"p": "github", "v": good.Verifier}),
		"missing verifier":  enc(map[string]string{"p": "github", "s": good.State}),
		"missing provider":  enc(map[string]string{"s": good.State, "v": good.Verifier}),
		"oversized":         strings.Repeat("A", 5000),
		"empty":             "",
		"unknown field set": enc(map[string]string{"p": "github", "s": good.State, "v": good.Verifier, "x": "y"}),
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.AddCookie(&http.Cookie{Name: "sage_oauth", Value: value})
		if _, err := auth.OAuthFlowFromRequest(r); err == nil {
			t.Errorf("%s: cookie accepted", name)
		}
	}
	if _, err := auth.OAuthFlowFromRequest(httptest.NewRequest("GET", "/", nil)); err == nil {
		t.Error("request with no cookie accepted")
	}
}

// fakeProviders serves the token, profile and emails endpoints the way GitHub
// and Google do, and records what the client sent.
type fakeProviders struct {
	t   *testing.T
	srv *httptest.Server

	mu                sync.Mutex
	tokenForm         url.Values
	tokenUser, tokenP string
	profileAuth       string
	userBody          string
	emailsBody        string
	emailsStatus      int
	googleBody        string
	tokenStatus       int
}

func newFakeProviders(t *testing.T) *fakeProviders {
	f := &fakeProviders{t: t, tokenStatus: 200, emailsStatus: 200}
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		f.tokenForm = r.PostForm
		f.tokenUser, f.tokenP, _ = r.BasicAuth()
		if f.tokenStatus != 200 {
			http.Error(w, `{"error":"invalid_grant","error_description":"PROVIDER-SECRET-TEXT"}`, f.tokenStatus)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"access-token-dummy","token_type":"bearer"}`))
	})
	mux.HandleFunc("/gh/user", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.profileAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(f.userBody))
	})
	mux.HandleFunc("/gh/emails", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.emailsStatus != 200 {
			http.Error(w, "no", f.emailsStatus)
			return
		}
		_, _ = w.Write([]byte(f.emailsBody))
	})
	mux.HandleFunc("/google/userinfo", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.profileAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(f.googleBody))
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeProviders) provider(name string) *auth.OAuthProvider {
	f.t.Helper()
	urls := auth.OAuthURLs{Auth: f.srv.URL + "/authorize", Token: f.srv.URL + "/token"}
	if name == "github" {
		urls.Profile, urls.Emails = f.srv.URL+"/gh/user", f.srv.URL+"/gh/emails"
	} else {
		urls.Profile = f.srv.URL + "/google/userinfo"
	}
	p, err := auth.NewOAuthProvider(name, "client-id-dummy", "client-secret-dummy", "http://app.test/api/auth/oauth/"+name+"/callback", urls, f.srv.Client())
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

func TestNewOAuthProvider_RejectsUnknownName(t *testing.T) {
	if _, err := auth.NewOAuthProvider("gitlab", "id", "secret", "http://a/cb", auth.OAuthURLs{}, nil); err == nil {
		t.Fatal("unknown provider accepted")
	}
}

func TestOAuthProvider_AuthCodeURL(t *testing.T) {
	f := newFakeProviders(t)
	for name, scope := range map[string]string{"github": "read:user user:email", "google": "openid email profile"} {
		p := f.provider(name)
		u, err := url.Parse(p.AuthCodeURL("the-state", "verifier-0123456789012345678901234567890123456789"))
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		want := map[string]string{
			"response_type":         "code",
			"client_id":             "client-id-dummy",
			"redirect_uri":          "http://app.test/api/auth/oauth/" + name + "/callback",
			"state":                 "the-state",
			"code_challenge_method": "S256",
			"scope":                 scope,
		}
		for k, v := range want {
			if q.Get(k) != v {
				t.Errorf("%s: %s = %q, want %q", name, k, q.Get(k), v)
			}
		}
		if q.Get("code_challenge") == "" || strings.Contains(u.RawQuery, "client-secret-dummy") {
			t.Errorf("%s: challenge missing or secret leaked: %s", name, u.RawQuery)
		}
	}
}

func TestOAuthProvider_RealEndpointsByDefault(t *testing.T) {
	gh, _ := auth.NewOAuthProvider("github", "id", "secret", "http://a/cb", auth.OAuthURLs{}, nil)
	if got := gh.AuthCodeURL("s", "v"); !strings.HasPrefix(got, "https://github.com/login/oauth/authorize?") {
		t.Errorf("github authorize URL = %s", got)
	}
	g, _ := auth.NewOAuthProvider("google", "id", "secret", "http://a/cb", auth.OAuthURLs{}, nil)
	if got := g.AuthCodeURL("s", "v"); !strings.HasPrefix(got, "https://accounts.google.com/o/oauth2/auth?") {
		t.Errorf("google authorize URL = %s", got)
	}
}

func TestOAuthProvider_GitHubProfile(t *testing.T) {
	f := newFakeProviders(t)
	f.userBody = `{"id": 9007199254740993, "login": "octocat", "name": "The Octocat"}`
	f.emailsBody = `[
		{"email":"old@example.com","primary":false,"verified":true},
		{"email":"unverified@example.com","primary":true,"verified":false},
		{"email":"Primary@Example.com","primary":true,"verified":true}]`
	prof, err := f.provider("github").Profile(context.Background(), "the-code", "the-verifier")
	if err != nil {
		t.Fatal(err)
	}
	// 2^53+1 survives: ids are read as integers, not floats.
	if prof.Subject != "9007199254740993" || prof.Email != "Primary@Example.com" || prof.Name != "The Octocat" {
		t.Errorf("profile = %+v", prof)
	}
	if f.tokenForm.Get("code") != "the-code" || f.tokenForm.Get("code_verifier") != "the-verifier" ||
		f.tokenForm.Get("grant_type") != "authorization_code" ||
		f.tokenForm.Get("redirect_uri") != "http://app.test/api/auth/oauth/github/callback" {
		t.Errorf("token request form = %v", f.tokenForm)
	}
	if f.profileAuth != "Bearer access-token-dummy" {
		t.Errorf("profile Authorization = %q", f.profileAuth)
	}
}

func TestOAuthProvider_GitHubNameFallsBackToLogin(t *testing.T) {
	f := newFakeProviders(t)
	f.userBody = `{"id": 7, "login": "octocat", "name": null}`
	f.emailsBody = `[{"email":"a@example.com","primary":true,"verified":true}]`
	prof, err := f.provider("github").Profile(context.Background(), "c", "v")
	if err != nil || prof.Name != "octocat" {
		t.Fatalf("profile = %+v, err %v", prof, err)
	}
}

func TestOAuthProvider_GitHubNeedsAVerifiedPrimaryEmail(t *testing.T) {
	for name, emails := range map[string]string{
		"primary is unverified":  `[{"email":"a@example.com","primary":true,"verified":false},{"email":"b@example.com","primary":false,"verified":true}]`,
		"no primary":             `[{"email":"a@example.com","primary":false,"verified":true}]`,
		"empty list":             `[]`,
		"primary has no address": `[{"email":"","primary":true,"verified":true}]`,
	} {
		f := newFakeProviders(t)
		f.userBody = `{"id": 7, "login": "octocat"}`
		f.emailsBody = emails
		_, err := f.provider("github").Profile(context.Background(), "c", "v")
		if !errors.Is(err, auth.ErrOAuthUnverifiedEmail) {
			t.Errorf("%s: err = %v, want ErrOAuthUnverifiedEmail", name, err)
		}
	}
}

func TestOAuthProvider_GitHubFailures(t *testing.T) {
	cases := map[string]func(f *fakeProviders){
		"token endpoint rejects the code": func(f *fakeProviders) { f.tokenStatus = 400 },
		"emails endpoint fails":           func(f *fakeProviders) { f.emailsStatus = 403 },
		"user is not JSON":                func(f *fakeProviders) { f.userBody = `<html>` },
		"user has no id":                  func(f *fakeProviders) { f.userBody = `{"login":"x"}` },
		"emails is not JSON":              func(f *fakeProviders) { f.emailsBody = `{}` },
	}
	for name, mutate := range cases {
		f := newFakeProviders(t)
		f.userBody = `{"id": 7, "login": "octocat"}`
		f.emailsBody = `[{"email":"a@example.com","primary":true,"verified":true}]`
		mutate(f)
		_, err := f.provider("github").Profile(context.Background(), "c", "v")
		if err == nil || errors.Is(err, auth.ErrOAuthUnverifiedEmail) {
			t.Errorf("%s: err = %v, want a plain failure", name, err)
			continue
		}
		// Provider error text must not travel in the error, which callers log.
		if strings.Contains(err.Error(), "PROVIDER-SECRET-TEXT") || strings.Contains(err.Error(), "access-token-dummy") {
			t.Errorf("%s: error leaks provider detail: %v", name, err)
		}
	}
}

func TestOAuthProvider_GoogleProfile(t *testing.T) {
	f := newFakeProviders(t)
	f.googleBody = `{"sub":"1234567890","email":"Person@Example.com","email_verified":true,"name":"A Person"}`
	prof, err := f.provider("google").Profile(context.Background(), "c", "v")
	if err != nil {
		t.Fatal(err)
	}
	if prof.Subject != "1234567890" || prof.Email != "Person@Example.com" || prof.Name != "A Person" {
		t.Errorf("profile = %+v", prof)
	}
	if f.profileAuth != "Bearer access-token-dummy" {
		t.Errorf("Authorization = %q", f.profileAuth)
	}
}

func TestOAuthProvider_GoogleUnverifiedOrMissingEmail(t *testing.T) {
	for name, body := range map[string]string{
		"unverified":           `{"sub":"1","email":"a@example.com","email_verified":false}`,
		"verified flag absent": `{"sub":"1","email":"a@example.com"}`,
		"no email":             `{"sub":"1","email_verified":true}`,
	} {
		f := newFakeProviders(t)
		f.googleBody = body
		_, err := f.provider("google").Profile(context.Background(), "c", "v")
		if !errors.Is(err, auth.ErrOAuthUnverifiedEmail) {
			t.Errorf("%s: err = %v, want ErrOAuthUnverifiedEmail", name, err)
		}
	}
}

func TestOAuthProvider_GoogleFailures(t *testing.T) {
	for name, body := range map[string]string{
		"no subject":           `{"email":"a@example.com","email_verified":true}`,
		"verified as a string": `{"sub":"1","email":"a@example.com","email_verified":"true"}`,
		"not JSON":             `nope`,
		"empty reply":          ``,
	} {
		f := newFakeProviders(t)
		f.googleBody = body
		_, err := f.provider("google").Profile(context.Background(), "c", "v")
		if err == nil || errors.Is(err, auth.ErrOAuthUnverifiedEmail) {
			t.Errorf("%s: err = %v, want a plain failure", name, err)
		}
	}
}

func TestOAuthProvider_ProfileBodyIsBounded(t *testing.T) {
	f := newFakeProviders(t)
	f.googleBody = `{"sub":"1","email":"a@example.com","email_verified":true,"name":"` + strings.Repeat("x", 2<<20) + `"}`
	if _, err := f.provider("google").Profile(context.Background(), "c", "v"); err == nil {
		t.Fatal("a 2 MiB profile was accepted")
	}
}
