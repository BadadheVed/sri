// Package settingsvc is the service layer behind the settings endpoints:
// remediation mode, per-action permissions and credentials. It validates,
// persists, audits, and swaps the runtime policy held by policy.Holder.
//
// Ordering for every write: validate, persist, audit, then publish (swap the
// holder / notify the Slack listener). If persisting or auditing fails, what
// was written is put back and nothing is published, so the database, the
// running policy and the audit log never disagree. The restore for each write
// is registered before the write is issued, so a write that errors after it
// committed is undone too. PostgreSQL credential updates use a database
// transaction, and runtime credential reads use a consistent snapshot. A
// stored policy value that exists but is unreadable fails closed rather
// than falling back to the (possibly looser) env defaults.
package settingsvc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/policy"
	"sre-platform/backend/internal/secretbox"
	"sre-platform/backend/internal/store"
)

// Keys in app_settings.
const (
	keyRemediation       = "remediation"
	keyPermissions       = "permissions"
	keyCredentialsPublic = "credentials_public"
)

// detachedTimeout bounds work that must finish even if the request is
// cancelled: compensating writes (so a client that hangs up mid-write cannot
// leave a half-applied change behind) and the read-back of the Slack values
// to hand to the listener after a commit.
const detachedTimeout = 5 * time.Second

// detach returns a context that keeps ctx's values but not its cancellation.
func detach(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), detachedTimeout)
}

// Defaults are the initial values from the environment, used until an admin
// stores something.
type Defaults struct {
	Mode    gate.Mode
	MaxAuto int
}

// EnvPresence says which secrets exist in the environment, so the status can
// report source "env". SlackChannel is the env fallback channel.
// RuntimeConfigToken says RUNTIME_CONFIG_TOKEN is set: only then does the
// backend serve /internal/runtime-config, the one way ai/ learns which read
// tools an admin switched off.
type EnvPresence struct {
	LLMKey, SlackBotToken, SlackSigningSecret, LangfuseSecret, RuntimeConfigToken bool
	SlackChannel                                                                  string
}

// SlackEnv carries the environment values SlackEffective falls back to.
type SlackEnv struct{ Token, SigningSecret, Channel string }

type Service struct {
	st     store.SettingsStore
	box    *secretbox.Box // nil: credential storage disabled
	holder *policy.Holder

	defaults Defaults
	env      EnvPresence
	// The env Slack secrets are held as secretText: fmt prints unexported
	// fields by reflection and would otherwise show them in a %+v of the
	// Service.
	slackToken, slackSigning secretText
	slackChannel             string

	mu       sync.RWMutex // serialises writers and policy loads, protects fallback credential snapshots
	slackSeq uint64       // commit number of the latest Slack change; guarded by mu

	listenerMu sync.RWMutex
	listener   func(token, signingSecret, channel string)

	notifyMu       sync.Mutex // serialises listener deliveries; guards slackDelivered
	slackDelivered uint64     // highest slackSeq delivered so far
}

// New builds the service. A nil box disables credential storage. slackEnv is
// optional in the signature but should be passed whenever env provides Slack
// values: it is what SlackEffective falls back to, and a non-empty value there
// also counts as env presence for the status.
func New(st store.SettingsStore, box *secretbox.Box, holder *policy.Holder, d Defaults, env EnvPresence, slackEnv ...SlackEnv) *Service {
	if holder == nil {
		holder = policy.NewHolder(policy.FailClosed())
	}
	// Defaults are fail-closed: anything but a valid mode is manual, and an
	// out-of-range cap becomes the standard 5.
	if d.Mode != gate.ModeAuto && d.Mode != gate.ModeManual {
		d.Mode = gate.ModeManual
	}
	if d.MaxAuto < minMaxAuto || d.MaxAuto > maxMaxAuto {
		d.MaxAuto = policy.DefaultMaxAuto
	}
	var se SlackEnv
	if len(slackEnv) > 0 {
		se = slackEnv[0]
	}
	if se.Channel == "" {
		se.Channel = env.SlackChannel
	}
	env.SlackChannel = se.Channel
	env.SlackBotToken = env.SlackBotToken || se.Token != ""
	env.SlackSigningSecret = env.SlackSigningSecret || se.SigningSecret != ""

	return &Service{
		st: st, box: box, holder: holder, defaults: d, env: env,
		slackToken: newSecretText(se.Token), slackSigning: newSecretText(se.SigningSecret), slackChannel: se.Channel,
	}
}

// --- stored shapes -----------------------------------------------------------

type remediationValue struct {
	Mode                string `json:"mode"`
	MaxAutoRemediations int    `json:"max_auto_remediations"`
}

type permissionsValue struct {
	// Pointers so a missing or null list is detected as invalid rather than
	// read as "everything off".
	EnabledActions   *[]string `json:"enabled_actions"`
	EnabledReadTools *[]string `json:"enabled_read_tools"`
}

// state is the effective settings: stored values over defaults.
type state struct {
	remediation    remediationValue
	remediationSet bool
	actions        []string // enabled remediation actions, canonical order
	readTools      []string // enabled read tools, canonical order
}

func (st state) policy() policy.Policy {
	return policy.New(gate.Mode(st.remediation.Mode), st.remediation.MaxAutoRemediations, st.actions)
}

// getSetting treats a stored JSON null as "not set": that is how a rollback
// removes a key the store has no delete for.
func (s *Service) getSetting(ctx context.Context, key string) (json.RawMessage, bool, error) {
	raw, found, err := s.st.GetSetting(ctx, key)
	if err != nil {
		return nil, false, fmt.Errorf("settingsvc: read %s: %w", key, err)
	}
	if !found || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, false, nil
	}
	return raw, true, nil
}

