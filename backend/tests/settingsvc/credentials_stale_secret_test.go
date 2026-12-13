package settingsvc_test

import (
	"errors"
	"sort"
	"strings"
	"testing"

	"sre-platform/backend/internal/settingsvc"
)

// A secret is only good for the place it was entered for. ai/ applies the
// stored overlay whenever a secret is stored, so changing only the provider (or
// only the Langfuse host) would otherwise send the old key to the new place.
// The service therefore drops the stored secret when its destination changes,
// unless the same update brings a new one.

const (
	newLLMKey = "sk-test-NEWKEY-eeee5555"
	newLFKey  = "sk-lf-test-NEWKEY-ffff6666"
)

type destinationCase struct {
	name string
	// seed stores the first destination (and its secret, when withSecret).
	seed func(withSecret bool) settingsvc.CredentialsUpdate
	// change moves to a second destination, with the given secret update.
	change func(key settingsvc.SecretUpdate) settingsvc.CredentialsUpdate
	// same repeats the stored destination with the given secret update.
	same func(key settingsvc.SecretUpdate) settingsvc.CredentialsUpdate
	// empty sets the destination back to "" (the environment's); nil when the
	// service refuses an empty value (the provider must be one of the known ones).
	empty  func(key settingsvc.SecretUpdate) settingsvc.CredentialsUpdate
	secret func(settingsvc.CredentialsSettings) settingsvc.SecretStatus
	cred   string
	field  string // the secret's wire name in the audit entry
	cause  string // the setting whose change clears it
	old    string
	fresh  string
}

func destinationCases() []destinationCase {
	return []destinationCase{
		{
			name: "llm provider and key",
			seed: func(withSecret bool) settingsvc.CredentialsUpdate {
				u := settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Provider: s("anthropic")}}
				if withSecret {
					u.LLM.Key = setSecret(llmKey)
				}
				return u
			},
			change: func(k settingsvc.SecretUpdate) settingsvc.CredentialsUpdate {
				return settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Provider: s("openrouter"), Key: k}}
			},
			same: func(k settingsvc.SecretUpdate) settingsvc.CredentialsUpdate {
				return settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Provider: s("anthropic"), Key: k}}
			},
			secret: func(c settingsvc.CredentialsSettings) settingsvc.SecretStatus { return c.LLM.Key },
			cred:   "llm_api_key", field: "llm.key", cause: "llm.provider", old: llmKey, fresh: newLLMKey,
		},
		{
			name: "langfuse host and secret key",
			seed: func(withSecret bool) settingsvc.CredentialsUpdate {
				u := settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{Host: s("https://langfuse-a.example.com")}}
				if withSecret {
					u.Langfuse.SecretKey = setSecret(lfSecret)
				}
				return u
			},
			change: func(k settingsvc.SecretUpdate) settingsvc.CredentialsUpdate {
				return settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{Host: s("https://langfuse-b.example.com"), SecretKey: k}}
			},
			same: func(k settingsvc.SecretUpdate) settingsvc.CredentialsUpdate {
				return settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{Host: s("https://langfuse-a.example.com"), SecretKey: k}}
			},
			empty: func(k settingsvc.SecretUpdate) settingsvc.CredentialsUpdate {
				return settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{Host: s(""), SecretKey: k}}
			},
			secret: func(c settingsvc.CredentialsSettings) settingsvc.SecretStatus { return c.Langfuse.SecretKey },
			cred:   "langfuse_secret_key", field: "langfuse.secret_key", cause: "langfuse.host", old: lfSecret, fresh: newLFKey,
		},
	}
}

func lastAuditDetail(t *testing.T, f *fixture) map[string]any {
	t.Helper()
	if len(f.mem.AuditEntries) == 0 {
		t.Fatal("no audit entry was written")
	}
	return f.mem.AuditEntries[len(f.mem.AuditEntries)-1].Detail
}

