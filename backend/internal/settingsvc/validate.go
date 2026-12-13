package settingsvc

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/policy"
)

// ErrInvalid marks input the caller got wrong. Errors that wrap it also carry
// a *ValidationError the API layer can surface as a 400.
var ErrInvalid = errors.New("settingsvc: invalid input")

// ValidationError names the offending field (using the wire name) and says
// what is wrong. Messages never contain secret input; user-supplied names
// that are echoed are truncated.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string { return e.Field + ": " + e.Message }

// Unwrap lets errors.Is(err, ErrInvalid) match.
func (e *ValidationError) Unwrap() error { return ErrInvalid }

func invalid(field, format string, args ...any) error {
	return &ValidationError{Field: field, Message: fmt.Sprintf(format, args...)}
}

const (
	minMaxAuto = 1
	maxMaxAuto = 20

	minSecretLen = 8
	maxSecretLen = 512

	maxModelLen     = 100
	maxChannelLen   = 100 // upper bound for anything that is not a #name
	maxPublicKeyLen = 256
	maxHostLen      = 512

	slackBotTokenPrefix = "xoxb-"
)

// readTools is the fixed vocabulary of read-only diagnosis tools an operator
// can switch off; all are on by default.
//
// Every tool mcp-readonly-server registers must be listed here: ai/ keeps only
// the tools named in the stored list, so a tool missing from it is silently
// unavailable to the chat and the investigation.
var readTools = []string{
	"get_pod_logs", "get_pod_events", "describe_pod", "describe_deployment", "describe_cronjob", "list_pull_secret_candidates",
	"cluster_overview", "list_namespaces", "list_pods", "list_deployments", "list_nodes",
}

// ReadTools returns the switchable read tools in display order, as a new slice.
func ReadTools() []string { return append([]string(nil), readTools...) }

var llmProviders = []string{"anthropic", "openai", "openrouter", "google"}

func validateRemediation(in RemediationInput) error {
	// Exact match on purpose: "Auto" or " auto" is a typo, not consent to
	// act unattended.
	if in.Mode != string(gate.ModeAuto) && in.Mode != string(gate.ModeManual) {
		return invalid("mode", `must be "auto" or "manual"`)
	}
	if in.MaxAutoRemediations < minMaxAuto || in.MaxAutoRemediations > maxMaxAuto {
		return invalid("max_auto_remediations", "must be between %d and %d", minMaxAuto, maxMaxAuto)
	}
	return nil
}

// validateNames checks every name is in known and returns them de-duplicated
// in the order of known (so storage and audit diffs are canonical).
func validateNames(field, noun string, names, known []string) ([]string, error) {
	want := make(map[string]bool, len(names))
	for _, n := range names {
		if !contains(known, n) {
			if gate.IsInSafetyFloor(n) {
				return nil, invalid(field, "%s is on the safety floor and cannot be enabled", quote(n))
			}
			return nil, invalid(field, "unknown %s %s", noun, quote(n))
		}
		want[n] = true
	}
	out := make([]string, 0, len(want))
	for _, k := range known {
		if want[k] {
			out = append(out, k)
		}
	}
	return out, nil
}

func validateActionNames(names []string) ([]string, error) {
	return validateNames("enabled_actions", "action", names, policy.RemediationActions())
}

func validateReadToolNames(names []string) ([]string, error) {
	return validateNames("enabled_read_tools", "read tool", names, readTools)
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// quote renders user-supplied text for an error message: bounded, escaped.
func quote(s string) string {
	const limit = 64
	if utf8.RuneCountInString(s) > limit {
		s = string([]rune(s)[:limit]) + "..."
	}
	return fmt.Sprintf("%q", s)
}

// invisibleRunes are characters that render as nothing (or reorder text) but
// are not all in category Cf: Hangul and halfwidth fillers are letters, the
// braille blank is a symbol. A pasted value containing one looks right and is
// wrong, and two different values can look identical in the UI.
func invisible(r rune) bool {
	switch r {
	case '\u00ad', '\u115f', '\u1160', '\u180e', '\u2800', '\u3164', '\uffa0', '\ufeff':
		return true
	}
	return unicode.Is(unicode.Cf, r) // zero-width, bidi controls, word joiner, BOM, ...
}

// bareToken reports whether s is valid UTF-8 with no whitespace, control,
// format (zero-width, bidi) or other invisible characters.
func bareToken(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) || invisible(r) {
			return false
		}
	}
	return true
}

