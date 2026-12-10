package settingsvc_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"sre-platform/backend/internal/settingsvc"
	"sre-platform/backend/internal/store"
)

// Distinct, greppable dummy values. Each is at least 12 characters so Last4 is
// exposed for them, and the last four characters are unique so a leak of the
// last4 into the wrong place is detectable too.
const (
	llmKey      = "sk-test-LLMKEY-aaaa1111"
	slackToken  = "xoxb-test-SLACKTOKEN-bbbb2222"
	slackSecret = "slacksigningsecret-cccc3333"
	lfSecret    = "sk-lf-test-LFSECRET-dddd4444"
)

func s(v string) *string { return &v }

func setSecret(v string) settingsvc.SecretUpdate { return settingsvc.SecretUpdate{Set: true, Value: v} }

var clearSecret = settingsvc.SecretUpdate{Clear: true}

func fullUpdate() settingsvc.CredentialsUpdate {
	return settingsvc.CredentialsUpdate{
		LLM:      settingsvc.LLMUpdate{Provider: s("anthropic"), Model: s("claude-sonnet-4"), Key: setSecret(llmKey)},
		Slack:    settingsvc.SlackUpdate{Channel: s("#sre-approvals"), BotToken: setSecret(slackToken), SigningSecret: setSecret(slackSecret)},
		Langfuse: settingsvc.LangfuseUpdate{Host: s("https://langfuse.example.com"), PublicKey: s("pk-lf-public"), SecretKey: setSecret(lfSecret)},
	}
}

func mustUpdate(t *testing.T, f *fixture, u settingsvc.CredentialsUpdate) {
	t.Helper()
	if err := f.svc.UpdateCredentials(ctx, "admin-1", u); err != nil {
		t.Fatalf("UpdateCredentials: %v", err)
	}
}

func mustStatus(t *testing.T, f *fixture) settingsvc.CredentialsSettings {
	t.Helper()
	st, err := f.svc.CredentialsStatus(ctx)
	if err != nil {
		t.Fatalf("CredentialsStatus: %v", err)
	}
	return st
}

// --- status ---------------------------------------------------------------

func TestCredentialsStatus_EmptyStore(t *testing.T) {
	f := newFixture(t)
	st := mustStatus(t, f)
	if !st.StorageEnabled {
		t.Error("storage should be enabled when a box is configured")
	}
	none := settingsvc.SecretStatus{Source: "none"}
	if st.LLM.Key != none || st.Slack.BotToken != none || st.Slack.SigningSecret != none || st.Langfuse.SecretKey != none {
		t.Errorf("secrets should all be none: %+v", st)
	}
	want := `{"storage_enabled":true,"llm":{"provider":"","model":"","key":{"set":false,"last4":"","source":"none"}},` +
		`"slack":{"channel":"","bot_token":{"set":false,"last4":"","source":"none"},"signing_secret":{"set":false,"last4":"","source":"none"}},` +
		`"langfuse":{"host":"","public_key":"","secret_key":{"set":false,"last4":"","source":"none"}}}`
	if got := mustJSON(t, st); got != want {
		t.Errorf("wire shape\n got %s\nwant %s", got, want)
	}
}

func TestCredentialsStatus_EnvSources(t *testing.T) {
	f := newFixture(t, func(o *opts) {
		o.env = settingsvc.EnvPresence{LLMKey: true, SlackBotToken: true, SlackSigningSecret: true, LangfuseSecret: true, SlackChannel: "#from-env"}
		o.slackEnv = settingsvc.SlackEnv{Token: "xoxb-env-token-value", SigningSecret: "env-signing-secret", Channel: "#from-env"}
	})
	st := mustStatus(t, f)
	env := settingsvc.SecretStatus{Set: true, Last4: "", Source: "env"}
	if st.LLM.Key != env || st.Slack.BotToken != env || st.Slack.SigningSecret != env || st.Langfuse.SecretKey != env {
		t.Errorf("secrets should report env without last4: %+v", st)
	}
	if st.Slack.Channel != "#from-env" {
		t.Errorf("channel = %q, want the env fallback", st.Slack.Channel)
	}
}

func TestCredentialsStatus_StoredOverridesEnvAndClearFallsBack(t *testing.T) {
	f := newFixture(t, func(o *opts) {
		o.env = settingsvc.EnvPresence{LLMKey: true}
	})
	if got := mustStatus(t, f).LLM.Key; got.Source != "env" {
		t.Fatalf("before: %+v", got)
	}
	mustUpdate(t, f, settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret(llmKey)}})
	if got := mustStatus(t, f).LLM.Key; got != (settingsvc.SecretStatus{Set: true, Last4: "1111", Source: "stored"}) {
		t.Errorf("stored: %+v", got)
	}
	mustUpdate(t, f, settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: clearSecret}})
	if got := mustStatus(t, f).LLM.Key; got != (settingsvc.SecretStatus{Set: true, Source: "env"}) {
		t.Errorf("after clear: %+v", got)
	}
}

// --- set / replace / clear -------------------------------------------------

func TestUpdateCredentials_SetReplaceClearEachSecret(t *testing.T) {
	type field struct {
		name   string
		cred   string
		first  string
		second string
		upd    func(settingsvc.SecretUpdate) settingsvc.CredentialsUpdate
		status func(settingsvc.CredentialsSettings) settingsvc.SecretStatus
	}
	fields := []field{
		{"llm key", "llm_api_key", llmKey, "sk-test-LLMKEY-replaced9999",
			func(u settingsvc.SecretUpdate) settingsvc.CredentialsUpdate {
				return settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: u}}
			},
			func(c settingsvc.CredentialsSettings) settingsvc.SecretStatus { return c.LLM.Key }},
		{"slack bot token", "slack_bot_token", slackToken, "xoxb-test-SLACKTOKEN-replaced9999",
			func(u settingsvc.SecretUpdate) settingsvc.CredentialsUpdate {
				return settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{BotToken: u}}
			},
			func(c settingsvc.CredentialsSettings) settingsvc.SecretStatus { return c.Slack.BotToken }},
		{"slack signing secret", "slack_signing_secret", slackSecret, "slacksigningsecret-replaced9999",
			func(u settingsvc.SecretUpdate) settingsvc.CredentialsUpdate {
				return settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{SigningSecret: u}}
			},
			func(c settingsvc.CredentialsSettings) settingsvc.SecretStatus { return c.Slack.SigningSecret }},
		{"langfuse secret", "langfuse_secret_key", lfSecret, "sk-lf-test-LFSECRET-replaced9999",
			func(u settingsvc.SecretUpdate) settingsvc.CredentialsUpdate {
				return settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{SecretKey: u}}
			},
			func(c settingsvc.CredentialsSettings) settingsvc.SecretStatus { return c.Langfuse.SecretKey }},
	}
	for _, fl := range fields {
		t.Run(fl.name, func(t *testing.T) {
			f := newFixture(t)

			mustUpdate(t, f, fl.upd(setSecret(fl.first)))
			if got := fl.status(mustStatus(t, f)); got != (settingsvc.SecretStatus{Set: true, Last4: fl.first[len(fl.first)-4:], Source: "stored"}) {
				t.Errorf("after set: %+v", got)
			}
			cred, found, _ := f.mem.GetCredential(ctx, fl.cred)
			if !found || len(cred.Ciphertext) == 0 || len(cred.Nonce) != 12 || cred.KeyVersion != 1 {
				t.Fatalf("stored credential = %+v found=%v", cred.CredentialMeta, found)
			}
			if got, err := f.box.Open(fl.cred, cred.Ciphertext, cred.Nonce, cred.KeyVersion); err != nil || string(got) != fl.first {
				t.Errorf("stored ciphertext does not open to the secret under its own name: %q %v", got, err)
			}

			mustUpdate(t, f, fl.upd(setSecret(fl.second)))
			if got := fl.status(mustStatus(t, f)); got.Last4 != "9999" || got.Source != "stored" {
				t.Errorf("after replace: %+v", got)
			}

			// An empty update leaves it alone.
			mustUpdate(t, f, fl.upd(settingsvc.SecretUpdate{}))
			if got := fl.status(mustStatus(t, f)); got.Last4 != "9999" || got.Source != "stored" {
				t.Errorf("empty SecretUpdate changed the secret: %+v", got)
			}
			// Value without Set is ignored too.
			mustUpdate(t, f, fl.upd(settingsvc.SecretUpdate{Value: "ignored-because-Set-is-false"}))
			if got := fl.status(mustStatus(t, f)); got.Last4 != "9999" {
				t.Errorf("Value without Set was applied: %+v", got)
			}

			mustUpdate(t, f, fl.upd(clearSecret))
			if got := fl.status(mustStatus(t, f)); got != (settingsvc.SecretStatus{Source: "none"}) {
				t.Errorf("after clear: %+v", got)
			}
			if _, found, _ := f.mem.GetCredential(ctx, fl.cred); found {
				t.Error("clear left the ciphertext behind")
			}
			// Clearing again is not an error.
			mustUpdate(t, f, fl.upd(clearSecret))
		})
	}
}