func TestUpdateCredentials_ChangingTheDestinationClearsItsStoredSecret(t *testing.T) {
	for _, c := range destinationCases() {
		t.Run(c.name+"/change without a new secret clears the old one", func(t *testing.T) {
			f := newFixture(t)
			mustUpdate(t, f, c.seed(true))
			if got := c.secret(mustStatus(t, f)); !got.Set || got.Source != "stored" {
				t.Fatalf("setup: secret should be stored, got %+v", got)
			}
			// Keep the unrelated secrets: they must survive.
			mustUpdate(t, f, settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{BotToken: setSecret(slackToken)}})

			mustUpdate(t, f, c.change(settingsvc.SecretUpdate{}))

			st := mustStatus(t, f)
			if got := c.secret(st); got != (settingsvc.SecretStatus{Source: "none"}) {
				t.Errorf("the secret must show as not set afterwards, got %+v", got)
			}
			if _, found, _ := f.mem.GetCredential(ctx, c.cred); found {
				t.Error("the old secret's ciphertext was left in the store")
			}
			if !st.Slack.BotToken.Set {
				t.Error("a destination change must not touch other secrets")
			}

			detail := lastAuditDetail(t, f)
			fields := []string{c.field, c.cause}
			sort.Strings(fields)
			want := `{"cleared_because_changed":{"` + c.field + `":"` + c.cause + `"},"fields":["` + fields[0] + `","` + fields[1] + `"]}`
			if got := mustJSON(t, detail); got != want {
				t.Errorf("audit detail = %s, want %s", got, want)
			}
			if strings.Contains(mustJSON(t, detail), c.old) || strings.Contains(mustJSON(t, detail), c.old[len(c.old)-4:]) {
				t.Errorf("the audit entry must name fields only, never a value: %v", detail)
			}
		})

		t.Run(c.name+"/change with a new secret keeps the new one", func(t *testing.T) {
			f := newFixture(t)
			mustUpdate(t, f, c.seed(true))

			mustUpdate(t, f, c.change(setSecret(c.fresh)))

			got := c.secret(mustStatus(t, f))
			if !got.Set || got.Source != "stored" || got.Last4 != c.fresh[len(c.fresh)-4:] {
				t.Errorf("the new secret must be stored, got %+v", got)
			}
			if opened, err := f.box.Open(c.cred, mustCred(t, f, c.cred).Ciphertext, mustCred(t, f, c.cred).Nonce, 1); err != nil || string(opened) != c.fresh {
				t.Errorf("stored value is not the new secret: %v", err)
			}
			if _, cleared := lastAuditDetail(t, f)["cleared_because_changed"]; cleared {
				t.Errorf("nothing was cleared, so the audit entry must not say so: %v", lastAuditDetail(t, f))
			}
		})

		t.Run(c.name+"/an update that repeats the stored destination keeps the secret", func(t *testing.T) {
			f := newFixture(t)
			mustUpdate(t, f, c.seed(true))
			before := mustStatus(t, f)
			entries := len(f.mem.AuditEntries)

			mustUpdate(t, f, c.same(settingsvc.SecretUpdate{}))

			if got := mustStatus(t, f); got != before {
				t.Errorf("a same-value update changed the status\nbefore %+v\n after %+v", before, got)
			}
			if len(f.mem.AuditEntries) != entries {
				t.Errorf("a no-op update was audited: %v", lastAuditDetail(t, f))
			}
		})

		t.Run(c.name+"/setting a destination while no secret is stored clears nothing", func(t *testing.T) {
			f := newFixture(t)
			// An unrelated secret is stored; the one tied to this destination is not.
			mustUpdate(t, f, settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{BotToken: setSecret(slackToken)}})

			mustUpdate(t, f, c.seed(false))

			st := mustStatus(t, f)
			if got := c.secret(st); got != (settingsvc.SecretStatus{Source: "none"}) {
				t.Errorf("no secret was ever stored, got %+v", got)
			}
			if !st.Slack.BotToken.Set {
				t.Error("setting a destination must not clear unrelated secrets")
			}
			if _, cleared := lastAuditDetail(t, f)["cleared_because_changed"]; cleared {
				t.Errorf("nothing was cleared, so the audit entry must not say so: %v", lastAuditDetail(t, f))
			}
		})

		t.Run(c.name+"/destination and secret set together for the first time keeps the secret", func(t *testing.T) {
			f := newFixture(t)

			mustUpdate(t, f, c.seed(true))

			got := c.secret(mustStatus(t, f))
			if !got.Set || got.Source != "stored" || got.Last4 != c.old[len(c.old)-4:] {
				t.Errorf("the secret saved with its destination must stay, got %+v", got)
			}
			if _, cleared := lastAuditDetail(t, f)["cleared_because_changed"]; cleared {
				t.Errorf("nothing was cleared, so the audit entry must not say so: %v", lastAuditDetail(t, f))
			}
		})

		t.Run(c.name+"/a secret stored with no destination is cleared when one is set without a new secret", func(t *testing.T) {
			f := newFixture(t)
			// The secret was entered while no destination was stored, so it belongs
			// to the one the environment names. ai/ would send it to the new one.
			mustUpdate(t, f, withoutDestination(c.seed(true)))
			if got := c.secret(mustStatus(t, f)); !got.Set || got.Source != "stored" {
				t.Fatalf("setup: the secret should be stored, got %+v", got)
			}

			mustUpdate(t, f, c.seed(false))

			if got := c.secret(mustStatus(t, f)); got != (settingsvc.SecretStatus{Source: "none"}) {
				t.Errorf("the secret must show as not set afterwards, got %+v", got)
			}
			if _, found, _ := f.mem.GetCredential(ctx, c.cred); found {
				t.Error("the old secret's ciphertext was left in the store")
			}
			fields := []string{c.field, c.cause}
			sort.Strings(fields)
			want := `{"cleared_because_changed":{"` + c.field + `":"` + c.cause + `"},"fields":["` + fields[0] + `","` + fields[1] + `"]}`
			if got := mustJSON(t, lastAuditDetail(t, f)); got != want {
				t.Errorf("audit detail = %s, want %s", got, want)
			}
		})

		t.Run(c.name+"/a secret stored with no destination is kept when the destination arrives with a new one", func(t *testing.T) {
			f := newFixture(t)
			mustUpdate(t, f, withoutDestination(c.seed(true)))

			mustUpdate(t, f, c.change(setSecret(c.fresh)))

			got := c.secret(mustStatus(t, f))
			if !got.Set || got.Source != "stored" || got.Last4 != c.fresh[len(c.fresh)-4:] {
				t.Errorf("the new secret must be stored, got %+v", got)
			}
			if _, cleared := lastAuditDetail(t, f)["cleared_because_changed"]; cleared {
				t.Errorf("nothing was cleared, so the audit entry must not say so: %v", lastAuditDetail(t, f))
			}
		})

		if c.empty != nil {
			t.Run(c.name+"/setting the destination back to empty without a new secret clears the secret", func(t *testing.T) {
				f := newFixture(t)
				mustUpdate(t, f, c.seed(true))

				mustUpdate(t, f, c.empty(settingsvc.SecretUpdate{}))

				if got := c.secret(mustStatus(t, f)); got != (settingsvc.SecretStatus{Source: "none"}) {
					t.Errorf("the secret must show as not set afterwards, got %+v", got)
				}
				fields := []string{c.field, c.cause}
				sort.Strings(fields)
				want := `{"cleared_because_changed":{"` + c.field + `":"` + c.cause + `"},"fields":["` + fields[0] + `","` + fields[1] + `"]}`
				if got := mustJSON(t, lastAuditDetail(t, f)); got != want {
					t.Errorf("audit detail = %s, want %s", got, want)
				}
			})

			t.Run(c.name+"/setting an already empty destination to empty changes nothing", func(t *testing.T) {
				f := newFixture(t)
				mustUpdate(t, f, withoutDestination(c.seed(true)))
				before := mustStatus(t, f)
				entries := len(f.mem.AuditEntries)

				mustUpdate(t, f, c.empty(settingsvc.SecretUpdate{}))

				if got := mustStatus(t, f); got != before {
					t.Errorf("repeating the empty value changed the status\nbefore %+v\n after %+v", before, got)
				}
				if len(f.mem.AuditEntries) != entries {
					t.Errorf("a no-op update was audited: %v", lastAuditDetail(t, f))
				}
			})
		}
	}
}