// validateSecret never includes the value in its message.
func validateSecret(field, credName string, v string) error {
	n := utf8.RuneCountInString(v)
	if n < minSecretLen || n > maxSecretLen {
		return invalid(field, "must be %d to %d characters", minSecretLen, maxSecretLen)
	}
	if !bareToken(v) {
		return invalid(field, "must not contain whitespace, control or invisible characters")
	}
	if credName == CredSlackBotToken && !strings.HasPrefix(v, slackBotTokenPrefix) {
		return invalid(field, "must start with %s", slackBotTokenPrefix)
	}
	return nil
}

func validateSecretUpdate(field, credName string, u SecretUpdate) error {
	if u.Set && u.Clear {
		return invalid(field, "cannot be set and cleared in the same request")
	}
	if u.Set {
		return validateSecret(field, credName, u.Value)
	}
	return nil
}

func validateProvider(v string) error {
	if !contains(llmProviders, v) {
		return invalid("llm.provider", "must be one of %s", strings.Join(llmProviders, ", "))
	}
	return nil
}

// validateBareText covers the optional short text fields; "" clears them.
func validateBareText(field, v string, max int) error {
	if utf8.RuneCountInString(v) > max {
		return invalid(field, "must be at most %d characters", max)
	}
	if !bareToken(v) {
		return invalid(field, "must not contain whitespace, control or invisible characters")
	}
	return nil
}

var (
	slackChannelName = regexp.MustCompile(`^#[a-z0-9._-]{1,80}$`)
	slackChannelID   = regexp.MustCompile(`^[CGD][A-Z0-9]{8,}$`)
)

// validateChannel accepts a #name or a Slack conversation ID; "" clears it.
func validateChannel(v string) error {
	if v == "" {
		return nil
	}
	if utf8.RuneCountInString(v) > maxChannelLen || (!slackChannelName.MatchString(v) && !slackChannelID.MatchString(v)) {
		return invalid("slack.channel", "must be a channel name such as #sre-approvals (lowercase letters, digits, . _ -, up to 80) or a Slack channel ID such as C0123456789")
	}
	return nil
}

func validateHost(v string) error {
	if v == "" {
		return nil
	}
	const hint = "must be an http or https URL such as https://cloud.langfuse.com"
	if utf8.RuneCountInString(v) > maxHostLen {
		return invalid("langfuse.host", "must be at most %d characters", maxHostLen)
	}
	if !bareToken(v) {
		return invalid("langfuse.host", "must not contain whitespace, control or invisible characters")
	}
	// A query string or fragment can carry a token and would be shown back in
	// plain text; checked on the raw string so a bare "?" or "#" is caught too.
	if strings.ContainsAny(v, "?#") {
		return invalid("langfuse.host", "must not contain a query string or fragment")
	}
	u, err := url.Parse(v)
	// Hostname, not Host: "https://:3000" has a Host but no host name.
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return invalid("langfuse.host", hint)
	}
	// The host is shown back in plain text, so it must not carry credentials.
	if u.User != nil {
		return invalid("langfuse.host", "must not contain a username or password")
	}
	return nil
}

func validateCredentialsUpdate(in CredentialsUpdate) error {
	if in.LLM.Provider != nil {
		if err := validateProvider(*in.LLM.Provider); err != nil {
			return err
		}
	}
	if in.LLM.Model != nil {
		if err := validateBareText("llm.model", *in.LLM.Model, maxModelLen); err != nil {
			return err
		}
	}
	if in.Slack.Channel != nil {
		if err := validateChannel(*in.Slack.Channel); err != nil {
			return err
		}
	}
	if in.Langfuse.Host != nil {
		if err := validateHost(*in.Langfuse.Host); err != nil {
			return err
		}
	}
	if in.Langfuse.PublicKey != nil {
		if err := validateBareText("langfuse.public_key", *in.Langfuse.PublicKey, maxPublicKeyLen); err != nil {
			return err
		}
	}
	for _, s := range secretFields(in) {
		if err := validateSecretUpdate(s.field, s.cred, s.update); err != nil {
			return err
		}
	}
	return nil
}
