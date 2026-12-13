// backend/internal/settings/settings.go
package settings

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"sre-platform/backend/internal/gate"
)

// Settings is the single source of truth for every environment-derived
// value used anywhere in the backend module (cmd/backend and
// cmd/mcp-execute-server both load one of these) — no other package calls
// os.Getenv directly.
type Settings struct {
	DatabaseURL          string
	Kubeconfig           string
	Mode                 gate.Mode
	VerifyTimeout        time.Duration
	CorrelationWindow    time.Duration
	SlackBotToken        string
	SlackSigningSecret   string
	SlackApprovalChannel string
	HTTPAddr             string
	MCPExecuteAddr       string
	MCPExecuteToken      string
	MCPExecuteURL        string
	MCPReadonlyAddr      string
	MCPReadonlyToken     string
	// TopologyWSToken authenticates the browser-facing /ws/topology stream
	// (?token=). Optional: empty disables the endpoint (404). Kept separate
	// from MCPReadonlyToken because it is handed to browsers.
	TopologyWSToken        string
	NATSURL                string
	DiagnosisCallbackToken string
	// NATSToken is the shared token NATS requires of every client (Helm
	// natsToken). Optional: empty connects without authentication, for local
	// development. Never logged.
	NATSToken string
	// RuntimeConfigToken guards GET /internal/runtime-config, which hands ai/
	// the stored LLM credentials. Optional: empty disables the route (404).
	// Deliberately not DiagnosisCallbackToken, so that token cannot read it.
	RuntimeConfigToken  string
	MetricsPollInterval time.Duration
	BeylaEnabled        bool
	BeylaPodSelector    string
	BeylaNamespace      string
	BeylaPort           int
	SelfNamespace       string
	// AuthAllowSignup opens self-service sign-up (as a viewer) once the first
	// admin exists. SetupToken gates that first admin: without it set, nobody
	// can create one. AllowedOrigins are the browser origins (scheme://host)
	// the CSRF check accepts. CookieSecure marks the session cookie Secure;
	// it is on unless COOKIE_SECURE is exactly "false" (plain-HTTP dev).
	AuthAllowSignup bool
	SetupToken      string
	AllowedOrigins  []string
	CookieSecure    bool
	// OAuth sign-in. A provider is on only when both its id and secret are
	// set and OAuthRedirectBase (the web app's public base URL, e.g.
	// http://localhost:3000) is a valid http(s) URL; the API decides that, so
	// a half-configured provider is simply off. None is required.
	OAuthGitHubClientID, OAuthGitHubClientSecret string
	OAuthGoogleClientID, OAuthGoogleClientSecret string
	OAuthRedirectBase                            string
	// SettingsEncryptionKey (base64, 32 bytes) enables storing credentials
	// entered in the UI. Optional: empty leaves credential storage off.
	SettingsEncryptionKey string
	// ApprovalTTL is how long a posted Slack approval can still be decided
	// (APPROVAL_TTL, 1m to 168h, default 24h). Zero, which only a hand-built
	// Settings has, means the reconciler's own default.
	ApprovalTTL time.Duration
	// ClusterName names the row for the cluster the backend runs in.
	ClusterName string
	// TrustedProxyCIDRs lists the peer ranges whose X-Forwarded-For the rate
	// limiter believes. Empty keeps the built-in default (loopback and private
	// ranges); a non-empty list replaces it. Parsed by TrustedProxyNets.
	TrustedProxyCIDRs []string
	// LLMKeyInEnv and LangfuseSecretInEnv say whether LLM_API_KEY and
	// LANGFUSE_SECRET_KEY are present in this process's environment (the chart
	// shares one Secret with ai/). Only presence is kept, never the values:
	// the settings page uses it to report a credential's source as "env".
	LLMKeyInEnv, LangfuseSecretInEnv bool
}

// minSetupTokenLen is the shortest SETUP_TOKEN accepted: the token is the only
// thing between an internet visitor and the first admin account.
const minSetupTokenLen = 16

// The bounds of APPROVAL_TTL: long enough for a person to see the message,
// short enough that a forgotten approval cannot be run a week later by surprise.
const (
	defaultApprovalTTL = 24 * time.Hour
	minApprovalTTL     = time.Minute
	maxApprovalTTL     = 168 * time.Hour
)