func TestUpdateCredentials_Last4OnlyWhenAtLeast12Characters(t *testing.T) {
	f := newFixture(t)
	mustUpdate(t, f, settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret("abcdefghijk1")}}) // 12
	if got := mustStatus(t, f).LLM.Key; got.Last4 != "ijk1" {
		t.Errorf("12 chars: last4 = %q", got.Last4)
	}
	mustUpdate(t, f, settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret("abcdefghij1")}}) // 11
	if got := mustStatus(t, f).LLM.Key; got.Last4 != "" || !got.Set || got.Source != "stored" {
		t.Errorf("11 chars: %+v", got)
	}
	cred, _, _ := f.mem.GetCredential(ctx, "llm_api_key")
	if cred.Last4 != "" {
		t.Errorf("a short secret stored last4 %q", cred.Last4)
	}
}

func TestUpdateCredentials_NonSecretFieldsAreStoredAndPartial(t *testing.T) {
	f := newFixture(t)
	mustUpdate(t, f, fullUpdate())
	st := mustStatus(t, f)
	if st.LLM.Provider != "anthropic" || st.LLM.Model != "claude-sonnet-4" || st.Slack.Channel != "#sre-approvals" ||
		st.Langfuse.Host != "https://langfuse.example.com" || st.Langfuse.PublicKey != "pk-lf-public" {
		t.Fatalf("non-secret fields: %+v", st)
	}

	// Omitted (nil) fields are unchanged; "" clears the clearable ones.
	mustUpdate(t, f, settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Model: s("")}, Slack: settingsvc.SlackUpdate{Channel: s("C0123456789")}})
	st = mustStatus(t, f)
	if st.LLM.Provider != "anthropic" || st.LLM.Model != "" || st.Slack.Channel != "C0123456789" || st.Langfuse.Host != "https://langfuse.example.com" {
		t.Errorf("partial update: %+v", st)
	}
	if st.LLM.Key.Last4 != "1111" {
		t.Errorf("a non-secret update touched the secret: %+v", st.LLM.Key)
	}
}

func TestUpdateCredentials_EnvChannelIsTheFallbackAndClearable(t *testing.T) {
	f := newFixture(t, func(o *opts) {
		o.env = settingsvc.EnvPresence{SlackChannel: "#env-channel"}
		o.slackEnv = settingsvc.SlackEnv{Channel: "#env-channel"}
	})
	mustUpdate(t, f, settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{Channel: s("#stored")}})
	if got := mustStatus(t, f).Slack.Channel; got != "#stored" {
		t.Errorf("channel = %q", got)
	}
	mustUpdate(t, f, settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{Channel: s("")}})
	if got := mustStatus(t, f).Slack.Channel; got != "#env-channel" {
		t.Errorf("channel after clearing = %q, want env fallback", got)
	}
}

// --- validation ------------------------------------------------------------