// withoutDestination drops the provider and host from an update, leaving only
// the secrets in it: a secret saved while no destination is stored.
func withoutDestination(u settingsvc.CredentialsUpdate) settingsvc.CredentialsUpdate {
	u.LLM.Provider, u.Langfuse.Host = nil, nil
	return u
}

// The provider cannot be emptied: the service accepts only the four known
// providers, so "back to empty" is a 400 for it and the saved key stays.
func TestUpdateCredentials_ProviderCannotBeSetBackToEmptyAndTheKeyStays(t *testing.T) {
	f := newFixture(t)
	mustUpdate(t, f, destinationCases()[0].seed(true))
	entries := len(f.mem.AuditEntries)

	err := f.svc.UpdateCredentials(ctx, "admin-1", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Provider: s("")}})

	if !errors.Is(err, settingsvc.ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	st := mustStatus(t, f)
	if st.LLM.Provider != "anthropic" || !st.LLM.Key.Set || st.LLM.Key.Source != "stored" {
		t.Errorf("a refused update must change nothing, got %+v", st.LLM)
	}
	if len(f.mem.AuditEntries) != entries {
		t.Error("a refused update was audited")
	}
}

// A change that happens while the caller also clears the secret on purpose is
// not reported as an automatic clear.
func TestUpdateCredentials_ExplicitClearWithADestinationChangeIsNotAnAutomaticClear(t *testing.T) {
	for _, c := range destinationCases() {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			mustUpdate(t, f, c.seed(true))

			mustUpdate(t, f, c.change(clearSecret))

			if got := c.secret(mustStatus(t, f)); got.Set {
				t.Errorf("secret should be cleared, got %+v", got)
			}
			if _, auto := lastAuditDetail(t, f)["cleared_because_changed"]; auto {
				t.Errorf("an explicit clear is not an automatic one: %v", lastAuditDetail(t, f))
			}
		})
	}
}

