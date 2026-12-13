package settingsvc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"sre-platform/backend/internal/secretbox"
	"sre-platform/backend/internal/store"
)

// ErrCredentialsDisabled is returned when no encryption key is configured:
// nothing is stored or read from the credentials table.
var ErrCredentialsDisabled = errors.New("settingsvc: credential storage is not configured")

// Credential names. They are also the AAD that binds each ciphertext to its
// row, so renaming one orphans stored values.
const (
	CredLLMKey             = "llm_api_key"
	CredSlackBotToken      = "slack_bot_token"
	CredSlackSigningSecret = "slack_signing_secret"
	CredLangfuseSecretKey  = "langfuse_secret_key"
)

// Where a secret's effective value comes from.
const (
	SourceStored = "stored"
	SourceEnv    = "env"
	SourceNone   = "none"
)

// SecretStatus is everything the API may say about a secret. There is no
// field that could hold the value or the ciphertext.
type SecretStatus struct {
	Set    bool   `json:"set"`
	Last4  string `json:"last4"`
	Source string `json:"source"`
}

type LLMStatus struct {
	Provider string       `json:"provider"`
	Model    string       `json:"model"`
	Key      SecretStatus `json:"key"`
}

type SlackStatus struct {
	Channel       string       `json:"channel"`
	BotToken      SecretStatus `json:"bot_token"`
	SigningSecret SecretStatus `json:"signing_secret"`
}

type LangfuseStatus struct {
	Host      string       `json:"host"`
	PublicKey string       `json:"public_key"`
	SecretKey SecretStatus `json:"secret_key"`
}

type CredentialsSettings struct {
	StorageEnabled bool           `json:"storage_enabled"`
	LLM            LLMStatus      `json:"llm"`
	Slack          SlackStatus    `json:"slack"`
	Langfuse       LangfuseStatus `json:"langfuse"`
}

// SecretUpdate is one secret in a partial update. The zero value leaves the
// secret unchanged; Clear deletes it; Set replaces it with Value (Value is
// ignored unless Set). Every way of printing or encoding one omits Value, so
// an accidental log or JSON dump of an update cannot leak it.
type SecretUpdate struct {
	Set   bool
	Clear bool
	Value string
}

func (SecretUpdate) String() string   { return "SecretUpdate{redacted}" }
func (SecretUpdate) GoString() string { return "SecretUpdate{redacted}" }

// LogValue keeps slog from reflecting over the struct.
func (SecretUpdate) LogValue() slog.Value { return slog.StringValue("[redacted]") }

// MarshalJSON reports what the update does, never the value.
func (u SecretUpdate) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Set   bool `json:"set"`
		Clear bool `json:"clear"`
	}{u.Set, u.Clear})
}

// String, GoString, LogValue and MarshalJSON redact the token and signing
// secret; the channel is not secret and stays visible.
func (e SlackEnv) String() string {
	return "SlackEnv{Token:[redacted] SigningSecret:[redacted] Channel:" + e.Channel + "}"
}
func (e SlackEnv) GoString() string     { return e.String() }
func (e SlackEnv) LogValue() slog.Value { return slog.StringValue(e.String()) }
func (e SlackEnv) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Token         string `json:"token"`
		SigningSecret string `json:"signing_secret"`
		Channel       string `json:"channel"`
	}{"[redacted]", "[redacted]", e.Channel})
}

// secretText holds a secret where fmt and encoding/json cannot reach it: the
// value lives in a closure, which reflection prints as an address. Used for
// secrets held in unexported fields, whose String methods fmt would ignore.
type secretText struct{ reveal func() string }

func newSecretText(v string) secretText { return secretText{reveal: func() string { return v }} }

func (t secretText) get() string {
	if t.reveal == nil {
		return ""
	}
	return t.reveal()
}

func (secretText) String() string   { return "[redacted]" }
func (secretText) GoString() string { return "secretText{redacted}" }

// CredentialsUpdate is a partial update: nil non-secret fields and zero
// SecretUpdates are left alone. An empty (non-nil) non-secret string clears
// that field (provider excepted: it must be one of the known providers).
type CredentialsUpdate struct {
	LLM      LLMUpdate
	Slack    SlackUpdate
	Langfuse LangfuseUpdate
}

type LLMUpdate struct {
	Provider, Model *string
	Key             SecretUpdate
}

type SlackUpdate struct {
	Channel                 *string
	BotToken, SigningSecret SecretUpdate
}

type LangfuseUpdate struct {
	Host, PublicKey *string
	SecretKey       SecretUpdate
}