func TestUpdateCredentials_Validation(t *testing.T) {
	long := strings.Repeat("a", 513)
	ok512 := strings.Repeat("a", 512)
	cases := []struct {
		name  string
		upd   settingsvc.CredentialsUpdate
		field string // "" => must succeed
		leak  string // text that must not appear in the error
	}{
		{"llm key too short", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret("short-7")}}, "llm.key", "short-7"},
		{"llm key 8 ok", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret("12345678")}}, "", ""},
		{"llm key 512 ok", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret(ok512)}}, "", ""},
		{"llm key 513", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret(long)}}, "llm.key", long},
		{"llm key space", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret("sk-aaaa SECRETPART-bbbb")}}, "llm.key", "SECRETPART"},
		{"llm key newline", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret("sk-aaaaaaaa\nSECRETPART")}}, "llm.key", "SECRETPART"},
		{"llm key tab", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret("sk-aaaaaaaa\tSECRETPART")}}, "llm.key", "SECRETPART"},
		{"llm key control", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret("sk-aaaaaaaa\x00SECRETPART")}}, "llm.key", "SECRETPART"},
		{"llm key del", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret("sk-aaaaaaaa\x7fSECRETPART")}}, "llm.key", "SECRETPART"},
		{"llm key unicode space", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret("sk-aaaaaaaa SECRETPART")}}, "llm.key", "SECRETPART"},
		{"llm key invalid utf8", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret("sk-aaaaaaaa\xffSECRETPART")}}, "llm.key", "SECRETPART"},
		{"set with empty value", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret("")}}, "llm.key", ""},
		{"set and clear", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: settingsvc.SecretUpdate{Set: true, Clear: true, Value: "SECRETPART-12345678"}}}, "llm.key", "SECRETPART"},
		{"slack token without xoxb", settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{BotToken: setSecret("xoxp-SECRETPART-12345678")}}, "slack.bot_token", "SECRETPART"},
		{"slack token uppercase prefix", settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{BotToken: setSecret("XOXB-SECRETPART-12345678")}}, "slack.bot_token", "SECRETPART"},
		{"slack token ok", settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{BotToken: setSecret("xoxb-12345678")}}, "", ""},
		{"slack signing secret short", settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{SigningSecret: setSecret("abc")}}, "slack.signing_secret", "abc"},
		{"langfuse secret whitespace", settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{SecretKey: setSecret("sk-lf SECRETPART-123")}}, "langfuse.secret_key", "SECRETPART"},

		{"provider unknown", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Provider: s("cohere")}}, "llm.provider", ""},
		{"provider empty", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Provider: s("")}}, "llm.provider", ""},
		{"provider case", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Provider: s("Anthropic")}}, "llm.provider", ""},
		{"provider openai", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Provider: s("openai")}}, "", ""},
		{"provider openrouter", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Provider: s("openrouter")}}, "", ""},
		{"provider google", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Provider: s("google")}}, "", ""},
		{"model 100 ok", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Model: s(strings.Repeat("m", 100))}}, "", ""},
		{"model 101", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Model: s(strings.Repeat("m", 101))}}, "llm.model", ""},
		{"model whitespace", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Model: s("gpt 4")}}, "llm.model", ""},
		{"channel whitespace", settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{Channel: s("#a b")}}, "slack.channel", ""},
		{"channel too long", settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{Channel: s(strings.Repeat("c", 101))}}, "slack.channel", ""},
		{"host https ok", settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{Host: s("https://cloud.langfuse.com")}}, "", ""},
		{"host http with port ok", settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{Host: s("http://langfuse.svc:3000")}}, "", ""},
		{"host ftp", settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{Host: s("ftp://langfuse.example.com")}}, "langfuse.host", ""},
		{"host javascript", settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{Host: s("javascript:alert(1)")}}, "langfuse.host", ""},
		{"host no scheme", settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{Host: s("langfuse.example.com")}}, "langfuse.host", ""},
		{"host no host", settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{Host: s("https://")}}, "langfuse.host", ""},
		{"host unparseable", settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{Host: s("https://exa mple.com")}}, "langfuse.host", ""},
		{"host with userinfo", settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{Host: s("https://user:USERINFOSECRET@langfuse.example.com")}}, "langfuse.host", "USERINFOSECRET"},
		{"host too long", settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{Host: s("https://" + strings.Repeat("a", 600) + ".com")}}, "langfuse.host", ""},
		{"public key whitespace", settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{PublicKey: s("pk lf")}}, "langfuse.public_key", ""},
		{"public key too long", settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{PublicKey: s(strings.Repeat("p", 257))}}, "langfuse.public_key", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			err := f.svc.UpdateCredentials(ctx, "admin-1", c.upd)
			if c.field == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if !errors.Is(err, settingsvc.ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
			var ve *settingsvc.ValidationError
			if !errors.As(err, &ve) || ve.Field != c.field || ve.Message == "" {
				t.Fatalf("validation error = %#v, want field %q", ve, c.field)
			}
			if c.leak != "" && (strings.Contains(err.Error(), c.leak) || strings.Contains(ve.Message, c.leak)) {
				t.Errorf("error text echoes input: %q", err.Error())
			}
			if len(err.Error()) > 400 {
				t.Errorf("error text is %d bytes", len(err.Error()))
			}
			// Nothing was written, not even a valid sibling.
			if len(f.mem.AuditEntries) != 0 {
				t.Error("rejected update produced an audit entry")
			}
			if metas, _ := f.mem.ListCredentialMeta(ctx); len(metas) != 0 {
				t.Errorf("rejected update stored credentials: %+v", metas)
			}
		})
	}
}

func TestUpdateCredentials_OneInvalidFieldRejectsTheWholeUpdate(t *testing.T) {
	f := newFixture(t)
	u := fullUpdate()
	u.Langfuse.Host = s("ftp://nope")
	if err := f.svc.UpdateCredentials(ctx, "admin-1", u); !errors.Is(err, settingsvc.ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
	st := mustStatus(t, f)
	if st.LLM.Key.Set || st.Slack.BotToken.Set || st.LLM.Provider != "" {
		t.Errorf("a partially applied update leaked through: %+v", st)
	}
}

func TestUpdateCredentials_SecretUpdateNeverPrintsItsValue(t *testing.T) {
	u := setSecret("PRINTME-sk-1234567890")
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		if out := fmt.Sprintf(verb, u); strings.Contains(out, "PRINTME") {
			t.Errorf("%s leaks the value: %s", verb, out)
		}
		if out := fmt.Sprintf(verb, fullUpdate()); strings.Contains(out, llmKey) || strings.Contains(out, slackToken) {
			t.Errorf("%s of a whole update leaks a value: %s", verb, out)
		}
	}
	if out := slog.AnyValue(u).Resolve().String(); strings.Contains(out, "PRINTME") {
		t.Errorf("slog leaks the value: %s", out)
	}
	for name, out := range map[string]string{
		"text handler": logLine(slog.NewTextHandler, "update", u),
		"json handler": logLine(slog.NewJSONHandler, "update", u),
		"whole update": logLine(slog.NewJSONHandler, "update", fullUpdate()),
	} {
		if strings.Contains(out, "PRINTME") || strings.Contains(out, llmKey) || strings.Contains(out, slackToken) {
			t.Errorf("slog %s leaks the value: %s", name, out)
		}
	}
}

// --- no plaintext, ciphertext or last4 where it does not belong -------------

func ciphertextForms(t *testing.T, f *fixture) []string {
	t.Helper()
	var forms []string
	for _, name := range []string{"llm_api_key", "slack_bot_token", "slack_signing_secret", "langfuse_secret_key"} {
		c, found, err := f.mem.GetCredential(ctx, name)
		if err != nil || !found {
			t.Fatalf("credential %s not stored", name)
		}
		forms = append(forms,
			string(c.Ciphertext), string(c.Nonce),
			hex.EncodeToString(c.Ciphertext), base64.StdEncoding.EncodeToString(c.Ciphertext),
			base64.URLEncoding.EncodeToString(c.Ciphertext), base64.RawStdEncoding.EncodeToString(c.Ciphertext),
		)
		if fmt.Sprint(c.Ciphertext) != "" {
			forms = append(forms, strings.Trim(fmt.Sprint(c.Ciphertext), "[]")) // "12 34 56" decimal dump
		}
	}
	return forms
}

func TestCredentials_NoPlaintextOrCiphertextInAnyOutput(t *testing.T) {
	f := newFixture(t)
	mustUpdate(t, f, fullUpdate())

	secrets := []string{llmKey, slackToken, slackSecret, lfSecret}
	last4s := []string{"1111", "2222", "3333", "4444"}

	st := mustStatus(t, f)
	outputs := map[string]string{
		"status json":   mustJSON(t, st),
		"status %v":     fmt.Sprintf("%v", st),
		"status %+v":    fmt.Sprintf("%+v", st),
		"status %#v":    fmt.Sprintf("%#v", st),
		"update %+v":    fmt.Sprintf("%+v", fullUpdate()),
		"listing metas": "",
	}
	metas, err := f.mem.ListCredentialMeta(ctx)
	if err != nil {
		t.Fatal(err)
	}
	outputs["listing metas"] = fmt.Sprintf("%+v", metas)
	for i, e := range f.mem.AuditEntries {
		outputs[fmt.Sprintf("audit %d", i)] = e.EventType + " " + e.Actor + " " + fmt.Sprintf("%+v", e.Detail) + " " + mustJSON(t, e.Detail)
	}
	if len(f.mem.AuditEntries) != 1 {
		t.Fatalf("audit entries = %d, want 1", len(f.mem.AuditEntries))
	}

	forms := ciphertextForms(t, f)
	for where, out := range outputs {
		for _, secret := range secrets {
			if strings.Contains(out, secret) {
				t.Errorf("%s contains a plaintext secret", where)
			}
		}
		for _, form := range forms {
			if len(form) >= 8 && strings.Contains(out, form) {
				t.Errorf("%s contains ciphertext (%q...)", where, form[:8])
			}
		}
	}

	// The audit record carries field names only: no values and no last4.
	audit := outputs["audit 0"]
	for _, l4 := range last4s {
		if strings.Contains(audit, l4) {
			t.Errorf("audit detail contains last4 %q: %s", l4, audit)
		}
	}
	wantFields := `{"fields":["langfuse.host","langfuse.public_key","langfuse.secret_key","llm.key","llm.model","llm.provider","slack.bot_token","slack.channel","slack.signing_secret"]}`
	if got := mustJSON(t, f.mem.AuditEntries[0].Detail); got != wantFields {
		t.Errorf("audit detail\n got %s\nwant %s", got, wantFields)
	}
	if e := f.mem.AuditEntries[0]; e.EventType != "settings_credentials_updated" || e.Actor != "admin-1" {
		t.Errorf("audit entry = %+v", e)
	}
	// Non-secret values are not in the audit either: names only.
	for _, v := range []string{"anthropic", "claude-sonnet-4", "#sre-approvals", "example.com", "pk-lf-public"} {
		if strings.Contains(audit, v) {
			t.Errorf("audit detail contains value %q", v)
		}
	}
}