// Dropping the Langfuse host back to the environment's is a change of
// destination too: the stored secret was for the old host.
func TestUpdateCredentials_ClearingTheLangfuseHostClearsItsSecretKey(t *testing.T) {
	f := newFixture(t)
	mustUpdate(t, f, destinationCases()[1].seed(true))

	mustUpdate(t, f, settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{Host: s("")}})

	st := mustStatus(t, f)
	if st.Langfuse.Host != "" || st.Langfuse.SecretKey.Set {
		t.Errorf("host and secret key should both be gone, got %+v", st.Langfuse)
	}
}

// The automatic clear is part of the update: if the audit entry cannot be
// written, the old secret comes back.
func TestUpdateCredentials_AutomaticClearIsRolledBackWithTheUpdate(t *testing.T) {
	for _, c := range destinationCases() {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			mustUpdate(t, f, c.seed(true))
			before := mustStatus(t, f)
			f.fl.set(func() { f.fl.auditErr = errors.New("audit down") })

			err := f.svc.UpdateCredentials(ctx, "admin-1", c.change(settingsvc.SecretUpdate{}))
			if err == nil || !strings.Contains(err.Error(), "audit down") {
				t.Fatalf("err = %v", err)
			}
			if after := mustStatus(t, f); after != before {
				t.Errorf("state changed despite the audit failure\nbefore %+v\n after %+v", before, after)
			}
			cred := mustCred(t, f, c.cred)
			if opened, err := f.box.Open(c.cred, cred.Ciphertext, cred.Nonce, cred.KeyVersion); err != nil || string(opened) != c.old {
				t.Errorf("the cleared secret was not restored: %v", err)
			}
		})
	}
}