// publicValue is the non-secret credential configuration, stored as JSON
// under app_settings "credentials_public".
type publicValue struct {
	LLMProvider       string `json:"llm_provider"`
	LLMModel          string `json:"llm_model"`
	SlackChannel      string `json:"slack_channel"`
	LangfuseHost      string `json:"langfuse_host"`
	LangfusePublicKey string `json:"langfuse_public_key"`
}

type secretField struct {
	field  string // wire name, also what the audit entry records
	cred   string // credential row name
	update SecretUpdate
}

func secretFields(in CredentialsUpdate) []secretField {
	return []secretField{
		{"llm.key", CredLLMKey, in.LLM.Key},
		{"slack.bot_token", CredSlackBotToken, in.Slack.BotToken},
		{"slack.signing_secret", CredSlackSigningSecret, in.Slack.SigningSecret},
		{"langfuse.secret_key", CredLangfuseSecretKey, in.Langfuse.SecretKey},
	}
}

func (s *Service) loadPublic(ctx context.Context) (publicValue, error) {
	raw, found, err := s.getSetting(ctx, keyCredentialsPublic)
	if err != nil || !found {
		return publicValue{}, err
	}
	return decodePublic(raw), nil
}

func decodePublic(raw json.RawMessage) publicValue {
	if len(raw) == 0 {
		return publicValue{}
	}
	var v publicValue
	if err := json.Unmarshal(raw, &v); err != nil {
		slog.Error("ignoring corrupt stored setting", "key", keyCredentialsPublic, "error", err)
		return publicValue{}
	}
	return v
}

func (s *Service) readCredentialSnapshot(ctx context.Context, names ...string) (publicValue, map[string]store.Credential, error) {
	if st, ok := s.st.(store.CredentialSnapshots); ok {
		raw, credentials, err := st.ReadCredentialSnapshot(ctx, keyCredentialsPublic, names)
		if err != nil {
			return publicValue{}, nil, fmt.Errorf("settingsvc: read credential snapshot: %w", err)
		}
		return decodePublic(raw), credentials, nil
	}
	pub, err := s.loadPublic(ctx)
	if err != nil {
		return publicValue{}, nil, err
	}
	credentials := make(map[string]store.Credential, len(names))
	for _, name := range names {
		credential, found, err := s.st.GetCredential(ctx, name)
		if err != nil {
			return publicValue{}, nil, fmt.Errorf("settingsvc: read %s: %w", name, err)
		}
		if found {
			credentials[name] = credential
		}
	}
	return pub, credentials, nil
}

// CredentialsStatus reports what is configured and where it comes from. With
// storage disabled nothing is read from the store, so only env-provided values
// show.
func (s *Service) CredentialsStatus(ctx context.Context) (CredentialsSettings, error) {
	var (
		pub   publicValue
		metas = map[string]store.CredentialMeta{}
	)
	if s.box != nil {
		list, err := s.st.ListCredentialMeta(ctx)
		if err != nil {
			return CredentialsSettings{}, fmt.Errorf("settingsvc: list credentials: %w", err)
		}
		for _, m := range list {
			metas[m.Name] = m
		}
		if pub, err = s.loadPublic(ctx); err != nil {
			return CredentialsSettings{}, err
		}
	}
	channel := pub.SlackChannel
	if channel == "" {
		channel = s.env.SlackChannel
	}
	return CredentialsSettings{
		StorageEnabled: s.box != nil,
		LLM: LLMStatus{
			Provider: pub.LLMProvider, Model: pub.LLMModel,
			Key: secretStatus(metas, CredLLMKey, s.env.LLMKey),
		},
		Slack: SlackStatus{
			Channel:       channel,
			BotToken:      secretStatus(metas, CredSlackBotToken, s.env.SlackBotToken),
			SigningSecret: secretStatus(metas, CredSlackSigningSecret, s.env.SlackSigningSecret),
		},
		Langfuse: LangfuseStatus{
			Host: pub.LangfuseHost, PublicKey: pub.LangfusePublicKey,
			SecretKey: secretStatus(metas, CredLangfuseSecretKey, s.env.LangfuseSecret),
		},
	}, nil
}

func secretStatus(metas map[string]store.CredentialMeta, name string, inEnv bool) SecretStatus {
	if m, ok := metas[name]; ok {
		return SecretStatus{Set: true, Last4: m.Last4, Source: SourceStored}
	}
	if inEnv {
		return SecretStatus{Set: true, Source: SourceEnv}
	}
	return SecretStatus{Source: SourceNone}
}

