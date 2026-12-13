package store_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"sre-platform/backend/internal/secretbox"
	"sre-platform/backend/internal/settingsvc"
	"sre-platform/backend/internal/store"
)

func contractOAuthSignup(t *testing.T, s store.Full) {
	ctx := t.Context()
	if _, err := s.CreateOAuthUser(ctx, "github", "first", "first@example.com", "First"); !errors.Is(err, store.ErrSetupRequired) {
		t.Fatalf("empty-system OAuth signup returned %v, want setup required", err)
	}
	_, err := s.CreateFirstAdmin(ctx, "admin@example.com", "hash", "Admin")
	noErr(t, err)

	user, err := s.CreateOAuthUser(ctx, "github", "connected", "new@example.com", "New")
	noErr(t, err)
	linked, err := s.UserByOAuthIdentity(ctx, "github", "connected")
	noErr(t, err)
	if user.ID != linked.ID || linked.Role != store.RoleViewer || linked.PasswordHash != "" {
		t.Fatal("OAuth identity did not resolve to the new passwordless viewer")
	}

	// The user insert succeeds, but the existing identity forces the second
	// write to fail. The email must be usable by a subsequent signup.
	if _, err := s.CreateOAuthUser(ctx, "github", "connected", "retry@example.com", "Retry"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate identity returned %v, want conflict", err)
	}
	if _, err := s.UserByEmail(ctx, "retry@example.com"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("failed signup left an account behind: %v", err)
	}
	_, err = s.CreateOAuthUser(ctx, "github", "retry", "retry@example.com", "Retry")
	noErr(t, err)
}

func TestPostgresCredentials_ConcurrentRuntimeReadSeesCommittedPair(t *testing.T) {
	s := pgHarness.freshStore(t, testDSN(t))
	writer := s.(store.CredentialSnapshots)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	box, err := secretbox.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	noErr(t, err)
	svc := settingsvc.New(s, box, nil, settingsvc.Defaults{}, settingsvc.EnvPresence{})
	oldHost, newHost := "https://old.example.com", "https://new.example.com"
	oldSecret, newSecret := "test-secret-original", "test-secret-replacement"
	noErr(t, svc.UpdateCredentials(ctx, "", settingsvc.CredentialsUpdate{
		Langfuse: settingsvc.LangfuseUpdate{Host: &oldHost, SecretKey: settingsvc.SecretUpdate{Set: true, Value: oldSecret}},
	}))

	publicWritten, release := make(chan struct{}), make(chan struct{})
	allowCommit := sync.OnceFunc(func() { close(release) })
	defer allowCommit()
	result := make(chan error, 1)
	go func() {
		result <- writer.UpdateCredentialSnapshot(ctx, func(txCtx context.Context) error {
			data := json.RawMessage(`{"langfuse_host":"https://new.example.com"}`)
			if err := s.PutSetting(txCtx, "credentials_public", data, ""); err != nil {
				return err
			}
			close(publicWritten)
			<-release
			name := settingsvc.CredLangfuseSecretKey
			ciphertext, nonce, version, err := box.Seal(name, []byte(newSecret))
			if err != nil {
				return err
			}
			return s.PutCredential(txCtx, name, ciphertext, nonce, version, secretbox.Last4(newSecret), "")
		})
	}()
	select {
	case <-publicWritten:
	case err := <-result:
		t.Fatalf("writer ended before updating the public setting: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	assertPair := func(host, secret string) {
		t.Helper()
		rc, err := svc.RuntimeConfig(ctx)
		noErr(t, err)
		if rc.Langfuse.Host != host || rc.Langfuse.SecretKey != secret {
			t.Errorf("runtime returned a different destination or secret than the committed pair: %v", rc.Langfuse)
		}
	}
	assertPair(oldHost, oldSecret)
	allowCommit()
	noErr(t, <-result)
	assertPair(newHost, newSecret)
}

func TestPostgresCredentials_AuditFailureRollsBackDestinationAndSecret(t *testing.T) {
	s := pgHarness.freshStore(t, testDSN(t))
	ctx := t.Context()
	box, err := secretbox.New(base64.StdEncoding.EncodeToString(make([]byte, 32)))
	noErr(t, err)
	svc := settingsvc.New(s, box, nil, settingsvc.Defaults{}, settingsvc.EnvPresence{})
	oldHost, newHost := "https://old.example.com", "https://new.example.com"
	oldSecret, newSecret := "test-secret-original", "test-secret-replacement"
	update := func(host, secret string) error {
		return svc.UpdateCredentials(ctx, "", settingsvc.CredentialsUpdate{
			Langfuse: settingsvc.LangfuseUpdate{Host: &host, SecretKey: settingsvc.SecretUpdate{Set: true, Value: secret}},
		})
	}
	noErr(t, update(oldHost, oldSecret))
	_, err = pgHarness.pool.Exec(ctx, `
		CREATE FUNCTION refuse_credential_audit() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			RAISE EXCEPTION 'audit unavailable';
		END;
		$$;
		CREATE TRIGGER refuse_credential_audit BEFORE INSERT ON audit_log
		FOR EACH ROW EXECUTE FUNCTION refuse_credential_audit()`)
	noErr(t, err)
	t.Cleanup(func() {
		_, err := pgHarness.pool.Exec(context.Background(),
			`DROP TRIGGER refuse_credential_audit ON audit_log; DROP FUNCTION refuse_credential_audit()`)
		noErr(t, err)
	})
	if err := update(newHost, newSecret); err == nil {
		t.Fatal("credential update succeeded despite audit failure")
	}
	rc, err := svc.RuntimeConfig(ctx)
	noErr(t, err)
	if rc.Langfuse.Host != oldHost || rc.Langfuse.SecretKey != oldSecret {
		t.Fatalf("runtime did not retain the previous committed pair: %v", rc.Langfuse)
	}
}