func TestCredentials_AuditNamesOnlyTheFieldsThatChanged(t *testing.T) {
	f := newFixture(t)
	mustUpdate(t, f, fullUpdate())

	mustUpdate(t, f, settingsvc.CredentialsUpdate{
		LLM:   settingsvc.LLMUpdate{Provider: s("anthropic"), Key: setSecret("sk-test-LLMKEY-newvalue5555")}, // provider unchanged
		Slack: settingsvc.SlackUpdate{SigningSecret: clearSecret},
	})
	if got := mustJSON(t, f.mem.AuditEntries[1].Detail); got != `{"fields":["llm.key","slack.signing_secret"]}` {
		t.Errorf("audit detail = %s", got)
	}

	// Nothing changed: no audit entry, no listener call, no error.
	n := len(f.mem.AuditEntries)
	mustUpdate(t, f, settingsvc.CredentialsUpdate{})
	mustUpdate(t, f, settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{SigningSecret: clearSecret}}) // already cleared
	mustUpdate(t, f, settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Provider: s("anthropic")}})       // same value
	if len(f.mem.AuditEntries) != n {
		t.Errorf("no-op updates were audited: %d new entries", len(f.mem.AuditEntries)-n)
	}
}

func TestCredentials_ErrorsNeverContainSecrets(t *testing.T) {
	f := newFixture(t)
	f.fl.set(func() { f.fl.putCredErrOn["llm_api_key"] = errors.New("write refused") })
	err := f.svc.UpdateCredentials(ctx, "admin-1", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret(llmKey)}})
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), llmKey) {
		t.Errorf("error text leaks the secret: %v", err)
	}
	if !strings.Contains(err.Error(), "write refused") {
		t.Errorf("store error should be wrapped for diagnosis, got %v", err)
	}

	f.fl.set(func() { f.fl.putCredErrOn = map[string]error{}; f.fl.auditErr = errors.New("audit down") })
	err = f.svc.UpdateCredentials(ctx, "admin-1", fullUpdate())
	if err == nil {
		t.Fatal("expected an audit error")
	}
	for _, secret := range []string{llmKey, slackToken, slackSecret, lfSecret} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("audit-failure error leaks a secret: %v", err)
		}
	}
}

// --- atomicity -------------------------------------------------------------

func TestUpdateCredentials_AuditFailureRollsBackEverything(t *testing.T) {
	f := newFixture(t)
	mustUpdate(t, f, settingsvc.CredentialsUpdate{
		LLM:   settingsvc.LLMUpdate{Provider: s("openai"), Key: setSecret("sk-test-OLDKEY-oooo0000")},
		Slack: settingsvc.SlackUpdate{BotToken: setSecret("xoxb-old-token-1234567")},
	})
	before := mustStatus(t, f)
	oldCred, _, _ := f.mem.GetCredential(ctx, "llm_api_key")

	var called bool
	f.svc.SetSlackListener(func(string, string, string) { called = true })
	f.fl.set(func() { f.fl.auditErr = errors.New("audit down") })

	upd := fullUpdate()
	upd.Slack.BotToken = clearSecret
	err := f.svc.UpdateCredentials(ctx, "admin-1", upd)
	if err == nil || !strings.Contains(err.Error(), "audit down") {
		t.Fatalf("err = %v", err)
	}
	if after := mustStatus(t, f); after != before {
		t.Errorf("state changed despite audit failure\nbefore %+v\n after %+v", before, after)
	}
	cred, found, _ := f.mem.GetCredential(ctx, "llm_api_key")
	if !found || string(cred.Ciphertext) != string(oldCred.Ciphertext) || string(cred.Nonce) != string(oldCred.Nonce) || cred.Last4 != oldCred.Last4 {
		t.Error("the replaced credential was not restored byte for byte")
	}
	if got, err := f.box.Open("slack_bot_token", mustCred(t, f, "slack_bot_token").Ciphertext, mustCred(t, f, "slack_bot_token").Nonce, 1); err != nil || string(got) != "xoxb-old-token-1234567" {
		t.Errorf("the cleared credential was not restored: %q %v", got, err)
	}
	if called {
		t.Error("listener fired for an update that was rolled back")
	}
}

func mustCred(t *testing.T, f *fixture, name string) store.Credential {
	t.Helper()
	c, found, err := f.mem.GetCredential(ctx, name)
	if err != nil || !found {
		t.Fatalf("credential %s: found=%v err=%v", name, found, err)
	}
	return c
}

func TestUpdateCredentials_MidUpdateWriteFailureRollsBackEarlierWrites(t *testing.T) {
	f := newFixture(t)
	f.fl.set(func() { f.fl.putCredErrOn["slack_signing_secret"] = errors.New("write refused") })
	err := f.svc.UpdateCredentials(ctx, "admin-1", fullUpdate())
	if err == nil {
		t.Fatal("expected an error")
	}
	if metas, _ := f.mem.ListCredentialMeta(ctx); len(metas) != 0 {
		t.Errorf("earlier writes survived a failed update: %+v", metas)
	}
	if st := mustStatus(t, f); st.LLM.Provider != "" || st.LLM.Key.Set {
		t.Errorf("state after failed update: %+v", st)
	}
	if len(f.mem.AuditEntries) != 0 {
		t.Error("a failed update was audited")
	}
}

// --- storage disabled ------------------------------------------------------