var errApprovalTTLRange = errors.New("APPROVAL_TTL must be a duration between 1m and 168h, such as 24h")

// ParseApprovalTTL reads APPROVAL_TTL: a Go duration (24h, 90m) from 1m to
// 168h, 24h when empty. Anything else is an error that names the variable.
func ParseApprovalTTL(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return defaultApprovalTTL, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < minApprovalTTL || d > maxApprovalTTL {
		return 0, errApprovalTTLRange
	}
	return d, nil
}

// Load reads Settings from the process environment and fails fast — the
// caller is guaranteed either a fully-populated Settings or a process that
// has already exited via os.Exit, so nothing downstream (Postgres
// connection, HTTP server, watcher) can start against incomplete config.
func Load() Settings {
	approvalTTL, err := ParseApprovalTTL(getenv("APPROVAL_TTL", ""))
	if err != nil {
		slog.Error("invalid settings", "error", err)
		os.Exit(1)
	}
	s := Settings{
		DatabaseURL:            getenv("DATABASE_URL", ""),
		Kubeconfig:             getenv("KUBECONFIG", ""),
		Mode:                   gate.Mode(getenv("REMEDIATION_MODE", "manual")),
		VerifyTimeout:          seconds(getenv("VERIFY_TIMEOUT_SECONDS", "60")),
		CorrelationWindow:      seconds(getenv("CORRELATION_WINDOW_SECONDS", "60")),
		ApprovalTTL:            approvalTTL,
		SlackBotToken:          getenv("SLACK_BOT_TOKEN", ""),
		SlackSigningSecret:     getenv("SLACK_SIGNING_SECRET", ""),
		SlackApprovalChannel:   getenv("SLACK_APPROVAL_CHANNEL", "#sre-approvals"),
		HTTPAddr:               getenv("BACKEND_HTTP_ADDR", ":8080"),
		MCPExecuteAddr:         getenv("MCP_EXECUTE_ADDR", ":8090"),
		MCPExecuteToken:        getenv("MCP_EXECUTE_TOKEN", ""),
		MCPExecuteURL:          getenv("MCP_EXECUTE_URL", "http://localhost:8090"),
		MCPReadonlyAddr:        getenv("MCP_READONLY_ADDR", ":8091"),
		MCPReadonlyToken:       getenv("MCP_READONLY_TOKEN", ""),
		TopologyWSToken:        getenv("TOPOLOGY_WS_TOKEN", ""),
		NATSURL:                getenv("NATS_URL", ""),
		NATSToken:              getenvTrim("NATS_TOKEN"),
		DiagnosisCallbackToken: getenv("DIAGNOSIS_CALLBACK_TOKEN", ""),
		RuntimeConfigToken:     getenv("RUNTIME_CONFIG_TOKEN", ""),
		MetricsPollInterval:    seconds(getenv("METRICS_POLL_INTERVAL_SECONDS", "15")),
		BeylaEnabled:           getenv("BEYLA_ENABLED", "false") == "true",
		BeylaPodSelector:       getenv("BEYLA_POD_SELECTOR", ""),
		BeylaNamespace:         getenv("BEYLA_NAMESPACE", ""),
		BeylaPort:              atoi(getenv("BEYLA_PORT", "0")),
		// Populated via the Downward API (fieldRef: metadata.namespace) in
		// deployment-backend.yaml, not read from the release's own config —
		// this must reflect wherever this pod actually landed, not a value
		// that could drift from it. Empty (e.g. running outside the chart)
		// means "no self-namespace to exclude," which is a safe default:
		// the watcher simply doesn't filter anything.
		SelfNamespace:   getenv("POD_NAMESPACE", ""),
		AuthAllowSignup: getenv("AUTH_ALLOW_SIGNUP", "false") == "true",
		SetupToken:      getenvTrim("SETUP_TOKEN"),
		AllowedOrigins:  splitList(getenv("ALLOWED_ORIGINS", "")),
		CookieSecure:    getenv("COOKIE_SECURE", "true") != "false",

		OAuthGitHubClientID:     getenvTrim("OAUTH_GITHUB_CLIENT_ID"),
		OAuthGitHubClientSecret: getenvTrim("OAUTH_GITHUB_CLIENT_SECRET"),
		OAuthGoogleClientID:     getenvTrim("OAUTH_GOOGLE_CLIENT_ID"),
		OAuthGoogleClientSecret: getenvTrim("OAUTH_GOOGLE_CLIENT_SECRET"),
		OAuthRedirectBase:       getenvTrim("OAUTH_REDIRECT_BASE"),

		SettingsEncryptionKey: getenvTrim("SETTINGS_ENCRYPTION_KEY"),
		ClusterName:           firstNonEmpty(getenvTrim("CLUSTER_NAME"), "in-cluster"),
		TrustedProxyCIDRs:     splitList(getenv("TRUSTED_PROXY_CIDRS", "")),
		LLMKeyInEnv:           getenvTrim("LLM_API_KEY") != "",
		LangfuseSecretInEnv:   getenvTrim("LANGFUSE_SECRET_KEY") != "",
	}
	if err := s.Validate(); err != nil {
		slog.Error("invalid settings", "error", err)
		os.Exit(1)
	}
	return s
}

