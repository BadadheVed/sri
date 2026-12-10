package settingsvc

import (
	"context"
	"fmt"
	"log/slog"
)

// RuntimeConfig is what ai/ is told to run with. It carries stored values
// only: a field that is not stored is the empty string, which tells ai/ to use
// its own environment. EnabledReadTools and EnabledActions are never nil, so an
// explicit "none" encodes as [] and ai/ can tell it apart from a failed fetch.
//
// This is the one type that holds a decrypted secret, and it is sent only by
// the runtime-config endpoint. Every way of printing one redacts the secrets;
// JSON is deliberately not redacted because that is the response.
type RuntimeConfig struct {
	LLM              LLMRuntime      `json:"llm"`
	Langfuse         LangfuseRuntime `json:"langfuse"`
	EnabledReadTools []string        `json:"enabled_read_tools"`
	EnabledActions   []string        `json:"enabled_actions"`
}

type LLMRuntime struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	APIKey   string `json:"api_key"`
}

type LangfuseRuntime struct {
	Host      string `json:"host"`
	PublicKey string `json:"public_key"`
	SecretKey string `json:"secret_key"`
}

func (c RuntimeConfig) String() string {
	return fmt.Sprintf("RuntimeConfig{LLM:%s Langfuse:%s EnabledReadTools:%v EnabledActions:%v}", c.LLM, c.Langfuse, c.EnabledReadTools, c.EnabledActions)
}
func (c RuntimeConfig) GoString() string     { return c.String() }
func (c RuntimeConfig) LogValue() slog.Value { return slog.StringValue(c.String()) }

func (l LLMRuntime) String() string {
	return fmt.Sprintf("LLMRuntime{Provider:%s Model:%s APIKey:[redacted]}", l.Provider, l.Model)
}
func (l LLMRuntime) GoString() string     { return l.String() }
func (l LLMRuntime) LogValue() slog.Value { return slog.StringValue(l.String()) }

func (l LangfuseRuntime) String() string {
	return fmt.Sprintf("LangfuseRuntime{Host:%s PublicKey:%s SecretKey:[redacted]}", l.Host, l.PublicKey)
}
func (l LangfuseRuntime) GoString() string     { return l.String() }
func (l LangfuseRuntime) LogValue() slog.Value { return slog.StringValue(l.String()) }

// RuntimeConfig reads the stored LLM and Langfuse settings and the enabled
// read tools and remediation actions. Unlike CredentialsStatus it never falls back to the environment:
// the service in the other pod owns its own env and applies it to the empty
// fields. With storage disabled nothing is read from the credentials, so those
// fields are empty.
//
// A stored secret that will not decrypt (key rotated, row moved) comes back
// empty and is logged by credential name only, so one bad row does not take the
// other fields away. A store failure is an error and returns nothing.
func (s *Service) RuntimeConfig(ctx context.Context) (RuntimeConfig, error) {
	st, err := s.load(ctx)
	if err != nil {
		return RuntimeConfig{}, err
	}
	rc := RuntimeConfig{
		EnabledReadTools: append([]string{}, st.readTools...),
		EnabledActions:   append([]string{}, st.actions...),
	}
	if s.box == nil {
		return rc, nil
	}
	pub, err := s.loadPublic(ctx)
	if err != nil {
		return RuntimeConfig{}, err
	}
	rc.LLM.Provider, rc.LLM.Model = pub.LLMProvider, pub.LLMModel
	rc.Langfuse.Host, rc.Langfuse.PublicKey = pub.LangfuseHost, pub.LangfusePublicKey

	if rc.LLM.APIKey, err = s.openForRuntime(ctx, CredLLMKey); err != nil {
		return RuntimeConfig{}, err
	}
	if rc.Langfuse.SecretKey, err = s.openForRuntime(ctx, CredLangfuseSecretKey); err != nil {
		return RuntimeConfig{}, err
	}
	return rc, nil
}

// openForRuntime returns a stored secret, or "" when none is stored or it is
// unreadable. Only a store failure is an error.
func (s *Service) openForRuntime(ctx context.Context, name string) (string, error) {
	c, found, err := s.st.GetCredential(ctx, name)
	if err != nil {
		return "", fmt.Errorf("settingsvc: read %s: %w", name, err)
	}
	if !found {
		return "", nil
	}
	plain, err := s.box.Open(name, c.Ciphertext, c.Nonce, c.KeyVersion)
	if err != nil {
		slog.Error("stored credential is unreadable; sending it empty in the runtime config", "credential", name, "error", err)
		return "", nil
	}
	return string(plain), nil
}