// load reads the effective settings. An ABSENT row (or the null placeholder
// a rollback leaves) uses the env defaults. A row that exists but is corrupt
// or invalid FAILS CLOSED instead, because the defaults may be looser than
// what an admin had stored (R14): remediation becomes manual with the default
// cap, permissions become "no remediation action enabled" (read tools stay
// on), and the problem is logged. Only a store failure is an error.
func (s *Service) load(ctx context.Context) (state, error) {
	st := state{
		remediation: remediationValue{Mode: string(s.defaults.Mode), MaxAutoRemediations: s.defaults.MaxAuto},
		actions:     policy.RemediationActions(),
		readTools:   ReadTools(),
	}

	raw, found, err := s.getSetting(ctx, keyRemediation)
	if err != nil {
		return state{}, err
	}
	if found {
		// Reported as stored: a row exists, and what is enforced comes from it.
		st.remediationSet = true
		var v remediationValue
		if err := json.Unmarshal(raw, &v); err != nil {
			slog.Error("stored setting is corrupt; failing closed (manual mode)", "key", keyRemediation, "error", err)
			st.remediation = s.failClosedRemediation()
		} else if err := validateRemediation(RemediationInput{Mode: v.Mode, MaxAutoRemediations: v.MaxAutoRemediations}); err != nil {
			slog.Error("stored setting is invalid; failing closed (manual mode)", "key", keyRemediation, "error", err)
			st.remediation = s.failClosedRemediation()
		} else {
			st.remediation = v
		}
	}

	raw, found, err = s.getSetting(ctx, keyPermissions)
	if err != nil {
		return state{}, err
	}
	if found {
		if actions, tools, err := parsePermissions(raw); err != nil {
			slog.Error("stored setting is invalid; failing closed (no remediation action enabled)", "key", keyPermissions, "error", err)
			st.actions = []string{}
		} else {
			st.actions, st.readTools = actions, tools
		}
	}
	return st, nil
}

func (s *Service) failClosedRemediation() remediationValue {
	return remediationValue{Mode: string(gate.ModeManual), MaxAutoRemediations: s.defaults.MaxAuto}
}

func parsePermissions(raw json.RawMessage) (actions, tools []string, err error) {
	var v permissionsValue
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, nil, err
	}
	if v.EnabledActions == nil || v.EnabledReadTools == nil {
		return nil, nil, errors.New("enabled_actions and enabled_read_tools are both required")
	}
	if actions, err = validateActionNames(*v.EnabledActions); err != nil {
		return nil, nil, err
	}
	if tools, err = validateReadToolNames(*v.EnabledReadTools); err != nil {
		return nil, nil, err
	}
	return actions, tools, nil
}

// LoadPolicy builds the effective policy and publishes it. A bad stored value
// fails closed (see load); a store failure returns the error and leaves the
// holder as it was (fail-closed if it was never set).
func (s *Service) LoadPolicy(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load(ctx)
	if err != nil {
		return err
	}
	s.holder.Set(st.policy())
	return nil
}

// --- write plumbing ------------------------------------------------------------

// undoLog collects compensating actions, run newest first.
type undoLog []func(context.Context) error

func (u *undoLog) add(f func(context.Context) error) { *u = append(*u, f) }

func (u undoLog) run(ctx context.Context) error {
	ctx, cancel := detach(ctx)
	defer cancel()
	var errs []error
	for i := len(u) - 1; i >= 0; i-- {
		if err := u[i](ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// putSetting stores value under key. The restore of the old value is
// registered BEFORE the write is issued: a write that returns an error after
// it actually committed (a timeout mid-statement) is then still undone. The
// restore is idempotent, so running it after a write that never landed is
// harmless.
func (s *Service) putSetting(ctx context.Context, u *undoLog, key string, value any, actor string) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("settingsvc: encode %s: %w", key, err)
	}
	if u != nil {
		prev, found, err := s.getSetting(ctx, key)
		if err != nil {
			return err
		}
		u.add(func(ctx context.Context) error {
			if !found {
				prev = json.RawMessage("null")
			}
			return s.st.PutSetting(ctx, key, prev, "")
		})
	}
	if err := s.st.PutSetting(ctx, key, raw, actor); err != nil {
		return fmt.Errorf("settingsvc: store %s: %w", key, err)
	}
	return nil
}

// fail undoes everything registered in u and returns cause. It only claims a
// rollback if there was something to undo and the undo succeeded; if the undo
// itself failed the database may be ahead of the running policy until the next
// LoadPolicy.
func (u undoLog) fail(ctx context.Context, what string, cause error) error {
	if len(u) == 0 {
		return fmt.Errorf("settingsvc: %s failed: %w", what, cause)
	}
	if rbErr := u.run(ctx); rbErr != nil {
		slog.Error("settings rollback failed", "change", what, "error", rbErr)
		return fmt.Errorf("settingsvc: %s failed and could not be rolled back: %w", what, cause)
	}
	return fmt.Errorf("settingsvc: %s failed and was rolled back: %w", what, cause)
}

// commit writes the audit entry and, if that fails, undoes u. Callers publish
// only when it returns nil.
func (s *Service) commit(ctx context.Context, u undoLog, actor, event string, detail map[string]any) error {
	if err := s.st.WriteSystemAudit(ctx, actor, event, detail); err != nil {
		return u.fail(ctx, "audit write for "+event, err)
	}
	return nil
}