func TestCredentials_DisabledBox(t *testing.T) {
	f := newFixture(t, withNoBox, func(o *opts) {
		o.env = settingsvc.EnvPresence{LLMKey: true, SlackBotToken: true, SlackSigningSecret: true, SlackChannel: "#env"}
		o.slackEnv = settingsvc.SlackEnv{Token: "xoxb-env-token", SigningSecret: "env-signing", Channel: "#env"}
	})

	st := mustStatus(t, f)
	if st.StorageEnabled {
		t.Error("StorageEnabled should be false without a box")
	}
	env := settingsvc.SecretStatus{Set: true, Source: "env"}
	if st.LLM.Key != env || st.Slack.BotToken != env || st.Slack.SigningSecret != env {
		t.Errorf("env-provided secrets should still be reported: %+v", st)
	}
	if st.Langfuse.SecretKey != (settingsvc.SecretStatus{Source: "none"}) {
		t.Errorf("langfuse = %+v", st.Langfuse.SecretKey)
	}
	if st.Slack.Channel != "#env" {
		t.Errorf("channel = %q", st.Slack.Channel)
	}

	for name, upd := range map[string]settingsvc.CredentialsUpdate{
		"secret":     {LLM: settingsvc.LLMUpdate{Key: setSecret(llmKey)}},
		"clear":      {LLM: settingsvc.LLMUpdate{Key: clearSecret}},
		"non-secret": {LLM: settingsvc.LLMUpdate{Provider: s("openai")}},
		"empty":      {},
	} {
		if err := f.svc.UpdateCredentials(ctx, "admin-1", upd); !errors.Is(err, settingsvc.ErrCredentialsDisabled) {
			t.Errorf("%s: err = %v, want ErrCredentialsDisabled", name, err)
		}
	}
	if len(f.mem.AuditEntries) != 0 {
		t.Error("disabled storage produced an audit entry")
	}

	tok, sec, ch, err := f.svc.SlackEffective(ctx)
	if err != nil || tok != "xoxb-env-token" || sec != "env-signing" || ch != "#env" {
		t.Errorf("SlackEffective = %q %q %q %v", tok, sec, ch, err)
	}
}

// --- Slack effective values and listener -------------------------------------

func TestSlackEffective_StoredOverEnvPerFieldWithEnvFallback(t *testing.T) {
	f := newFixture(t, func(o *opts) {
		o.env = settingsvc.EnvPresence{SlackBotToken: true, SlackSigningSecret: true, SlackChannel: "#env"}
		o.slackEnv = settingsvc.SlackEnv{Token: "xoxb-env-token", SigningSecret: "env-signing", Channel: "#env"}
	})
	tok, sec, ch, err := f.svc.SlackEffective(ctx)
	if err != nil || tok != "xoxb-env-token" || sec != "env-signing" || ch != "#env" {
		t.Fatalf("env only: %q %q %q %v", tok, sec, ch, err)
	}

	mustUpdate(t, f, settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{BotToken: setSecret(slackToken)}})
	tok, sec, ch, _ = f.svc.SlackEffective(ctx)
	if tok != slackToken || sec != "env-signing" || ch != "#env" {
		t.Errorf("token stored, rest env: %q %q %q", tok, sec, ch)
	}

	mustUpdate(t, f, settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{SigningSecret: setSecret(slackSecret), Channel: s("#stored")}})
	tok, sec, ch, _ = f.svc.SlackEffective(ctx)
	if tok != slackToken || sec != slackSecret || ch != "#stored" {
		t.Errorf("all stored: %q %q %q", tok, sec, ch)
	}

	mustUpdate(t, f, settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{BotToken: clearSecret, Channel: s("")}})
	tok, sec, ch, _ = f.svc.SlackEffective(ctx)
	if tok != "xoxb-env-token" || sec != slackSecret || ch != "#env" {
		t.Errorf("after clearing token and channel: %q %q %q", tok, sec, ch)
	}
}

// A ciphertext moved onto another credential's row (a DB-level attack or a bad
// restore) fails the AAD check; the failure must neither leak nor fall back to
// a half-trusted value.
func TestSlackEffective_MovedCiphertextIsRejectedWithoutLeaking(t *testing.T) {
	f := newFixture(t)
	mustUpdate(t, f, settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret(llmKey)}})
	llm := mustCred(t, f, "llm_api_key")
	if err := f.mem.PutCredential(ctx, "slack_bot_token", llm.Ciphertext, llm.Nonce, llm.KeyVersion, llm.Last4, "attacker"); err != nil {
		t.Fatal(err)
	}
	tok, sec, ch, err := f.svc.SlackEffective(ctx)
	if err == nil {
		t.Fatal("expected an error opening a moved ciphertext")
	}
	if tok != "" || sec != "" || ch != "" {
		t.Errorf("partial values returned alongside an error: %q %q %q", tok, sec, ch)
	}
	if strings.Contains(err.Error(), llmKey) || strings.Contains(err.Error(), hex.EncodeToString(llm.Ciphertext)) {
		t.Errorf("error leaks: %v", err)
	}
}

// If the new Slack values cannot be read back the write still stands (it was
// committed and audited); the listener is skipped and the reason is logged
// without any secret.
func TestSlackListener_SkippedAndLoggedWhenEffectiveValuesCannotBeRead(t *testing.T) {
	logs := captureLogs(t)
	f := newFixture(t)
	mustUpdate(t, f, settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret(llmKey)}})
	llm := mustCred(t, f, "llm_api_key")
	if err := f.mem.PutCredential(ctx, "slack_signing_secret", llm.Ciphertext, llm.Nonce, llm.KeyVersion, llm.Last4, "attacker"); err != nil {
		t.Fatal(err)
	}
	var rec recorder
	f.svc.SetSlackListener(rec.fn)

	mustUpdate(t, f, settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{Channel: s("#x")}})
	if rec.count() != 0 {
		t.Errorf("listener received values from an unreadable credential: %v", rec.calls)
	}
	out := logs.String()
	if !strings.Contains(out, "listener not notified") || !strings.Contains(out, "slack_signing_secret") {
		t.Errorf("expected a log naming the unreadable credential, got %q", out)
	}
	if strings.Contains(out, llmKey) || strings.Contains(out, hex.EncodeToString(llm.Ciphertext)) {
		t.Errorf("log leaks secret material: %q", out)
	}
}

type recorder struct {
	mu    sync.Mutex
	calls [][3]string
}

func (r *recorder) fn(token, signing, channel string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, [3]string{token, signing, channel})
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func TestSlackListener_FiresWithEffectiveValuesAfterSlackChangesOnly(t *testing.T) {
	f := newFixture(t, func(o *opts) {
		o.env = settingsvc.EnvPresence{SlackSigningSecret: true, SlackChannel: "#env"}
		o.slackEnv = settingsvc.SlackEnv{SigningSecret: "env-signing", Channel: "#env"}
	})
	var rec recorder
	f.svc.SetSlackListener(rec.fn)

	// Not a Slack change.
	mustUpdate(t, f, settingsvc.CredentialsUpdate{
		LLM:      settingsvc.LLMUpdate{Provider: s("openai"), Key: setSecret(llmKey)},
		Langfuse: settingsvc.LangfuseUpdate{SecretKey: setSecret(lfSecret), Host: s("https://lf.example.com")},
	})
	if rec.count() != 0 {
		t.Fatalf("listener fired for a non-Slack change: %v", rec.calls)
	}

	// Slack bot token: signing secret and channel come from env.
	mustUpdate(t, f, settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{BotToken: setSecret(slackToken)}})
	if rec.count() != 1 || rec.calls[0] != [3]string{slackToken, "env-signing", "#env"} {
		t.Fatalf("after token change: %v", rec.calls)
	}

	// Channel alone also counts as a Slack change.
	mustUpdate(t, f, settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{Channel: s("#new")}})
	if rec.count() != 2 || rec.calls[1] != [3]string{slackToken, "env-signing", "#new"} {
		t.Fatalf("after channel change: %v", rec.calls)
	}

	// Mixed update fires once, with everything applied.
	mustUpdate(t, f, settingsvc.CredentialsUpdate{
		LLM:   settingsvc.LLMUpdate{Model: s("m1")},
		Slack: settingsvc.SlackUpdate{SigningSecret: setSecret(slackSecret), BotToken: clearSecret},
	})
	if rec.count() != 3 {
		t.Fatalf("mixed update fired %d times total, want 3", rec.count())
	}
	if rec.calls[2] != [3]string{"", slackSecret, "#new"} {
		t.Errorf("after mixed update: %v", rec.calls[2])
	}

	// A no-op Slack update and a rejected one do not fire it.
	mustUpdate(t, f, settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{Channel: s("#new"), BotToken: clearSecret}})
	_ = f.svc.UpdateCredentials(ctx, "admin-1", settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{BotToken: setSecret("not-a-slack-token")}})
	if rec.count() != 3 {
		t.Errorf("listener fired %d times total, want 3 (no-op and rejected updates must not fire)", rec.count())
	}
}