// Validate reports every required-but-missing field at once (Kubeconfig is
// intentionally not required — an empty value is a valid "use in-cluster
// config" signal to client-go).
func (s Settings) Validate() error {
	var missing []string
	if s.DatabaseURL == "" {
		missing = append(missing, "DATABASE_URL")
	}
	if s.SlackBotToken == "" {
		missing = append(missing, "SLACK_BOT_TOKEN")
	}
	if s.SlackSigningSecret == "" {
		missing = append(missing, "SLACK_SIGNING_SECRET")
	}
	if s.MCPExecuteToken == "" {
		missing = append(missing, "MCP_EXECUTE_TOKEN")
	}
	if s.MCPReadonlyToken == "" {
		missing = append(missing, "MCP_READONLY_TOKEN")
	}
	if s.NATSURL == "" {
		missing = append(missing, "NATS_URL")
	}
	if s.DiagnosisCallbackToken == "" {
		missing = append(missing, "DIAGNOSIS_CALLBACK_TOKEN")
	}
	if s.Mode != gate.ModeAuto && s.Mode != gate.ModeManual {
		missing = append(missing, "REMEDIATION_MODE (invalid value)")
	}
	if s.BeylaEnabled {
		if s.BeylaPodSelector == "" {
			missing = append(missing, "BEYLA_POD_SELECTOR")
		}
		if s.BeylaPort <= 0 {
			missing = append(missing, "BEYLA_PORT")
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required environment variables: %s", strings.Join(missing, ", "))
	}
	if s.ApprovalTTL != 0 && (s.ApprovalTTL < minApprovalTTL || s.ApprovalTTL > maxApprovalTTL) {
		return errApprovalTTLRange
	}
	if s.SetupToken != "" && len(s.SetupToken) < minSetupTokenLen {
		return fmt.Errorf("SETUP_TOKEN must be at least %d characters (or unset it to have the backend generate one)", minSetupTokenLen)
	}
	if _, err := s.TrustedProxyNets(); err != nil {
		return err
	}
	return nil
}

// TrustedProxyNets parses TrustedProxyCIDRs. An empty list yields nil, which
// auth.ClientIPTrusting reads as "use the loopback/private default".
func (s Settings) TrustedProxyNets() ([]*net.IPNet, error) {
	var nets []*net.IPNet
	for _, c := range s.TrustedProxyCIDRs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			return nil, fmt.Errorf("TRUSTED_PROXY_CIDRS: %q is not a CIDR such as 10.0.0.0/8", c)
		}
		nets = append(nets, n)
	}
	return nets, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// getenvTrim is getenv with surrounding whitespace removed and no fallback:
// a pasted client secret with a trailing newline would otherwise never match.
func getenvTrim(key string) string { return strings.TrimSpace(os.Getenv(key)) }

// splitList splits a comma-separated value, trimming each entry and dropping
// empty ones, so "a, ,b," yields [a b].
func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func seconds(s string) time.Duration {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 60 * time.Second
	}
	return time.Duration(n) * time.Second
}

func atoi(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}