// UpdateCredentials applies a partial update. It is all-or-nothing: input is
// validated up front, writes are undone if any later write or the audit entry
// fails, and the Slack listener is told only after everything succeeded. The
// audit entry records field names only.
func (s *Service) UpdateCredentials(ctx context.Context, actorUserID string, in CredentialsUpdate) error {
	if s.box == nil {
		return ErrCredentialsDisabled
	}
	if err := validateCredentialsUpdate(in); err != nil {
		return err
	}
	notice, err := s.applyCredentials(ctx, actorUserID, in)
	if err != nil {
		return err
	}
	if notice != nil {
		s.deliverSlack(*notice)
	}
	return nil
}

// slackNotice is the Slack state as of one committed update.
type slackNotice struct {
	seq                           uint64
	token, signingSecret, channel string
}

// applyCredentials does everything that needs the writer lock. When the update
// changed a Slack field and a listener is registered it also reads the
// effective Slack values back, still under the lock and on a context detached
// from the request. The listener sees committed values even if the client
// disconnects after the commit.
func (s *Service) applyCredentials(ctx context.Context, actor string, in CredentialsUpdate) (*slackNotice, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var fields []string
	if st, ok := s.st.(store.CredentialSnapshots); ok {
		if err := st.UpdateCredentialSnapshot(ctx, func(txCtx context.Context) error {
			var err error
			fields, err = s.persistCredentials(txCtx, actor, in, false)
			return err
		}); err != nil {
			return nil, err
		}
	} else {
		var err error
		fields, err = s.persistCredentials(ctx, actor, in, true)
		if err != nil {
			return nil, err
		}
	}
	slackChanged := false
	for _, f := range fields {
		if strings.HasPrefix(f, "slack.") {
			slackChanged = true
		}
	}
	if !slackChanged || !s.hasListener() {
		return nil, nil
	}
	dctx, cancel := detach(ctx)
	defer cancel()
	token, signingSecret, channel, err := s.SlackEffective(dctx)
	if err != nil {
		slog.Error("slack credentials changed but could not be read back; listener not notified", "error", err)
		return nil, nil
	}
	s.slackSeq++
	return &slackNotice{seq: s.slackSeq, token: token, signingSecret: signingSecret, channel: channel}, nil
}