func TestSlackListener_RunsOutsideTheServiceLock(t *testing.T) {
	f := newFixture(t)
	finished := make(chan error, 1)
	f.svc.SetSlackListener(func(string, string, string) {
		// If the writer lock were still held this nested write would deadlock.
		finished <- f.svc.UpdateCredentials(ctx, "admin-1", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Model: s("nested")}})
	})
	go func() {
		if err := f.svc.UpdateCredentials(ctx, "admin-1", settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{Channel: s("#x")}}); err != nil {
			finished <- err
		}
	}()
	select {
	case err := <-finished:
		if err != nil {
			t.Errorf("nested update: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("deadlock: the listener ran while the service lock was held")
	}
}

func TestSlackListener_NilListenerIsFineAndCanBeReplaced(t *testing.T) {
	f := newFixture(t)
	mustUpdate(t, f, settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{Channel: s("#a")}}) // no listener registered
	var first, second recorder
	f.svc.SetSlackListener(first.fn)
	f.svc.SetSlackListener(second.fn)
	mustUpdate(t, f, settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{Channel: s("#b")}})
	if first.count() != 0 || second.count() != 1 {
		t.Errorf("first=%d second=%d, want 0 and 1", first.count(), second.count())
	}
	f.svc.SetSlackListener(nil)
	mustUpdate(t, f, settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{Channel: s("#c")}})
}

func TestCredentials_ConcurrentUpdatesAndReads(t *testing.T) {
	f := newFixture(t)
	var rec recorder
	f.svc.SetSlackListener(rec.fn)
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 25; i++ {
				_ = f.svc.UpdateCredentials(ctx, "admin", settingsvc.CredentialsUpdate{
					LLM:   settingsvc.LLMUpdate{Key: setSecret(fmt.Sprintf("sk-test-worker%d-iter%03d", w, i))},
					Slack: settingsvc.SlackUpdate{Channel: s(fmt.Sprintf("#c%d", i))},
				})
				_, _ = f.svc.CredentialsStatus(ctx)
				_, _, _, _ = f.svc.SlackEffective(ctx)
				f.svc.SetSlackListener(rec.fn)
			}
		}(w)
	}
	wg.Wait()
	if st := mustStatus(t, f); !st.LLM.Key.Set {
		t.Errorf("final state: %+v", st.LLM.Key)
	}
}

// --- validation hardening ------------------------------------------------------

func TestUpdateCredentials_HostValidationHardening(t *testing.T) {
	upd := func(host string) settingsvc.CredentialsUpdate {
		return settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{Host: s(host)}}
	}
	cases := []struct {
		name  string
		host  string
		valid bool
		leak  string
	}{
		{"plain host", "https://lf.example.com", true, ""},
		{"with port", "http://lf.svc.cluster.local:3000", true, ""},
		{"with path", "https://lf.example.com/langfuse", true, ""},
		{"ipv6 literal", "http://[::1]:3000", true, ""},
		{"empty clears", "", true, ""},

		// (a) a port is not a host
		{"port only", "https://:3000", false, ""},
		{"port only http", "http://:80/x", false, ""},
		{"userinfo and no host", "https://user@:3000", false, ""},
		// (b) query strings and fragments can carry tokens
		{"query", "https://lf.example.com?token=SECRETQUERY", false, "SECRETQUERY"},
		{"query on path", "https://lf.example.com/api?key=SECRETQUERY", false, "SECRETQUERY"},
		{"empty query", "https://lf.example.com/api?", false, ""},
		{"fragment", "https://lf.example.com#SECRETFRAG", false, "SECRETFRAG"},
		{"empty fragment", "https://lf.example.com/#", false, ""},
		// (e) length counts characters like the other fields
		{"512 runes ok", "https://" + strings.Repeat("\u00e9", 504), true, ""},
		{"513 runes", "https://" + strings.Repeat("\u00e9", 505), false, ""},
		// existing rules still hold
		{"userinfo", "https://user:USERINFOSECRET@lf.example.com", false, "USERINFOSECRET"},
		{"zero width in host", "https://lf.exam\u200bple.com", false, ""},
		{"space in path", "https://lf.example.com/a b", false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t)
			err := f.svc.UpdateCredentials(ctx, "admin-1", upd(c.host))
			if c.valid {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			var ve *settingsvc.ValidationError
			if !errors.Is(err, settingsvc.ErrInvalid) || !errors.As(err, &ve) || ve.Field != "langfuse.host" {
				t.Fatalf("err = %v, want a langfuse.host validation error", err)
			}
			if c.leak != "" && strings.Contains(err.Error(), c.leak) {
				t.Errorf("error echoes the URL: %q", err.Error())
			}
			if st := mustStatus(t, f); st.Langfuse.Host != "" {
				t.Errorf("rejected host was stored: %q", st.Langfuse.Host)
			}
		})
	}
}

// Characters that render as nothing (zero-width, bidi controls, BOM, soft
// hyphen, fillers) make a pasted value look right while being wrong, or make
// two different values look identical in the UI.
func TestUpdateCredentials_RejectsInvisibleAndFormatCharacters(t *testing.T) {
	invisible := map[string]string{
		"zero width space":      "\u200b",
		"zero width non-joiner": "\u200c",
		"zero width joiner":     "\u200d",
		"left-to-right mark":    "\u200e",
		"right-to-left mark":    "\u200f",
		"bidi override":         "\u202e",
		"bidi isolate":          "\u2066",
		"word joiner":           "\u2060",
		"byte order mark":       "\ufeff",
		"soft hyphen":           "\u00ad",
		"mongolian separator":   "\u180e",
		"hangul filler":         "\u3164",
		"halfwidth filler":      "\uffa0",
		"braille blank":         "\u2800",
	}
	fields := map[string]func(v string) settingsvc.CredentialsUpdate{
		"llm.key": func(v string) settingsvc.CredentialsUpdate {
			return settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret("sk-test-aaaa" + v + "bbbb1111")}}
		},
		"slack.bot_token": func(v string) settingsvc.CredentialsUpdate {
			return settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{BotToken: setSecret("xoxb-test-aaaa" + v + "bbbb")}}
		},
		"slack.signing_secret": func(v string) settingsvc.CredentialsUpdate {
			return settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{SigningSecret: setSecret("signing" + v + "secret1")}}
		},
		"langfuse.secret_key": func(v string) settingsvc.CredentialsUpdate {
			return settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{SecretKey: setSecret("sk-lf-test" + v + "xyz")}}
		},
		"llm.model": func(v string) settingsvc.CredentialsUpdate {
			return settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Model: s("claude" + v + "sonnet")}}
		},
		"slack.channel": func(v string) settingsvc.CredentialsUpdate {
			return settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{Channel: s("#sre" + v + "alerts")}}
		},
		"langfuse.public_key": func(v string) settingsvc.CredentialsUpdate {
			return settingsvc.CredentialsUpdate{Langfuse: settingsvc.LangfuseUpdate{PublicKey: s("pk-lf" + v + "abc")}}
		},
	}
	for field, build := range fields {
		for name, r := range invisible {
			t.Run(field+"/"+name, func(t *testing.T) {
				f := newFixture(t)
				err := f.svc.UpdateCredentials(ctx, "admin-1", build(r))
				var ve *settingsvc.ValidationError
				if !errors.Is(err, settingsvc.ErrInvalid) || !errors.As(err, &ve) || ve.Field != field {
					t.Fatalf("err = %v, want a %s validation error", err, field)
				}
				if metas, _ := f.mem.ListCredentialMeta(ctx); len(metas) != 0 {
					t.Errorf("stored: %+v", metas)
				}
			})
		}
	}
}

