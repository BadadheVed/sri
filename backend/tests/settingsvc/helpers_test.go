package settingsvc_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"testing"

	"sre-platform/backend/internal/gate"
	"sre-platform/backend/internal/policy"
	"sre-platform/backend/internal/secretbox"
	"sre-platform/backend/internal/settingsvc"
	"sre-platform/backend/internal/store"
)

var ctx = context.Background()

func newBox(t *testing.T) *secretbox.Box {
	t.Helper()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	b, err := secretbox.New(base64.StdEncoding.EncodeToString(key))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// flakyStore wraps a SettingsStore so tests can inject the failures a real
// database produces: read errors, an audit-log outage, a write that dies
// partway through a multi-field update, a write that commits and then reports
// an error (a timeout after the row landed), or a corrupt stored value. Like
// pgx, every call fails once its context is cancelled; the in-memory store
// ignores contexts, which would hide a rollback that wrongly reuses the
// request context.
type flakyStore struct {
	store.SettingsStore

	mu             sync.Mutex
	getErr         error
	getCalls       int   // GetSetting calls so far
	getErrAtCall   int   // when > 0, GetSetting call number getErrAtCall fails with getErrAt
	getErrAt       error // (so a test can fail the read that precedes a write, after the initial load)
	auditErr       error
	onAudit        func(c context.Context) error // runs instead of the real audit write when set
	putSettingErr  error
	putCredErrOn   map[string]error  // credential name -> error from PutCredential
	rawSettings    map[string]string // key -> raw value returned verbatim by GetSetting
	failPutSetting func(key string, raw json.RawMessage) bool

	// Applied once: the real write happens, then the error is returned.
	commitThenErrSetting error
	commitThenErrCred    map[string]error
}

func (f *flakyStore) GetSetting(c context.Context, key string) (json.RawMessage, bool, error) {
	if err := c.Err(); err != nil {
		return nil, false, err
	}
	f.mu.Lock()
	f.getCalls++
	getErr, raw := f.getErr, f.rawSettings[key]
	if f.getErrAtCall > 0 && f.getCalls == f.getErrAtCall {
		getErr = f.getErrAt
	}
	_, ok := f.rawSettings[key]
	f.mu.Unlock()
	if getErr != nil {
		return nil, false, getErr
	}
	if ok {
		return json.RawMessage(raw), true, nil
	}
	return f.SettingsStore.GetSetting(c, key)
}

func (f *flakyStore) PutSetting(c context.Context, key string, v json.RawMessage, by string) error {
	if err := c.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	err, fail := f.putSettingErr, f.failPutSetting
	after := f.commitThenErrSetting
	f.commitThenErrSetting = nil
	f.mu.Unlock()
	if err != nil {
		return err
	}
	if fail != nil && fail(key, v) {
		return errors.New("injected PutSetting failure")
	}
	if err := f.SettingsStore.PutSetting(c, key, v, by); err != nil {
		return err
	}
	return after
}

func (f *flakyStore) GetCredential(c context.Context, name string) (store.Credential, bool, error) {
	if err := c.Err(); err != nil {
		return store.Credential{}, false, err
	}
	return f.SettingsStore.GetCredential(c, name)
}

func (f *flakyStore) PutCredential(c context.Context, name string, ct, nonce []byte, ver int, last4, by string) error {
	if err := c.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	err := f.putCredErrOn[name]
	after := f.commitThenErrCred[name]
	delete(f.commitThenErrCred, name)
	f.mu.Unlock()
	if err != nil {
		return err
	}
	if err := f.SettingsStore.PutCredential(c, name, ct, nonce, ver, last4, by); err != nil {
		return err
	}
	return after
}

func (f *flakyStore) DeleteCredential(c context.Context, name string) error {
	if err := c.Err(); err != nil {
		return err
	}
	return f.SettingsStore.DeleteCredential(c, name)
}

func (f *flakyStore) ListCredentialMeta(c context.Context) ([]store.CredentialMeta, error) {
	if err := c.Err(); err != nil {
		return nil, err
	}
	return f.SettingsStore.ListCredentialMeta(c)
}

func (f *flakyStore) WriteSystemAudit(c context.Context, actor, eventType string, detail map[string]any) error {
	f.mu.Lock()
	err, hook := f.auditErr, f.onAudit
	f.mu.Unlock()
	if hook != nil {
		return hook(c)
	}
	if err != nil {
		return err
	}
	if err := c.Err(); err != nil {
		return err
	}
	return f.SettingsStore.WriteSystemAudit(c, actor, eventType, detail)
}

func (f *flakyStore) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

type fixture struct {
	svc    *settingsvc.Service
	mem    *store.MemoryStore
	fl     *flakyStore
	holder *policy.Holder
	box    *secretbox.Box
}

type opts struct {
	noBox    bool
	defaults settingsvc.Defaults
	env      settingsvc.EnvPresence
	slackEnv settingsvc.SlackEnv
}

func newFixture(t *testing.T, mutate ...func(*opts)) *fixture {
	t.Helper()
	o := opts{defaults: settingsvc.Defaults{Mode: gate.ModeManual, MaxAuto: 5}}
	for _, m := range mutate {
		m(&o)
	}
	mem := store.NewMemoryStore()
	fl := &flakyStore{SettingsStore: mem, putCredErrOn: map[string]error{}, commitThenErrCred: map[string]error{}, rawSettings: map[string]string{}}
	holder := policy.NewHolder(policy.FailClosed())
	var box *secretbox.Box
	if !o.noBox {
		box = newBox(t)
	}
	svc := settingsvc.New(fl, box, holder, o.defaults, o.env, o.slackEnv)
	return &fixture{svc: svc, mem: mem, fl: fl, holder: holder, box: box}
}

func withDefaults(mode gate.Mode, max int) func(*opts) {
	return func(o *opts) { o.defaults = settingsvc.Defaults{Mode: mode, MaxAuto: max} }
}

func withNoBox(o *opts) { o.noBox = true }

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// captureLogs swaps the default slog logger for one that writes to the
// returned buffer, so expected error logs neither pollute test output nor go
// unasserted. Tests using it must not run in parallel.
func captureLogs(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