func (s *Service) persistCredentials(ctx context.Context, actor string, in CredentialsUpdate, compensate bool) ([]string, error) {
	cur, err := s.loadPublic(ctx)
	if err != nil {
		return nil, err
	}
	next := cur
	var changed []string
	setText := func(field string, dst *string, v *string) {
		if v != nil && *v != *dst {
			*dst = *v
			changed = append(changed, field)
		}
	}
	setText("llm.provider", &next.LLMProvider, in.LLM.Provider)
	setText("llm.model", &next.LLMModel, in.LLM.Model)
	setText("slack.channel", &next.SlackChannel, in.Slack.Channel)
	setText("langfuse.host", &next.LangfuseHost, in.Langfuse.Host)
	setText("langfuse.public_key", &next.LangfusePublicKey, in.Langfuse.PublicKey)

	// A secret belongs to the place it was entered for. ai/ applies the stored
	// overlay whenever a secret is stored, so moving the provider (or the
	// Langfuse host) and leaving the old secret would send it to the new place.
	// Such a secret is cleared unless this update brings a new one. A destination
	// moves whenever its value after this update differs from the stored one,
	// the empty value included: "" means the environment's destination, and a
	// secret saved while none was stored was entered for that one. So stored-empty
	// to a value, and a value back to "", both move it. An update that repeats the
	// stored value, or leaves the field out, does not.
	movedBy := map[string]string{} // secret field -> the setting whose change clears it
	if next.LLMProvider != cur.LLMProvider {
		movedBy["llm.key"] = "llm.provider"
	}
	if next.LangfuseHost != cur.LangfuseHost {
		movedBy["langfuse.secret_key"] = "langfuse.host"
	}

	var undo undoLog
	var restore *undoLog
	if compensate {
		restore = &undo
	}
	if next != cur {
		if err := s.putSetting(ctx, restore, keyCredentialsPublic, next, actor); err != nil {
			return nil, undo.fail(ctx, "credentials update", err)
		}
	}
	autoCleared := map[string]string{} // secret field -> setting, for the audit entry
	for _, f := range secretFields(in) {
		cause, moved := movedBy[f.field]
		auto := moved && !f.update.Set && !f.update.Clear
		if auto {
			f.update = SecretUpdate{Clear: true}
		}
		did, err := s.applySecret(ctx, restore, actor, f)
		if err != nil {
			return nil, undo.fail(ctx, "credentials update", err)
		}
		if did {
			changed = append(changed, f.field)
			if auto {
				autoCleared[f.field] = cause
			}
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	sort.Strings(changed)
	detail := map[string]any{"fields": changed}
	if len(autoCleared) > 0 {
		// Names only: which saved secret went, and which setting's change took it.
		detail["cleared_because_changed"] = autoCleared
	}
	if err := s.commit(ctx, undo, actor, "settings_credentials_updated", detail); err != nil {
		return nil, err
	}

	return changed, nil
}

// applySecret reports whether it changed anything. Errors name the credential,
// never its value. The restore is registered before the write is issued (see
// putSetting) and is idempotent.
func (s *Service) applySecret(ctx context.Context, undo *undoLog, actor string, f secretField) (bool, error) {
	if !f.update.Set && !f.update.Clear {
		return false, nil
	}
	if undo != nil || f.update.Clear {
		prev, found, err := s.st.GetCredential(ctx, f.cred)
		if err != nil {
			return false, fmt.Errorf("settingsvc: read %s: %w", f.cred, err)
		}
		if f.update.Clear && !found {
			return false, nil
		}
		if undo != nil {
			undo.add(func(ctx context.Context) error {
				if !found {
					return s.st.DeleteCredential(ctx, f.cred)
				}
				// The original updated_by is not recoverable from CredentialMeta.
				return s.st.PutCredential(ctx, f.cred, prev.Ciphertext, prev.Nonce, prev.KeyVersion, prev.Last4, "")
			})
		}
	}
	if f.update.Clear {
		if err := s.st.DeleteCredential(ctx, f.cred); err != nil {
			return false, fmt.Errorf("settingsvc: delete %s: %w", f.cred, err)
		}
		return true, nil
	}
	ct, nonce, ver, err := s.box.Seal(f.cred, []byte(f.update.Value))
	if err != nil {
		return false, fmt.Errorf("settingsvc: encrypt %s: %w", f.cred, err)
	}
	if err := s.st.PutCredential(ctx, f.cred, ct, nonce, ver, secretbox.Last4(f.update.Value), actor); err != nil {
		return false, fmt.Errorf("settingsvc: store %s: %w", f.cred, err)
	}
	return true, nil
}

// SlackEffective returns the Slack values in force: each stored value if set,
// else its env fallback. On error it returns no values at all. The
// PostgreSQL read uses a snapshot, and the listener's read on other stores
// stays under the service's writer lock.
func (s *Service) SlackEffective(ctx context.Context) (token, signingSecret, channel string, err error) {
	token, signingSecret, channel = s.slackToken.get(), s.slackSigning.get(), s.slackChannel
	if s.box == nil {
		return token, signingSecret, channel, nil
	}
	pub, credentials, err := s.readCredentialSnapshot(ctx, CredSlackBotToken, CredSlackSigningSecret)
	if err != nil {
		return "", "", "", err
	}
	for _, field := range []struct {
		name string
		dest *string
	}{{CredSlackBotToken, &token}, {CredSlackSigningSecret, &signingSecret}} {
		if c, ok := credentials[field.name]; ok {
			plain, err := s.box.Open(field.name, c.Ciphertext, c.Nonce, c.KeyVersion)
			if err != nil {
				return "", "", "", fmt.Errorf("settingsvc: stored credential %s is unreadable: %w", field.name, err)
			}
			*field.dest = string(plain)
		}
	}
	if pub.SlackChannel != "" {
		channel = pub.SlackChannel
	}
	return token, signingSecret, channel, nil
}

// SetSlackListener registers fn to be called after a successful change to any
// Slack credential field, with the effective values as of that change. nil
// unregisters.
//
// Deliveries are ordered: they follow commit order, and a delivery that has
// been overtaken by a later commit is dropped, because the later one carries
// newer state. The listener runs synchronously on the writer's goroutine after
// the writer lock is released, but under a dedicated delivery lock, so it may
// call other service methods but must not itself change Slack credentials
// (that would wait on its own delivery).
func (s *Service) SetSlackListener(fn func(token, signingSecret, channel string)) {
	s.listenerMu.Lock()
	defer s.listenerMu.Unlock()
	s.listener = fn
}

func (s *Service) hasListener() bool {
	s.listenerMu.RLock()
	defer s.listenerMu.RUnlock()
	return s.listener != nil
}

func (s *Service) deliverSlack(n slackNotice) {
	s.notifyMu.Lock()
	defer s.notifyMu.Unlock()
	if n.seq <= s.slackDelivered {
		return // a later commit already delivered newer values
	}
	s.slackDelivered = n.seq
	s.listenerMu.RLock()
	fn := s.listener
	s.listenerMu.RUnlock()
	if fn != nil {
		fn(n.token, n.signingSecret, n.channel)
	}
}