func TestUpdateCredentials_SlackChannelFormat(t *testing.T) {
	cases := []struct {
		channel string
		valid   bool
	}{
		{"#a", true},
		{"#sre-approvals", true},
		{"#a.b_c-d1", true},
		{"#" + strings.Repeat("a", 80), true},
		{"C0123456789", true},
		{"G12345678", true},
		{"D0ABCDEFGHIJKL", true},
		{"", true}, // clears; the env channel applies again

		{"#", false},
		{"#" + strings.Repeat("a", 81), false},
		{"#UPPER", false},
		{"#with space", false},
		{"# a", false},
		{"#a/b", false},
		{"#\u00fcber", false},
		{"general", false},
		{"@someone", false},
		{"C1234567", false}, // ID too short (needs 9+ characters in total)
		{"c0123456789", false},
		{"X0123456789", false},
		{"C0123456789!", false},
		{"C" + strings.Repeat("A", 200), false},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("%q", c.channel), func(t *testing.T) {
			f := newFixture(t)
			err := f.svc.UpdateCredentials(ctx, "admin-1", settingsvc.CredentialsUpdate{Slack: settingsvc.SlackUpdate{Channel: s(c.channel)}})
			if c.valid {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			var ve *settingsvc.ValidationError
			if !errors.Is(err, settingsvc.ErrInvalid) || !errors.As(err, &ve) || ve.Field != "slack.channel" {
				t.Fatalf("err = %v, want a slack.channel validation error", err)
			}
		})
	}
}

// --- redaction ---------------------------------------------------------------------

func TestSecretUpdate_MarshalJSONNeverEmitsTheValue(t *testing.T) {
	u := setSecret("JSONLEAK-sk-1234567890")
	b, err := json.Marshal(u)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "JSONLEAK") || strings.Contains(string(b), "1234567890") {
		t.Errorf("json leaks the value: %s", b)
	}
	if string(b) != `{"set":true,"clear":false}` {
		t.Errorf("json = %s", b)
	}
	for _, v := range []any{u, &u, []settingsvc.SecretUpdate{u}, map[string]settingsvc.SecretUpdate{"k": u}, fullUpdate(), &[]settingsvc.CredentialsUpdate{fullUpdate()}} {
		out, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"JSONLEAK", llmKey, slackToken, slackSecret, lfSecret} {
			if strings.Contains(string(out), secret) {
				t.Errorf("json.Marshal(%T) leaks %q: %s", v, secret, out)
			}
		}
	}
}

// logLine logs v through a real slog handler and returns what was written.
func logLine[H slog.Handler](newHandler func(io.Writer, *slog.HandlerOptions) H, key string, v any) string {
	var buf bytes.Buffer
	slog.New(newHandler(&buf, nil)).Info("event", key, v)
	return buf.String()
}

func TestSlackEnv_RedactsSecretsEverywhere(t *testing.T) {
	e := settingsvc.SlackEnv{Token: "xoxb-ENVTOKEN-leak0001", SigningSecret: "ENVSIGNING-leak0002", Channel: "#visible-channel"}
	outs := map[string]string{}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		outs[verb+" value"] = fmt.Sprintf(verb, e)
		outs[verb+" pointer"] = fmt.Sprintf(verb, &e)
		outs[verb+" nested"] = fmt.Sprintf(verb, struct{ E settingsvc.SlackEnv }{e})
	}
	outs["slog"] = slog.AnyValue(e).Resolve().String()
	outs["slog text handler"] = logLine(slog.NewTextHandler, "slack", e)
	outs["slog json handler"] = logLine(slog.NewJSONHandler, "slack", e)
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	outs["json"] = string(b)
	for where, out := range outs {
		if strings.Contains(out, "ENVTOKEN") || strings.Contains(out, "ENVSIGNING") || strings.Contains(out, "leak000") {
			t.Errorf("%s leaks a Slack secret: %s", where, out)
		}
		if !strings.Contains(out, "redacted") {
			t.Errorf("%s should say the secrets are redacted: %s", where, out)
		}
	}
	// The channel is not a secret and stays useful in logs.
	if !strings.Contains(fmt.Sprintf("%+v", e), "#visible-channel") {
		t.Errorf("channel should remain visible: %s", fmt.Sprintf("%+v", e))
	}
}

// fmt prints unexported fields by reflection and ignores their String
// methods, so the Service must not hold the env secrets in a printable type.
func TestService_FormattingNeverPrintsHeldSecrets(t *testing.T) {
	f := newFixture(t, func(o *opts) {
		o.slackEnv = settingsvc.SlackEnv{Token: "xoxb-SVCDUMP-leak0001", SigningSecret: "SVCDUMP-signing-leak0002", Channel: "#c"}
	})
	mustUpdate(t, f, settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret(llmKey)}})
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		out := fmt.Sprintf(verb, f.svc)
		if strings.Contains(out, "SVCDUMP") || strings.Contains(out, "leak000") || strings.Contains(out, llmKey) {
			t.Errorf("%s of the Service leaks a secret: %s", verb, out)
		}
	}
	b, err := json.Marshal(f.svc)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "SVCDUMP") {
		t.Errorf("json of the Service leaks: %s", b)
	}
	// And the value is still used: the env fallback works.
	tok, sec, _, err := f.svc.SlackEffective(ctx)
	if err != nil || tok != "xoxb-SVCDUMP-leak0001" || sec != "SVCDUMP-signing-leak0002" {
		t.Errorf("SlackEffective = %q %q %v", tok, sec, err)
	}
}

// --- ambiguous failures, cancelled requests, listener ordering ------------------------

