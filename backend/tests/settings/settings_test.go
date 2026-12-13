package settings_test

import (
	"testing"
	"time"

	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/settings"
)

func validSettings() settings.Settings {
	return settings.Settings{
		DatabaseURL:            "postgres://sre:sre@localhost:5432/sre_platform?sslmode=disable",
		Mode:                   gate.ModeManual,
		VerifyTimeout:          60 * time.Second,
		CorrelationWindow:      60 * time.Second,
		SlackBotToken:          "xoxb-real-token",
		SlackSigningSecret:     "real-signing-secret",
		SlackApprovalChannel:   "#sre-approvals",
		HTTPAddr:               ":8080",
		MCPExecuteAddr:         ":8090",
		MCPExecuteToken:        "real-shared-secret",
		MCPExecuteURL:          "http://localhost:8090",
		MCPReadonlyAddr:        ":8091",
		MCPReadonlyToken:       "real-readonly-token",
		NATSURL:                "nats://localhost:4222",
		DiagnosisCallbackToken: "real-diagnosis-token",
	}
}

func TestSettings_Validate_PassesWhenRequiredFieldsSet(t *testing.T) {
	if err := validSettings().Validate(); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

func TestSettings_Validate_FailsWhenRequiredFieldsMissing(t *testing.T) {
	s := settings.Settings{}
	err := s.Validate()
	if err == nil {
		t.Fatal("expected an error when required settings are missing")
	}
}

func TestSettings_Validate_ListsEachMissingRequiredField(t *testing.T) {
	s := validSettings()
	s.SlackBotToken = ""
	s.MCPExecuteToken = ""

	err := s.Validate()
	if err == nil {
		t.Fatal("expected an error")
	}
	if !contains(err.Error(), "SLACK_BOT_TOKEN") || !contains(err.Error(), "MCP_EXECUTE_TOKEN") {
		t.Errorf("expected error to name both missing fields, got: %v", err)
	}
}

// TestSettings_Validate_FailsWhenModeInvalid guards against
// settings.Load casting REMEDIATION_MODE straight to gate.Mode with no
// validation: an operator typo (or any value that isn't exactly "auto" or
// "manual") must fail fast at startup rather than reach gate.Evaluate.
func TestSettings_Validate_FailsWhenModeInvalid(t *testing.T) {
	invalidModes := []gate.Mode{"garbage", "Manual", ""}
	for _, mode := range invalidModes {
		t.Run(string(mode), func(t *testing.T) {
			s := validSettings()
			s.Mode = mode

			err := s.Validate()
			if err == nil {
				t.Fatalf("expected an error when Mode is %q", mode)
			}
			if !contains(err.Error(), "REMEDIATION_MODE") {
				t.Errorf("expected error to mention REMEDIATION_MODE, got: %v", err)
			}
		})
	}
}

func TestSettings_Validate_RequiresNATSDiagnosisAndReadonlyTokens(t *testing.T) {
	s := validSettings()
	s.NATSURL = ""
	s.DiagnosisCallbackToken = ""
	s.MCPReadonlyToken = ""

	err := s.Validate()
	if err == nil {
		t.Fatal("expected an error")
	}
	if !contains(err.Error(), "NATS_URL") || !contains(err.Error(), "DIAGNOSIS_CALLBACK_TOKEN") || !contains(err.Error(), "MCP_READONLY_TOKEN") {
		t.Errorf("expected error to name all three missing fields, got: %v", err)
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(substr) == 0 ||
		func() bool {
			for i := 0; i+len(substr) <= len(s); i++ {
				if s[i:i+len(substr)] == substr {
					return true
				}
			}
			return false
		}())
}

// TOPOLOGY_WS_TOKEN is optional: empty disables /ws/topology rather than
// failing startup, and it is NOT the MCP read-only token.
func TestSettings_TopologyWSTokenOptionalAndSeparate(t *testing.T) {
	s := validSettings()
	s.TopologyWSToken = ""
	if err := s.Validate(); err != nil {
		t.Fatalf("empty TOPOLOGY_WS_TOKEN must be valid (endpoint disabled), got %v", err)
	}
	for k, v := range map[string]string{
		"DATABASE_URL": "postgres://x", "SLACK_BOT_TOKEN": "b", "SLACK_SIGNING_SECRET": "s",
		"MCP_EXECUTE_TOKEN": "e", "MCP_READONLY_TOKEN": "ro", "NATS_URL": "nats://x",
		"DIAGNOSIS_CALLBACK_TOKEN": "d", "REMEDIATION_MODE": "manual", "BEYLA_ENABLED": "false",
		"TOPOLOGY_WS_TOKEN": "topo",
	} {
		t.Setenv(k, v)
	}
	loaded := settings.Load()
	if loaded.TopologyWSToken != "topo" || loaded.MCPReadonlyToken != "ro" {
		t.Fatalf("TopologyWSToken=%q MCPReadonlyToken=%q", loaded.TopologyWSToken, loaded.MCPReadonlyToken)
	}
}

// setRequiredEnv sets only what Validate demands, so each auth test below
// proves the defaults of the auth variables rather than inheriting them.
func setRequiredEnv(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{
		"DATABASE_URL": "postgres://x", "SLACK_BOT_TOKEN": "b", "SLACK_SIGNING_SECRET": "s",
		"MCP_EXECUTE_TOKEN": "e", "MCP_READONLY_TOKEN": "ro", "NATS_URL": "nats://x",
		"DIAGNOSIS_CALLBACK_TOKEN": "d", "REMEDIATION_MODE": "manual", "BEYLA_ENABLED": "false",
	} {
		t.Setenv(k, v)
	}
}

// The auth variables are all optional: signup closed, no setup token (so no
// first admin can be created until the operator sets one), no extra origins,
// and Secure cookies. A deployment that forgets them is locked down, not open.
func TestSettings_AuthDefaults(t *testing.T) {
	setRequiredEnv(t)
	for _, k := range []string{"AUTH_ALLOW_SIGNUP", "SETUP_TOKEN", "ALLOWED_ORIGINS", "COOKIE_SECURE"} {
		t.Setenv(k, "")
	}
	s := settings.Load()
	if s.AuthAllowSignup {
		t.Error("AuthAllowSignup must default to false")
	}
	if s.SetupToken != "" {
		t.Errorf("SetupToken = %q, want empty", s.SetupToken)
	}
	if len(s.AllowedOrigins) != 0 {
		t.Errorf("AllowedOrigins = %q, want none", s.AllowedOrigins)
	}
	if !s.CookieSecure {
		t.Error("CookieSecure must default to true")
	}
}

func TestSettings_AuthParsing(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("AUTH_ALLOW_SIGNUP", "true")
	t.Setenv("SETUP_TOKEN", "dummy-setup-token")
	t.Setenv("ALLOWED_ORIGINS", " http://localhost:3000 , ,https://sage.example.com,, ")
	t.Setenv("COOKIE_SECURE", "false")
	s := settings.Load()
	if !s.AuthAllowSignup {
		t.Error("AUTH_ALLOW_SIGNUP=true not parsed")
	}
	if s.SetupToken != "dummy-setup-token" {
		t.Errorf("SetupToken = %q", s.SetupToken)
	}
	want := []string{"http://localhost:3000", "https://sage.example.com"}
	if len(s.AllowedOrigins) != len(want) || s.AllowedOrigins[0] != want[0] || s.AllowedOrigins[1] != want[1] {
		t.Errorf("AllowedOrigins = %q, want %q (trimmed, empty entries dropped)", s.AllowedOrigins, want)
	}
	if s.CookieSecure {
		t.Error("COOKIE_SECURE=false not parsed")
	}
}

// Only an explicit "true" opens signup and only an explicit "false" drops the
// Secure flag; any other spelling keeps the safe setting.
func TestSettings_AuthFlagsFailSafe(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("AUTH_ALLOW_SIGNUP", "yes")
	t.Setenv("COOKIE_SECURE", "0")
	s := settings.Load()
	if s.AuthAllowSignup {
		t.Error("AUTH_ALLOW_SIGNUP=yes must not open signup")
	}
	if !s.CookieSecure {
		t.Error("COOKIE_SECURE=0 must keep cookies Secure")
	}
}

func TestSettings_AuthVariablesAreNotRequired(t *testing.T) {
	if err := validSettings().Validate(); err != nil {
		t.Fatalf("zero-value auth settings must validate, got %v", err)
	}
}

// RUNTIME_CONFIG_TOKEN is optional (empty disables /internal/runtime-config)
// and independent of DIAGNOSIS_CALLBACK_TOKEN.
func TestSettings_RuntimeConfigTokenOptionalAndSeparate(t *testing.T) {
	s := validSettings()
	s.RuntimeConfigToken = ""
	if err := s.Validate(); err != nil {
		t.Fatalf("empty RUNTIME_CONFIG_TOKEN must be valid (endpoint disabled), got %v", err)
	}

	setRequiredEnv(t)
	if got := settings.Load().RuntimeConfigToken; got != "" {
		t.Fatalf("RuntimeConfigToken defaults to %q, want empty", got)
	}
	t.Setenv("RUNTIME_CONFIG_TOKEN", "rc-token")
	loaded := settings.Load()
	if loaded.RuntimeConfigToken != "rc-token" || loaded.DiagnosisCallbackToken != "d" {
		t.Fatalf("RuntimeConfigToken=%q DiagnosisCallbackToken=%q", loaded.RuntimeConfigToken, loaded.DiagnosisCallbackToken)
	}
}

// NATS_TOKEN is optional (empty means no NATS auth, for local dev), is never
// among the missing-required names, and never appears in a validation error.
func TestSettings_NATSTokenOptionalAndNeverInErrors(t *testing.T) {
	s := validSettings()
	s.NATSToken = ""
	if err := s.Validate(); err != nil {
		t.Fatalf("empty NATS_TOKEN must be valid (no NATS auth), got %v", err)
	}

	bad := validSettings()
	bad.NATSToken = "nats-secret-value-xyz"
	bad.SlackBotToken = ""
	err := bad.Validate()
	if err == nil {
		t.Fatal("expected an error for the missing Slack token")
	}
	if contains(err.Error(), "NATS_TOKEN") || contains(err.Error(), "nats-secret-value-xyz") {
		t.Fatalf("the NATS token or its name leaked into the validation error: %v", err)
	}

	setRequiredEnv(t)
	t.Setenv("NATS_TOKEN", "")
	if got := settings.Load().NATSToken; got != "" {
		t.Fatalf("NATSToken defaults to %q, want empty", got)
	}
	t.Setenv("NATS_TOKEN", "nats-secret-value-xyz")
	if got := settings.Load().NATSToken; got != "nats-secret-value-xyz" {
		t.Fatalf("NATSToken = %q", got)
	}
}

// OAuth is off unless configured: no variable is required, and none set means
// no provider credentials reach the API.
func TestSettings_OAuthDefaultsToUnset(t *testing.T) {
	setRequiredEnv(t)
	for _, k := range []string{"OAUTH_GITHUB_CLIENT_ID", "OAUTH_GITHUB_CLIENT_SECRET", "OAUTH_GOOGLE_CLIENT_ID", "OAUTH_GOOGLE_CLIENT_SECRET", "OAUTH_REDIRECT_BASE"} {
		t.Setenv(k, "")
	}
	s := settings.Load()
	if s.OAuthGitHubClientID != "" || s.OAuthGitHubClientSecret != "" ||
		s.OAuthGoogleClientID != "" || s.OAuthGoogleClientSecret != "" || s.OAuthRedirectBase != "" {
		t.Errorf("OAuth settings must default to empty, got %+v", s)
	}
	if err := validSettings().Validate(); err != nil {
		t.Fatalf("zero-value OAuth settings must validate, got %v", err)
	}
}

func TestSettings_OAuthLoadsFromEnvironment(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("OAUTH_GITHUB_CLIENT_ID", " gh-id ")
	t.Setenv("OAUTH_GITHUB_CLIENT_SECRET", "gh-secret")
	t.Setenv("OAUTH_GOOGLE_CLIENT_ID", "g-id")
	t.Setenv("OAUTH_GOOGLE_CLIENT_SECRET", "g-secret")
	t.Setenv("OAUTH_REDIRECT_BASE", " http://localhost:3000 ")
	s := settings.Load()
	if s.OAuthGitHubClientID != "gh-id" || s.OAuthGitHubClientSecret != "gh-secret" {
		t.Errorf("GitHub = %q/%q (values are trimmed)", s.OAuthGitHubClientID, s.OAuthGitHubClientSecret)
	}
	if s.OAuthGoogleClientID != "g-id" || s.OAuthGoogleClientSecret != "g-secret" {
		t.Errorf("Google = %q/%q", s.OAuthGoogleClientID, s.OAuthGoogleClientSecret)
	}
	if s.OAuthRedirectBase != "http://localhost:3000" {
		t.Errorf("OAuthRedirectBase = %q", s.OAuthRedirectBase)
	}
}

// SETTINGS_ENCRYPTION_KEY, CLUSTER_NAME and TRUSTED_PROXY_CIDRS are optional:
// credential storage stays off, the in-cluster row is named "in-cluster", and
// the proxy range is the built-in loopback/private default.
func TestSettings_ProductDefaults(t *testing.T) {
	setRequiredEnv(t)
	for _, k := range []string{"SETTINGS_ENCRYPTION_KEY", "CLUSTER_NAME", "TRUSTED_PROXY_CIDRS"} {
		t.Setenv(k, "")
	}
	s := settings.Load()
	if s.SettingsEncryptionKey != "" {
		t.Errorf("SettingsEncryptionKey = %q, want empty", s.SettingsEncryptionKey)
	}
	if s.ClusterName != "in-cluster" {
		t.Errorf("ClusterName = %q, want in-cluster", s.ClusterName)
	}
	nets, err := s.TrustedProxyNets()
	if err != nil || len(nets) != 0 {
		t.Errorf("TrustedProxyNets = %v, %v; want none and no error", nets, err)
	}
}

func TestSettings_ProductParsing(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("SETTINGS_ENCRYPTION_KEY", " dummy-key ")
	t.Setenv("CLUSTER_NAME", " prod-eks ")
	t.Setenv("TRUSTED_PROXY_CIDRS", " 100.64.0.0/10 , ,fd00::/8,")
	s := settings.Load()
	if s.SettingsEncryptionKey != "dummy-key" {
		t.Errorf("SettingsEncryptionKey = %q (trimmed)", s.SettingsEncryptionKey)
	}
	if s.ClusterName != "prod-eks" {
		t.Errorf("ClusterName = %q", s.ClusterName)
	}
	nets, err := s.TrustedProxyNets()
	if err != nil || len(nets) != 2 || nets[0].String() != "100.64.0.0/10" || nets[1].String() != "fd00::/8" {
		t.Errorf("TrustedProxyNets = %v, %v", nets, err)
	}
}

func TestSettings_Validate_RejectsBadTrustedProxyCIDRs(t *testing.T) {
	for _, bad := range []string{"not-a-cidr", "10.0.0.0/33", "10.0.0.1"} {
		s := validSettings()
		s.TrustedProxyCIDRs = []string{"100.64.0.0/10", bad}
		err := s.Validate()
		if err == nil || !contains(err.Error(), "TRUSTED_PROXY_CIDRS") {
			t.Errorf("%q: want an error naming TRUSTED_PROXY_CIDRS, got %v", bad, err)
		}
	}
	s := validSettings()
	s.TrustedProxyCIDRs = []string{"100.64.0.0/10", "fd00::/8"}
	if err := s.Validate(); err != nil {
		t.Fatalf("valid CIDRs rejected: %v", err)
	}
}

// A guessable first-admin token defeats its purpose, so a set SETUP_TOKEN
// must be at least 16 characters (after trimming); unset is fine.
func TestSettings_Validate_SetupTokenLength(t *testing.T) {
	s := validSettings()
	s.SetupToken = "short-token"
	err := s.Validate()
	if err == nil || !contains(err.Error(), "SETUP_TOKEN") {
		t.Fatalf("short SETUP_TOKEN: want an error naming SETUP_TOKEN, got %v", err)
	}
	s.SetupToken = "0123456789abcdef"
	if err := s.Validate(); err != nil {
		t.Fatalf("16-character SETUP_TOKEN rejected: %v", err)
	}
	s.SetupToken = ""
	if err := s.Validate(); err != nil {
		t.Fatalf("unset SETUP_TOKEN must be valid: %v", err)
	}
}

func TestSettings_SetupTokenIsTrimmedBeforeTheLengthCheck(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("SETUP_TOKEN", "  0123456789abcdef\n")
	if got := settings.Load().SetupToken; got != "0123456789abcdef" {
		t.Fatalf("SetupToken = %q, want the trimmed value", got)
	}
}

// Only the presence of the shared LLM and Langfuse secrets is recorded, so the
// settings page can say "env" without the backend holding the values.
func TestSettings_RecordsPresenceOfSharedSecrets(t *testing.T) {
	setRequiredEnv(t)
	t.Setenv("LLM_API_KEY", "")
	t.Setenv("LANGFUSE_SECRET_KEY", "")
	if s := settings.Load(); s.LLMKeyInEnv || s.LangfuseSecretInEnv {
		t.Fatalf("presence flags set with empty env: %+v", s)
	}
	t.Setenv("LLM_API_KEY", "dummy-llm-key")
	t.Setenv("LANGFUSE_SECRET_KEY", "dummy-lf-key")
	if s := settings.Load(); !s.LLMKeyInEnv || !s.LangfuseSecretInEnv {
		t.Fatalf("presence flags not set: %+v", s)
	}
}

// APPROVAL_TTL is how long a posted Slack approval can be decided: a Go
// duration, 24h by default, from 1m to 168h.
func TestParseApprovalTTL(t *testing.T) {
	for raw, want := range map[string]time.Duration{
		"":          24 * time.Hour,
		"24h":       24 * time.Hour,
		"1m":        time.Minute,
		"90m":       90 * time.Minute,
		"168h":      168 * time.Hour,
		" 12h ":     12 * time.Hour,
		"1h30m":     90 * time.Minute,
		"604800s":   168 * time.Hour,
		"3600000ms": time.Hour,
	} {
		got, err := settings.ParseApprovalTTL(raw)
		if err != nil || got != want {
			t.Errorf("ParseApprovalTTL(%q) = %v, %v; want %v", raw, got, err, want)
		}
	}
	for _, raw := range []string{"abc", "24", "0", "0s", "59s", "-1h", "168h1s", "169h", "1d", "1e3h", "NaN"} {
		_, err := settings.ParseApprovalTTL(raw)
		if err == nil {
			t.Errorf("ParseApprovalTTL(%q) must be an error", raw)
			continue
		}
		if !contains(err.Error(), "APPROVAL_TTL") || !contains(err.Error(), "1m") || !contains(err.Error(), "168h") {
			t.Errorf("the error for %q must name the variable and the range, got: %v", raw, err)
		}
	}
}

func TestSettings_ApprovalTTLLoadsWithADefault(t *testing.T) {
	setRequiredEnv(t)
	if got := settings.Load().ApprovalTTL; got != 24*time.Hour {
		t.Fatalf("ApprovalTTL defaults to %v, want 24h", got)
	}
	t.Setenv("APPROVAL_TTL", "6h")
	if got := settings.Load().ApprovalTTL; got != 6*time.Hour {
		t.Fatalf("ApprovalTTL = %v, want 6h", got)
	}
}

// An unset ApprovalTTL (a Settings built by hand) is valid and means the
// default; one that is set must be in range.
func TestSettings_Validate_ApprovalTTLRange(t *testing.T) {
	s := validSettings()
	if err := s.Validate(); err != nil {
		t.Fatalf("zero ApprovalTTL must validate, got %v", err)
	}
	for _, ttl := range []time.Duration{time.Minute, 24 * time.Hour, 168 * time.Hour} {
		s.ApprovalTTL = ttl
		if err := s.Validate(); err != nil {
			t.Errorf("ApprovalTTL %v must validate, got %v", ttl, err)
		}
	}
	for _, ttl := range []time.Duration{time.Second, 59 * time.Second, -time.Hour, 169 * time.Hour} {
		s.ApprovalTTL = ttl
		err := s.Validate()
		if err == nil || !contains(err.Error(), "APPROVAL_TTL") {
			t.Errorf("ApprovalTTL %v must fail naming APPROVAL_TTL, got %v", ttl, err)
		}
	}
}