func TestUpdateCredentials_WriteThatCommitsThenErrorsIsRolledBack(t *testing.T) {
	t.Run("secret", func(t *testing.T) {
		f := newFixture(t)
		mustUpdate(t, f, settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret("sk-test-OLDKEY-oooo0000")}})
		oldLLM := mustCred(t, f, "llm_api_key")
		f.fl.set(func() { f.fl.commitThenErrCred["slack_bot_token"] = errors.New("deadline exceeded after commit") })

		err := f.svc.UpdateCredentials(ctx, "admin-1", settingsvc.CredentialsUpdate{
			LLM:   settingsvc.LLMUpdate{Provider: s("openai"), Key: setSecret(llmKey)},
			Slack: settingsvc.SlackUpdate{BotToken: setSecret(slackToken)},
		})
		if err == nil || !strings.Contains(err.Error(), "deadline exceeded after commit") || !strings.Contains(err.Error(), "was rolled back") {
			t.Fatalf("err = %v", err)
		}
		if _, found, _ := f.mem.GetCredential(ctx, "slack_bot_token"); found {
			t.Error("the credential whose write committed before erroring survived")
		}
		now := mustCred(t, f, "llm_api_key")
		if string(now.Ciphertext) != string(oldLLM.Ciphertext) || string(now.Nonce) != string(oldLLM.Nonce) || now.Last4 != oldLLM.Last4 {
			t.Error("the earlier replaced credential was not restored")
		}
		if st := mustStatus(t, f); st.LLM.Provider != "" {
			t.Errorf("public settings not restored: %+v", st.LLM)
		}
		if len(f.mem.AuditEntries) != 1 { // only the setup update
			t.Errorf("audit entries = %d, want 1", len(f.mem.AuditEntries))
		}
	})
	t.Run("public settings", func(t *testing.T) {
		f := newFixture(t)
		mustUpdate(t, f, settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Provider: s("openai")}})
		f.fl.set(func() { f.fl.commitThenErrSetting = errors.New("deadline exceeded after commit") })
		err := f.svc.UpdateCredentials(ctx, "admin-1", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Provider: s("google")}})
		if err == nil || !strings.Contains(err.Error(), "was rolled back") {
			t.Fatalf("err = %v", err)
		}
		if st := mustStatus(t, f); st.LLM.Provider != "openai" {
			t.Errorf("provider = %q, want openai restored", st.LLM.Provider)
		}
	})
	t.Run("clear", func(t *testing.T) {
		f := newFixture(t)
		mustUpdate(t, f, settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: setSecret(llmKey)}})
		before := mustCred(t, f, "llm_api_key")
		// Clear goes through DeleteCredential; make the audit fail to force the undo.
		f.fl.set(func() { f.fl.auditErr = errors.New("audit down") })
		if err := f.svc.UpdateCredentials(ctx, "admin-1", settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Key: clearSecret}}); err == nil {
			t.Fatal("expected an error")
		}
		after := mustCred(t, f, "llm_api_key")
		if string(after.Ciphertext) != string(before.Ciphertext) {
			t.Error("cleared credential not restored")
		}
	})
}

func TestUpdateCredentials_RollbackSurvivesACancelledRequestContext(t *testing.T) {
	f := newFixture(t)
	mustUpdate(t, f, settingsvc.CredentialsUpdate{LLM: settingsvc.LLMUpdate{Provider: s("openai"), Key: setSecret("sk-test-OLDKEY-oooo0000")}})
	before := mustStatus(t, f)
	oldLLM := mustCred(t, f, "llm_api_key")

	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var rec recorder
	f.svc.SetSlackListener(rec.fn)
	f.fl.set(func() {
		f.fl.onAudit = func(context.Context) error { cancel(); return errors.New("audit write interrupted") }
	})
	err := f.svc.UpdateCredentials(rctx, "admin-1", settingsvc.CredentialsUpdate{
		LLM:   settingsvc.LLMUpdate{Provider: s("google"), Key: setSecret(llmKey)},
		Slack: settingsvc.SlackUpdate{BotToken: setSecret(slackToken)},
	})
	if err == nil || !strings.Contains(err.Error(), "was rolled back") {
		t.Fatalf("err = %v, want a confirmed rollback", err)
	}
	if after := mustStatus(t, f); after != before {
		t.Errorf("state stranded after cancellation\nbefore %+v\n after %+v", before, after)
	}
	if now := mustCred(t, f, "llm_api_key"); string(now.Ciphertext) != string(oldLLM.Ciphertext) {
		t.Error("replaced credential not restored")
	}
	if _, found, _ := f.mem.GetCredential(ctx, "slack_bot_token"); found {
		t.Error("new credential survived the rollback")
	}
	if rec.count() != 0 {
		t.Error("listener fired for a rolled-back update")
	}
}

// The client hanging up after the commit must not swallow the notification:
// the Slack client would otherwise keep the old token until restart.
func TestSlackListener_StillNotifiedWhenTheRequestContextIsCancelledAfterCommit(t *testing.T) {
	f := newFixture(t)
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var rec recorder
	f.svc.SetSlackListener(rec.fn)
	// The audit write lands, then the request context is cancelled.
	f.fl.set(func() {
		f.fl.onAudit = func(c context.Context) error {
			err := f.mem.WriteSystemAudit(context.Background(), "admin-1", "settings_credentials_updated", map[string]any{})
			cancel()
			return err
		}
	})
	if err := f.svc.UpdateCredentials(rctx, "admin-1", settingsvc.CredentialsUpdate{
		Slack: settingsvc.SlackUpdate{BotToken: setSecret(slackToken), SigningSecret: setSecret(slackSecret), Channel: s("#after-cancel")},
	}); err != nil {
		t.Fatalf("a committed update must succeed: %v", err)
	}
	if rec.count() != 1 || rec.calls[0] != [3]string{slackToken, slackSecret, "#after-cancel"} {
		t.Errorf("listener calls = %v, want the committed values", rec.calls)
	}
}

// The values handed to the listener are computed under the writer lock, right
// after that writer's own commit, so they are never another writer's, and
// deliveries follow commit order. Each writer's channels are strictly
// increasing, so a delivery that arrived late or out of order would show up.
func TestSlackListener_ConcurrentUpdatesDeliverOwnCommittedValuesInOrder(t *testing.T) {
	f := newFixture(t)
	var rec recorder
	f.svc.SetSlackListener(rec.fn)
	const workers, iters = 6, 30
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				err := f.svc.UpdateCredentials(ctx, "admin", settingsvc.CredentialsUpdate{
					Slack: settingsvc.SlackUpdate{Channel: s(fmt.Sprintf("#w%d-i%03d", w, i))},
				})
				if err != nil {
					t.Errorf("worker %d iteration %d: %v", w, i, err)
					return
				}
			}
		}(w)
	}
	wg.Wait()

	rec.mu.Lock()
	calls := append([][3]string(nil), rec.calls...)
	rec.mu.Unlock()
	if len(calls) == 0 {
		t.Fatal("listener never fired")
	}
	last := map[int]int{}
	for _, c := range calls {
		var w, i int
		if _, err := fmt.Sscanf(c[2], "#w%d-i%d", &w, &i); err != nil {
			t.Fatalf("listener received a channel nobody wrote: %q", c[2])
		}
		if prev, seen := last[w]; seen && i <= prev {
			t.Fatalf("worker %d: iteration %d delivered after %d (out of commit order)", w, i, prev)
		}
		last[w] = i
	}
	_, _, finalChannel, err := f.svc.SlackEffective(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := calls[len(calls)-1][2]; got != finalChannel {
		t.Errorf("last delivery %q, but the final stored channel is %q", got, finalChannel)
	}
}
