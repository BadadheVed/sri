package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"sre-platform/backend/internal/store"
)

// One behavioural suite runs against both implementations of store.Full, so
// the in-memory fake the handler tests use cannot drift from what Postgres does.

func TestMain(m *testing.M) {
	code := m.Run()
	pgHarness.close()
	os.Exit(code)
}

func TestContract_MemoryStore(t *testing.T) {
	runContract(t, func(t *testing.T) store.Full { return store.NewMemoryStore() })
}

func TestContract_PostgresStore(t *testing.T) {
	dsn := testDSN(t) // skips when DATABASE_URL is unset
	runContract(t, func(t *testing.T) store.Full { return pgHarness.freshStore(t, dsn) })
}

func runContract(t *testing.T, newStore func(t *testing.T) store.Full) {
	cases := []struct {
		name string
		fn   func(t *testing.T, s store.Full)
	}{
		{"first admin once then setup closed", contractFirstAdminOnce},
		{"first admin refused when any user exists", contractFirstAdminRefusedAfterViewer},
		{"concurrent first admin has one winner", contractFirstAdminConcurrent},
		{"email is unique case-insensitively", contractEmailUnique},
		{"user lookup by id", contractUserByID},
		{"session create lookup and expiry", contractSessionLifecycle},
		{"session touch extends expiry", contractSessionTouch},
		{"session delete and delete all for user", contractSessionDelete},
		{"disabled user session is not found", contractSessionDisabledUser},
		{"oauth identity link and conflict", contractOAuth},
		{"in-cluster seed is idempotent", contractInClusterSeed},
		{"in-cluster seed refused when an agent owns the name", contractInClusterSeedNameTaken},
		{"agent cluster create list and conflict", contractAgentClusters},
		{"cluster health update", contractClusterHealth},
		{"cluster lookup by agent token hash", contractClusterTokenLookup},
		{"rotate and delete refuse in-cluster", contractClusterRotateDelete},
		{"settings put get overwrite", contractSettings},
		{"credentials put get delete list", contractCredentials},
		{"system audit has no incident", contractSystemAudit},
		{"incident list ordering and fields", contractListIncidents},
		{"incident list filters", contractListFilters},
		{"incident list limit default and cap", contractListLimit},
		{"incident detail contents", contractIncidentDetail},
		{"overview counts", contractOverviewCounts},
		{"overview mttr is nil without resolved incidents", contractOverviewMTTRNil},
		{"overview mttr median", contractOverviewMTTRMedian},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			c.fn(t, newStore(t))
		})
	}
}

// ---- auth -------------------------------------------------------------

func contractFirstAdminOnce(t *testing.T, s store.Full) {
	ctx := context.Background()
	u, err := s.CreateFirstAdmin(ctx, "Admin@Example.com", "hash-1", "Ada")
	noErr(t, err)
	if u.ID == "" || u.Role != "admin" || u.Email != "Admin@Example.com" || u.DisplayName != "Ada" || u.PasswordHash != "hash-1" {
		t.Fatalf("unexpected first admin: %+v", u)
	}
	if u.DisabledAt != nil || u.CreatedAt.IsZero() {
		t.Fatalf("new user should be enabled with a creation time: %+v", u)
	}

	_, err = s.CreateFirstAdmin(ctx, "second@example.com", "hash-2", "Second")
	if !errors.Is(err, store.ErrSetupClosed) {
		t.Fatalf("second CreateFirstAdmin = %v, want ErrSetupClosed", err)
	}
	n, err := s.CountUsers(ctx)
	noErr(t, err)
	if n != 1 {
		t.Fatalf("CountUsers = %d, want 1", n)
	}
}

func contractFirstAdminRefusedAfterViewer(t *testing.T, s store.Full) {
	ctx := context.Background()
	_, err := s.CreateUser(ctx, "viewer@example.com", "h", "Vee", "viewer")
	noErr(t, err)
	_, err = s.CreateFirstAdmin(ctx, "admin@example.com", "h", "Ada")
	if !errors.Is(err, store.ErrSetupClosed) {
		t.Fatalf("CreateFirstAdmin with an existing viewer = %v, want ErrSetupClosed", err)
	}
}

func contractFirstAdminConcurrent(t *testing.T, s store.Full) {
	const workers = 16
	ctx := context.Background()
	var (
		wg       sync.WaitGroup
		start    = make(chan struct{})
		mu       sync.Mutex
		winners  int
		closed   int
		failures []error
	)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			// Distinct emails: the unique index alone must not be what stops
			// the losers, because real racers will not share an email.
			_, err := s.CreateFirstAdmin(ctx, fmt.Sprintf("racer-%d@example.com", i), "h", "Racer")
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				winners++
			case errors.Is(err, store.ErrSetupClosed):
				closed++
			default:
				failures = append(failures, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if len(failures) > 0 {
		t.Fatalf("unexpected errors from racers: %v", failures)
	}
	if winners != 1 || closed != workers-1 {
		t.Fatalf("winners=%d closed=%d, want 1 and %d", winners, closed, workers-1)
	}
	n, err := s.CountUsers(ctx)
	noErr(t, err)
	if n != 1 {
		t.Fatalf("CountUsers = %d, want exactly 1 admin", n)
	}
}

func contractEmailUnique(t *testing.T, s store.Full) {
	ctx := context.Background()
	admin, err := s.CreateFirstAdmin(ctx, "admin@example.com", "h", "Ada")
	noErr(t, err)
	bob, err := s.CreateUser(ctx, "Bob@Example.com", "bob-hash", "Bob", "viewer")
	noErr(t, err)
	if bob.Role != "viewer" || bob.Email != "Bob@Example.com" {
		t.Fatalf("unexpected user: %+v", bob)
	}

	for _, dup := range []string{"bob@example.com", "BOB@EXAMPLE.COM", "ADMIN@example.com"} {
		if _, err := s.CreateUser(ctx, dup, "h", "Dup", "viewer"); !errors.Is(err, store.ErrEmailTaken) {
			t.Errorf("CreateUser(%q) = %v, want ErrEmailTaken", dup, err)
		}
	}

	got, err := s.UserByEmail(ctx, "BOB@example.COM")
	noErr(t, err)
	if got.ID != bob.ID || got.PasswordHash != "bob-hash" {
		t.Fatalf("UserByEmail returned %+v, want bob %+v", got, bob)
	}
	got, err = s.UserByEmail(ctx, "Admin@Example.com")
	noErr(t, err)
	if got.ID != admin.ID {
		t.Fatalf("UserByEmail returned %+v, want admin %+v", got, admin)
	}
	if _, err := s.UserByEmail(ctx, "nobody@example.com"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("UserByEmail(unknown) = %v, want ErrNotFound", err)
	}

	// An OAuth-only user has no password hash and still reads back cleanly.
	oauthOnly, err := s.CreateUser(ctx, "sso@example.com", "", "Sso", "viewer")
	noErr(t, err)
	if oauthOnly.PasswordHash != "" {
		t.Fatalf("OAuth-only user has hash %q", oauthOnly.PasswordHash)
	}
	got, err = s.UserByEmail(ctx, "sso@example.com")
	noErr(t, err)
	if got.PasswordHash != "" {
		t.Fatalf("OAuth-only user reads back hash %q", got.PasswordHash)
	}

	if _, err := s.CreateUser(ctx, "root@example.com", "h", "Root", "superuser"); err == nil || errors.Is(err, store.ErrEmailTaken) {
		t.Fatalf("CreateUser with an unknown role = %v, want a validation error", err)
	}
}

func contractUserByID(t *testing.T, s store.Full) {
	ctx := context.Background()
	u, err := s.CreateUser(ctx, "carol@example.com", "h", "Carol", "viewer")
	noErr(t, err)
	got, err := s.UserByID(ctx, u.ID)
	noErr(t, err)
	if got.Email != "carol@example.com" || got.DisplayName != "Carol" {
		t.Fatalf("UserByID returned %+v", got)
	}
	for _, id := range []string{"00000000-0000-0000-0000-000000000000", "not-a-uuid", ""} {
		if _, err := s.UserByID(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("UserByID(%q) = %v, want ErrNotFound", id, err)
		}
	}
}

func contractSessionLifecycle(t *testing.T, s store.Full) {
	ctx := context.Background()
	u := addUser(t, s, "dave@example.com", "viewer")
	now := time.Now().UTC().Truncate(time.Microsecond)
	expires := now.Add(time.Hour)
	hash := []byte("token-hash-1-padded-to-32-bytes!")

	noErr(t, s.CreateSession(ctx, u.ID, hash, expires, "curl/8"))

	sess, got, err := s.SessionByTokenHash(ctx, hash, now.Add(time.Minute))
	noErr(t, err)
	if sess.UserID != u.ID || got.ID != u.ID || got.Email != "dave@example.com" {
		t.Fatalf("session/user mismatch: %+v %+v", sess, got)
	}
	sameTime(t, "ExpiresAt", sess.ExpiresAt, expires)
	if sess.CreatedAt.IsZero() || sess.LastSeenAt.IsZero() {
		t.Fatalf("session timestamps not set: %+v", sess)
	}

	if _, _, err := s.SessionByTokenHash(ctx, hash, expires.Add(time.Second)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expired session = %v, want ErrNotFound", err)
	}
	if _, _, err := s.SessionByTokenHash(ctx, []byte("unknown-token-hash-32-bytes-long"), now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown session = %v, want ErrNotFound", err)
	}
	if err := s.CreateSession(ctx, u.ID, hash, expires, "dup"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate token hash = %v, want ErrConflict", err)
	}
	if err := s.CreateSession(ctx, "00000000-0000-0000-0000-000000000000", []byte("other-hash-padded-to-32-bytes!!!"), expires, ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("session for unknown user = %v, want ErrNotFound", err)
	}
}

func contractSessionTouch(t *testing.T, s store.Full) {
	ctx := context.Background()
	u := addUser(t, s, "erin@example.com", "viewer")
	now := time.Now().UTC().Truncate(time.Microsecond)
	hash := []byte("touch-hash-padded-to-32-bytes!!!")
	noErr(t, s.CreateSession(ctx, u.ID, hash, now.Add(time.Hour), ""))

	later := now.Add(30 * time.Minute)
	newExpiry := later.Add(2 * time.Hour)
	noErr(t, s.TouchSession(ctx, hash, later, newExpiry))

	// Past the original expiry but inside the extended one.
	sess, _, err := s.SessionByTokenHash(ctx, hash, now.Add(90*time.Minute))
	noErr(t, err)
	sameTime(t, "LastSeenAt", sess.LastSeenAt, later)
	sameTime(t, "ExpiresAt", sess.ExpiresAt, newExpiry)
}

func contractSessionDelete(t *testing.T, s store.Full) {
	ctx := context.Background()
	a := addUser(t, s, "a@example.com", "viewer")
	b := addUser(t, s, "b@example.com", "viewer")
	now := time.Now().UTC()
	exp := now.Add(time.Hour)
	a1, a2, b1 := []byte("a1-hash-padded-to-32-bytes-long!"), []byte("a2-hash-padded-to-32-bytes-long!"), []byte("b1-hash-padded-to-32-bytes-long!")
	noErr(t, s.CreateSession(ctx, a.ID, a1, exp, ""))
	noErr(t, s.CreateSession(ctx, a.ID, a2, exp, ""))
	noErr(t, s.CreateSession(ctx, b.ID, b1, exp, ""))

	noErr(t, s.DeleteSession(ctx, a1))
	if _, _, err := s.SessionByTokenHash(ctx, a1, now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted session = %v, want ErrNotFound", err)
	}
	if _, _, err := s.SessionByTokenHash(ctx, a2, now); err != nil {
		t.Fatalf("sibling session should survive DeleteSession: %v", err)
	}
	// Logging out twice (or with a stale cookie) is not an error.
	noErr(t, s.DeleteSession(ctx, a1))

	noErr(t, s.DeleteUserSessions(ctx, a.ID))
	if _, _, err := s.SessionByTokenHash(ctx, a2, now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("session after DeleteUserSessions = %v, want ErrNotFound", err)
	}
	if _, _, err := s.SessionByTokenHash(ctx, b1, now); err != nil {
		t.Fatalf("other user's session must survive DeleteUserSessions: %v", err)
	}
}

func contractSessionDisabledUser(t *testing.T, s store.Full) {
	ctx := context.Background()
	u := addUser(t, s, "frank@example.com", "viewer")
	now := time.Now().UTC()
	hash := []byte("disabled-hash-padded-to-32-byte!")
	noErr(t, s.CreateSession(ctx, u.ID, hash, now.Add(time.Hour), ""))
	if _, _, err := s.SessionByTokenHash(ctx, hash, now); err != nil {
		t.Fatalf("session should be valid before the user is disabled: %v", err)
	}

	disableUser(t, s, u.ID)

	if _, _, err := s.SessionByTokenHash(ctx, hash, now); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("session of a disabled user = %v, want ErrNotFound", err)
	}
	got, err := s.UserByID(ctx, u.ID)
	noErr(t, err)
	if got.DisabledAt == nil {
		t.Fatal("UserByID should report DisabledAt for a disabled user")
	}
}

func contractOAuth(t *testing.T, s store.Full) {
	ctx := context.Background()
	u1 := addUser(t, s, "gh1@example.com", "viewer")
	u2 := addUser(t, s, "gh2@example.com", "viewer")

	if _, err := s.UserByOAuthIdentity(ctx, "github", "12345"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unlinked identity = %v, want ErrNotFound", err)
	}
	noErr(t, s.LinkOAuthIdentity(ctx, "github", "12345", u1.ID))
	got, err := s.UserByOAuthIdentity(ctx, "github", "12345")
	noErr(t, err)
	if got.ID != u1.ID {
		t.Fatalf("identity resolves to %q, want %q", got.ID, u1.ID)
	}

	if err := s.LinkOAuthIdentity(ctx, "github", "12345", u2.ID); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("relinking an identity to another user = %v, want ErrConflict", err)
	}
	got, err = s.UserByOAuthIdentity(ctx, "github", "12345")
	noErr(t, err)
	if got.ID != u1.ID {
		t.Fatalf("conflicting link must not change the owner, got %q", got.ID)
	}

	// The same subject under another provider is a different identity.
	noErr(t, s.LinkOAuthIdentity(ctx, "google", "12345", u2.ID))
	got, err = s.UserByOAuthIdentity(ctx, "google", "12345")
	noErr(t, err)
	if got.ID != u2.ID {
		t.Fatalf("google identity resolves to %q, want %q", got.ID, u2.ID)
	}

	if err := s.LinkOAuthIdentity(ctx, "github", "99999", "00000000-0000-0000-0000-000000000000"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("linking to an unknown user = %v, want ErrNotFound", err)
	}
}

// ---- clusters ----------------------------------------------------------

func contractInClusterSeed(t *testing.T, s store.Full) {
	ctx := context.Background()
	first, err := s.UpsertInClusterCluster(ctx, "primary")
	noErr(t, err)
	if first.ID == "" || first.Mode != "in_cluster" || first.Name != "primary" || first.CreatedAt.IsZero() {
		t.Fatalf("unexpected seeded cluster: %+v", first)
	}
	if len(first.AgentTokenHash) != 0 {
		t.Fatalf("in-cluster cluster must not carry an agent token: %+v", first)
	}

	again, err := s.UpsertInClusterCluster(ctx, "primary")
	noErr(t, err)
	if again.ID != first.ID {
		t.Fatalf("second seed created a new row: %q vs %q", again.ID, first.ID)
	}
	// A restart with a different configured name must not add a second row.
	renamed, err := s.UpsertInClusterCluster(ctx, "renamed")
	noErr(t, err)
	if renamed.ID != first.ID {
		t.Fatalf("seed with another name created a new row: %q vs %q", renamed.ID, first.ID)
	}

	// Concurrent startups of several replicas still end with exactly one row.
	var wg sync.WaitGroup
	ids := make([]string, 8)
	errs := make([]error, 8)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c, err := s.UpsertInClusterCluster(ctx, "primary")
			ids[i], errs[i] = c.ID, err
		}(i)
	}
	wg.Wait()
	for i := range ids {
		if errs[i] != nil || ids[i] != first.ID {
			t.Fatalf("concurrent seed %d: id=%q err=%v, want id %q", i, ids[i], errs[i], first.ID)
		}
	}

	list, err := s.ListClusters(ctx)
	noErr(t, err)
	inCluster := 0
	for _, c := range list {
		if c.Mode == "in_cluster" {
			inCluster++
		}
	}
	if inCluster != 1 {
		t.Fatalf("%d in_cluster rows, want exactly 1", inCluster)
	}
}

func contractInClusterSeedNameTaken(t *testing.T, s store.Full) {
	ctx := context.Background()
	_, err := s.CreateAgentCluster(ctx, "taken", "production", []byte("taken-hash-padded-to-32-bytes!!!"))
	noErr(t, err)
	if _, err := s.UpsertInClusterCluster(ctx, "taken"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("seeding over an agent cluster's name = %v, want ErrConflict", err)
	}
}

func contractAgentClusters(t *testing.T, s store.Full) {
	ctx := context.Background()
	hash := []byte("zeta-hash-padded-to-32-bytes-lng")
	c, err := s.CreateAgentCluster(ctx, "zeta", "production", hash)
	noErr(t, err)
	if c.ID == "" || c.Name != "zeta" || c.Environment != "production" || c.Mode != "agent" || c.Status != "pending" {
		t.Fatalf("unexpected agent cluster: %+v", c)
	}
	if c.NodeCount != nil || c.LastSeen != nil || c.K8sVersion != "" {
		t.Fatalf("new agent cluster should have no health data: %+v", c)
	}
	if string(c.AgentTokenHash) != string(hash) {
		t.Fatalf("token hash not stored: %q", c.AgentTokenHash)
	}

	if _, err := s.CreateAgentCluster(ctx, "zeta", "staging", []byte("other-hash-padded-to-32-bytes!!!")); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate name = %v, want ErrConflict", err)
	}
	if _, err := s.CreateAgentCluster(ctx, "beta", "qa", []byte("beta-hash-padded-to-32-bytes-lng")); err == nil || errors.Is(err, store.ErrConflict) {
		t.Fatalf("unknown environment = %v, want a validation error", err)
	}
	if _, err := s.CreateAgentCluster(ctx, "gamma", "staging", nil); err == nil || errors.Is(err, store.ErrConflict) {
		t.Fatalf("empty token hash = %v, want a validation error", err)
	}

	_, err = s.CreateAgentCluster(ctx, "alpha", "development", []byte("alpha-hash-padded-to-32-bytes-ln"))
	noErr(t, err)
	_, err = s.UpsertInClusterCluster(ctx, "main")
	noErr(t, err)

	list, err := s.ListClusters(ctx)
	noErr(t, err)
	var names []string
	for _, cl := range list {
		names = append(names, cl.Name)
	}
	if want := []string{"main", "alpha", "zeta"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("ListClusters order = %v, want in_cluster first then by name %v", names, want)
	}

	got, err := s.ClusterByID(ctx, c.ID)
	noErr(t, err)
	if got.Name != "zeta" {
		t.Fatalf("ClusterByID returned %+v", got)
	}
	for _, id := range []string{"00000000-0000-0000-0000-000000000000", "not-a-uuid"} {
		if _, err := s.ClusterByID(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("ClusterByID(%q) = %v, want ErrNotFound", id, err)
		}
	}
}

func contractClusterHealth(t *testing.T, s store.Full) {
	ctx := context.Background()
	c, err := s.CreateAgentCluster(ctx, "edge", "staging", []byte("edge-hash-padded-to-32-bytes-lng"))
	noErr(t, err)
	seen := time.Now().UTC().Truncate(time.Microsecond)

	noErr(t, s.UpdateClusterHealth(ctx, c.ID, "connected", "v1.34.0", 3, seen))
	got, err := s.ClusterByID(ctx, c.ID)
	noErr(t, err)
	if got.Status != "connected" || got.K8sVersion != "v1.34.0" || got.NodeCount == nil || *got.NodeCount != 3 || got.LastSeen == nil {
		t.Fatalf("health not recorded: %+v", got)
	}
	sameTime(t, "LastSeen", *got.LastSeen, seen)

	if err := s.UpdateClusterHealth(ctx, c.ID, "exploding", "v1", 1, seen); err == nil {
		t.Fatal("an unknown status should be rejected")
	}
	if err := s.UpdateClusterHealth(ctx, "00000000-0000-0000-0000-000000000000", "connected", "v1", 1, seen); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("health update for a missing cluster = %v, want ErrNotFound", err)
	}
}

func contractClusterTokenLookup(t *testing.T, s store.Full) {
	ctx := context.Background()
	hash := []byte("lookup-hash-padded-to-32-bytes!!")
	c, err := s.CreateAgentCluster(ctx, "lookup", "development", hash)
	noErr(t, err)
	_, err = s.UpsertInClusterCluster(ctx, "main")
	noErr(t, err)

	got, err := s.ClusterByAgentTokenHash(ctx, hash)
	noErr(t, err)
	if got.ID != c.ID {
		t.Fatalf("token resolves to %q, want %q", got.ID, c.ID)
	}
	for name, h := range map[string][]byte{"unknown": []byte("unknown-hash-padded-to-32-bytes!"), "nil": nil, "empty": {}} {
		if _, err := s.ClusterByAgentTokenHash(ctx, h); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s hash = %v, want ErrNotFound (the in-cluster row has no token)", name, err)
		}
	}
}

func contractClusterRotateDelete(t *testing.T, s store.Full) {
	ctx := context.Background()
	in, err := s.UpsertInClusterCluster(ctx, "main")
	noErr(t, err)
	oldHash := []byte("old-hash-padded-to-32-bytes-long")
	newHash := []byte("new-hash-padded-to-32-bytes-long")
	agent, err := s.CreateAgentCluster(ctx, "remote", "production", oldHash)
	noErr(t, err)

	noErr(t, s.RotateAgentToken(ctx, agent.ID, newHash))
	if _, err := s.ClusterByAgentTokenHash(ctx, oldHash); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("old token after rotation = %v, want ErrNotFound", err)
	}
	if got, err := s.ClusterByAgentTokenHash(ctx, newHash); err != nil || got.ID != agent.ID {
		t.Fatalf("new token lookup = %+v, %v", got, err)
	}

	zero := "00000000-0000-0000-0000-000000000000"
	if err := s.RotateAgentToken(ctx, in.ID, newHash); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("rotate in-cluster = %v, want ErrConflict", err)
	}
	if err := s.RotateAgentToken(ctx, zero, newHash); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("rotate missing = %v, want ErrNotFound", err)
	}
	if err := s.DeleteCluster(ctx, in.ID); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("delete in-cluster = %v, want ErrConflict", err)
	}
	if _, err := s.ClusterByID(ctx, in.ID); err != nil {
		t.Fatalf("in-cluster row must survive a refused delete: %v", err)
	}
	if err := s.DeleteCluster(ctx, zero); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("delete missing = %v, want ErrNotFound", err)
	}

	noErr(t, s.DeleteCluster(ctx, agent.ID))
	if _, err := s.ClusterByID(ctx, agent.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted cluster = %v, want ErrNotFound", err)
	}
	if err := s.DeleteCluster(ctx, agent.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("second delete = %v, want ErrNotFound", err)
	}
}

// ---- settings ----------------------------------------------------------

func contractSettings(t *testing.T, s store.Full) {
	ctx := context.Background()
	admin := addUser(t, s, "settings-admin@example.com", "admin")

	if _, found, err := s.GetSetting(ctx, "remediation"); err != nil || found {
		t.Fatalf("missing setting: found=%v err=%v", found, err)
	}
	noErr(t, s.PutSetting(ctx, "remediation", json.RawMessage(`{"mode":"manual","max_auto_remediations":5}`), admin.ID))
	v, found, err := s.GetSetting(ctx, "remediation")
	noErr(t, err)
	if !found {
		t.Fatal("setting not found after put")
	}
	jsonEqual(t, v, `{"mode":"manual","max_auto_remediations":5}`)

	// Overwrite, attributed to nobody (stored as NULL).
	noErr(t, s.PutSetting(ctx, "remediation", json.RawMessage(`{"mode":"auto","max_auto_remediations":2}`), ""))
	v, _, err = s.GetSetting(ctx, "remediation")
	noErr(t, err)
	jsonEqual(t, v, `{"mode":"auto","max_auto_remediations":2}`)

	if err := s.PutSetting(ctx, "broken", json.RawMessage(`{not json`), ""); err == nil {
		t.Fatal("invalid JSON should be rejected")
	}
	if _, found, _ := s.GetSetting(ctx, "broken"); found {
		t.Fatal("rejected value must not be stored")
	}
}

func contractCredentials(t *testing.T, s store.Full) {
	ctx := context.Background()
	if _, found, err := s.GetCredential(ctx, "slack_bot_token"); err != nil || found {
		t.Fatalf("missing credential: found=%v err=%v", found, err)
	}

	noErr(t, s.PutCredential(ctx, "slack_bot_token", []byte("cipher-1"), []byte("nonce-1-1234"), 1, "abcd", ""))
	noErr(t, s.PutCredential(ctx, "llm_api_key", []byte("cipher-2"), []byte("nonce-2-1234"), 1, "wxyz", ""))

	c, found, err := s.GetCredential(ctx, "slack_bot_token")
	noErr(t, err)
	if !found || string(c.Ciphertext) != "cipher-1" || string(c.Nonce) != "nonce-1-1234" || c.KeyVersion != 1 || c.Last4 != "abcd" || c.Name != "slack_bot_token" || c.UpdatedAt.IsZero() {
		t.Fatalf("unexpected credential: found=%v %+v", found, c)
	}

	// Mutating what the store handed out must not corrupt what it keeps.
	c.Ciphertext[0] = 'X'
	again, _, err := s.GetCredential(ctx, "slack_bot_token")
	noErr(t, err)
	if string(again.Ciphertext) != "cipher-1" {
		t.Fatalf("stored ciphertext aliased the caller's slice: %q", again.Ciphertext)
	}

	// Overwrite replaces every field, including the key version.
	noErr(t, s.PutCredential(ctx, "slack_bot_token", []byte("cipher-1b"), []byte("nonce-1b-123"), 2, "efgh", ""))
	c, _, err = s.GetCredential(ctx, "slack_bot_token")
	noErr(t, err)
	if string(c.Ciphertext) != "cipher-1b" || c.KeyVersion != 2 || c.Last4 != "efgh" {
		t.Fatalf("overwrite not applied: %+v", c)
	}

	metas, err := s.ListCredentialMeta(ctx)
	noErr(t, err)
	if len(metas) != 2 || metas[0].Name != "llm_api_key" || metas[1].Name != "slack_bot_token" {
		t.Fatalf("ListCredentialMeta = %+v, want both credentials ordered by name", metas)
	}
	if metas[1].Last4 != "efgh" || metas[1].KeyVersion != 2 || metas[1].UpdatedAt.IsZero() {
		t.Fatalf("metadata incomplete: %+v", metas[1])
	}
	// The metadata type must be incapable of carrying secret bytes.
	mt := reflect.TypeOf(store.CredentialMeta{})
	for i := 0; i < mt.NumField(); i++ {
		if f := mt.Field(i); f.Type.Kind() == reflect.Slice {
			t.Errorf("CredentialMeta.%s is a slice; metadata must never carry ciphertext or nonce", f.Name)
		}
	}

	noErr(t, s.DeleteCredential(ctx, "slack_bot_token"))
	if _, found, _ := s.GetCredential(ctx, "slack_bot_token"); found {
		t.Fatal("credential still present after delete")
	}
	noErr(t, s.DeleteCredential(ctx, "slack_bot_token")) // deleting twice is fine
	metas, err = s.ListCredentialMeta(ctx)
	noErr(t, err)
	if len(metas) != 1 || metas[0].Name != "llm_api_key" {
		t.Fatalf("ListCredentialMeta after delete = %+v", metas)
	}
}

func contractSystemAudit(t *testing.T, s store.Full) {
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Microsecond)
	incidentID := addIncident(t, s, "prod", "web", base, base)
	noErr(t, s.WriteAudit(ctx, incidentID, "diagnosis_received", map[string]any{"k": "v"}))

	admin := addUser(t, s, "audit-admin@example.com", "admin")
	noErr(t, s.WriteSystemAudit(ctx, admin.ID, "settings_remediation_updated", map[string]any{"mode": "auto"}))

	rows := systemAuditRows(t, s, "settings_remediation_updated")
	if len(rows) != 1 {
		t.Fatalf("%d system audit rows, want 1", len(rows))
	}
	if !rows[0].noIncident || rows[0].actor != admin.ID || rows[0].detail["mode"] != "auto" {
		t.Fatalf("unexpected system audit row: %+v", rows[0])
	}

	// An incident's timeline contains only its own events.
	d, err := s.IncidentDetail(ctx, incidentID)
	noErr(t, err)
	if len(d.AuditEvents) != 1 || d.AuditEvents[0].EventType != "diagnosis_received" || d.AuditEvents[0].Actor != "" {
		t.Fatalf("incident audit events = %+v, want only diagnosis_received with no actor", d.AuditEvents)
	}
}

// ---- incident reads ------------------------------------------------------

type seeded struct {
	ids  map[string]string // scenario name -> incident id
	want map[string]string // scenario name -> expected derived state
	base time.Time
}

// seedScenarios builds one incident per derived state (executing three ways)
// using only the existing write interface, with last_seen strictly decreasing
// in the order listed here.
func seedScenarios(t *testing.T, s store.Full) seeded {
	t.Helper()
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Microsecond)
	out := seeded{ids: map[string]string{}, want: map[string]string{}, base: base}
	i := 0
	add := func(name, ns, wantState string) string {
		i++
		last := base.Add(-time.Duration(i) * time.Minute)
		id := addIncident(t, s, ns, name, last.Add(-10*time.Minute), last)
		out.ids[name], out.want[name] = id, wantState
		return id
	}
	diagnosed := func(name, ns, state string) string {
		id := add(name, ns, state)
		noErr(t, s.RecordDiagnosis(ctx, id, "CrashLoopBackOff"))
		return id
	}

	add("pending", "prod", store.StateDiagnosing)
	diagnosed("noaction", "prod", store.StateNoAction)

	id := diagnosed("awaiting", "dev", store.StateAwaitingApproval)
	addAction(t, s, id, "restart_pod", true)

	id = diagnosed("resolved", "dev", store.StateResolved)
	act := addAction(t, s, id, "scale_deployment", false)
	noErr(t, s.MarkExecuted(ctx, act))
	noErr(t, s.MarkVerified(ctx, act, "resolved"))

	id = diagnosed("denied", "prod", store.StateDenied)
	act = addAction(t, s, id, "restart_pod", true)
	noErr(t, s.RecordApprovalDecision(ctx, act, "alice", "denied"))

	id = diagnosed("unresolved", "dev", store.StateUnresolved)
	act = addAction(t, s, id, "restart_pod", false)
	noErr(t, s.MarkExecuted(ctx, act))
	noErr(t, s.MarkVerified(ctx, act, "unresolved"))

	id = diagnosed("executing", "prod", store.StateExecuting)
	act = addAction(t, s, id, "restart_pod", false)
	noErr(t, s.MarkExecuted(ctx, act))

	id = diagnosed("approved", "prod", store.StateExecuting)
	act = addAction(t, s, id, "patch_resources", true)
	noErr(t, s.RecordApprovalDecision(ctx, act, "bob", "approved"))

	id = diagnosed("auto", "dev", store.StateExecuting)
	addAction(t, s, id, "restart_pod", false)
	return out
}

func contractListIncidents(t *testing.T, s store.Full) {
	ctx := context.Background()
	sc := seedScenarios(t, s)

	got, err := s.ListIncidents(ctx, store.IncidentFilter{})
	noErr(t, err)
	order := []string{"pending", "noaction", "awaiting", "resolved", "denied", "unresolved", "executing", "approved", "auto"}
	if len(got) != len(order) {
		t.Fatalf("ListIncidents returned %d incidents, want %d", len(got), len(order))
	}
	for i, name := range order {
		if got[i].ID != sc.ids[name] {
			t.Fatalf("position %d is %q, want %s (newest last_seen first)", i, got[i].ID, name)
		}
		if got[i].State != sc.want[name] {
			t.Errorf("%s: state %q, want %q", name, got[i].State, sc.want[name])
		}
	}

	byName := map[string]store.IncidentSummary{}
	for i, name := range order {
		byName[name] = got[i]
	}
	p := byName["pending"]
	if p.Namespace != "prod" || p.Kind != "Pod" || p.Name != "pending" || p.Status != "pending_diagnosis" || p.FailureMode != "" {
		t.Errorf("pending incident fields: %+v", p.Incident)
	}
	sameTime(t, "LastSeen", p.LastSeen, sc.base.Add(-time.Minute))
	sameTime(t, "FirstSeen", p.FirstSeen, sc.base.Add(-11*time.Minute))
	if p.ActionType != "" || p.RequiresApproval != nil || p.Outcome != "" {
		t.Errorf("incident without an action carries action fields: %+v", p)
	}

	n := byName["noaction"]
	if n.Status != "diagnosed" || n.FailureMode != "CrashLoopBackOff" {
		t.Errorf("noaction incident fields: %+v", n.Incident)
	}

	a := byName["awaiting"]
	if a.ActionType != "restart_pod" || a.RequiresApproval == nil || !*a.RequiresApproval || a.Outcome != "" {
		t.Errorf("awaiting incident action fields: %+v", a)
	}
	r := byName["resolved"]
	if r.ActionType != "scale_deployment" || r.RequiresApproval == nil || *r.RequiresApproval || r.Outcome != "resolved" {
		t.Errorf("resolved incident action fields: %+v", r)
	}
}

func contractListFilters(t *testing.T, s store.Full) {
	ctx := context.Background()
	sc := seedScenarios(t, s)
	ids := func(list []store.IncidentSummary) []string {
		var out []string
		for _, it := range list {
			out = append(out, it.ID)
		}
		return out
	}
	want := func(names ...string) []string {
		var out []string
		for _, n := range names {
			out = append(out, sc.ids[n])
		}
		return out
	}

	cases := []struct {
		name   string
		filter store.IncidentFilter
		want   []string
	}{
		{"state resolved", store.IncidentFilter{State: store.StateResolved}, want("resolved")},
		{"state executing", store.IncidentFilter{State: store.StateExecuting}, want("executing", "approved", "auto")},
		{"namespace dev", store.IncidentFilter{Namespace: "dev"}, want("awaiting", "resolved", "unresolved", "auto")},
		{"state and namespace", store.IncidentFilter{State: store.StateExecuting, Namespace: "dev"}, want("auto")},
		{"limit applies after the state filter", store.IncidentFilter{State: store.StateExecuting, Limit: 2}, want("executing", "approved")},
		{"limit 3", store.IncidentFilter{Limit: 3}, want("pending", "noaction", "awaiting")},
		{"unknown state", store.IncidentFilter{State: "nonsense"}, nil},
		{"unknown namespace", store.IncidentFilter{Namespace: "nowhere"}, nil},
	}
	for _, c := range cases {
		got, err := s.ListIncidents(ctx, c.filter)
		noErr(t, err)
		if !reflect.DeepEqual(ids(got), c.want) {
			t.Errorf("%s: got %v, want %v", c.name, ids(got), c.want)
		}
	}
}

func contractListLimit(t *testing.T, s store.Full) {
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Microsecond)
	for i := 0; i < 210; i++ {
		last := base.Add(-time.Duration(i) * time.Second)
		addIncident(t, s, "bulk", fmt.Sprintf("pod-%03d", i), last.Add(-time.Minute), last)
	}
	for _, c := range []struct{ limit, want int }{{0, 50}, {-5, 50}, {7, 7}, {200, 200}, {1000, 200}} {
		got, err := s.ListIncidents(ctx, store.IncidentFilter{Limit: c.limit})
		noErr(t, err)
		if len(got) != c.want {
			t.Errorf("Limit %d returned %d incidents, want %d", c.limit, len(got), c.want)
		}
	}
	got, err := s.ListIncidents(ctx, store.IncidentFilter{Limit: 3})
	noErr(t, err)
	if len(got) != 3 || got[0].Name != "pod-000" || got[2].Name != "pod-002" {
		t.Errorf("limited list is not newest first: %+v", got)
	}
}

func contractIncidentDetail(t *testing.T, s store.Full) {
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Microsecond)
	id := addIncident(t, s, "prod", "api", base.Add(-5*time.Minute), base)
	noErr(t, s.RecordDiagnosis(ctx, id, "OOMKilled"))

	first := addAction(t, s, id, "patch_resources", true)
	noErr(t, s.RecordApprovalDecision(ctx, first, "alice", "approved"))
	noErr(t, s.MarkExecuted(ctx, first))
	noErr(t, s.MarkVerified(ctx, first, "unresolved"))
	second := addAction(t, s, id, "restart_pod", false)
	noErr(t, s.WriteAudit(ctx, id, "action_created", map[string]any{"action": "restart_pod"}))
	noErr(t, s.WriteAudit(ctx, id, "action_executed", map[string]any{"ok": true}))

	d, err := s.IncidentDetail(ctx, id)
	noErr(t, err)
	if d.ID != id || d.Namespace != "prod" || d.Name != "api" || d.FailureMode != "OOMKilled" || d.Status != "diagnosed" {
		t.Fatalf("detail incident fields: %+v", d.Incident)
	}
	// The summary reflects the latest action, not the first.
	if d.State != store.StateExecuting || d.ActionType != "restart_pod" || d.RequiresApproval == nil || *d.RequiresApproval || d.Outcome != "" {
		t.Fatalf("detail summary reflects the wrong action: state=%q action=%q outcome=%q", d.State, d.ActionType, d.Outcome)
	}

	if len(d.Actions) != 2 || d.Actions[0].ID != first || d.Actions[1].ID != second {
		t.Fatalf("actions = %+v, want [first, second] oldest first", d.Actions)
	}
	a := d.Actions[0]
	if a.ActionType != "patch_resources" || !a.RequiresApproval || a.Outcome != "unresolved" || a.ExecutedAt == nil || a.VerifiedAt == nil || a.CreatedAt.IsZero() {
		t.Errorf("first action row: %+v", a)
	}
	if b := d.Actions[1]; b.ExecutedAt != nil || b.VerifiedAt != nil || b.Outcome != "" || b.RequiresApproval {
		t.Errorf("second action row: %+v", b)
	}

	if len(d.Approvals) != 1 || d.Approvals[0].ActionID != first || d.Approvals[0].DecidedBy != "alice" || d.Approvals[0].Decision != "approved" || d.Approvals[0].DecidedAt == nil {
		t.Fatalf("approvals = %+v", d.Approvals)
	}

	if len(d.AuditEvents) != 2 || d.AuditEvents[0].EventType != "action_created" || d.AuditEvents[1].EventType != "action_executed" {
		t.Fatalf("audit events = %+v, want action_created then action_executed", d.AuditEvents)
	}
	if d.AuditEvents[0].Detail["action"] != "restart_pod" || d.AuditEvents[0].CreatedAt.IsZero() || d.AuditEvents[0].Actor != "" {
		t.Errorf("audit event content: %+v", d.AuditEvents[0])
	}

	for _, bad := range []string{"00000000-0000-0000-0000-000000000000", "not-a-uuid", ""} {
		if _, err := s.IncidentDetail(ctx, bad); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("IncidentDetail(%q) = %v, want ErrNotFound", bad, err)
		}
	}
}

func contractOverviewCounts(t *testing.T, s store.Full) {
	ctx := context.Background()
	empty, err := s.OverviewStats(ctx, time.Now().Add(-time.Hour))
	noErr(t, err)
	if empty.Open != 0 || empty.MTTRMedianSeconds != nil {
		t.Fatalf("empty overview = %+v", empty)
	}

	sc := seedScenarios(t, s)
	ov, err := s.OverviewStats(ctx, sc.base.Add(-time.Hour))
	noErr(t, err)

	want := map[string]int{
		store.StateDiagnosing:       1,
		store.StateNoAction:         1,
		store.StateAwaitingApproval: 1,
		store.StateExecuting:        3,
		store.StateResolved:         1,
		store.StateUnresolved:       1,
		store.StateDenied:           1,
	}
	if !reflect.DeepEqual(ov.CountsByState, want) {
		t.Fatalf("CountsByState = %v, want %v (every state present, zero-filled)", ov.CountsByState, want)
	}
	// Open excludes resolved, no_action and denied.
	if ov.Open != 6 {
		t.Fatalf("Open = %d, want 6", ov.Open)
	}
	if ov.MTTRMedianSeconds == nil {
		t.Fatal("one resolved incident in the window should give an MTTR")
	}
}

func contractOverviewMTTRNil(t *testing.T, s store.Full) {
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Microsecond)
	id := addIncident(t, s, "prod", "web", base.Add(-time.Minute), base)
	noErr(t, s.RecordDiagnosis(ctx, id, "CrashLoopBackOff"))
	act := addAction(t, s, id, "restart_pod", false)
	noErr(t, s.MarkExecuted(ctx, act))
	noErr(t, s.MarkVerified(ctx, act, "unresolved"))

	ov, err := s.OverviewStats(ctx, base.Add(-time.Hour))
	noErr(t, err)
	if ov.MTTRMedianSeconds != nil {
		t.Fatalf("MTTR = %v with no resolved incident, want nil", *ov.MTTRMedianSeconds)
	}
	if ov.CountsByState[store.StateUnresolved] != 1 || ov.Open != 1 {
		t.Fatalf("overview = %+v", ov)
	}
}

func contractOverviewMTTRMedian(t *testing.T, s store.Full) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	since := now.Add(-time.Hour)

	resolve := func(name string, firstSeen time.Time) float64 {
		id := addIncident(t, s, "prod", name, firstSeen, now)
		noErr(t, s.RecordDiagnosis(ctx, id, "CrashLoopBackOff"))
		act := addAction(t, s, id, "restart_pod", false)
		noErr(t, s.MarkExecuted(ctx, act))
		noErr(t, s.MarkVerified(ctx, act, "resolved"))
		d, err := s.IncidentDetail(ctx, id)
		noErr(t, err)
		return d.Actions[0].VerifiedAt.Sub(firstSeen).Seconds()
	}

	// Outside the window: must not influence the median.
	resolve("ancient", now.Add(-3*time.Hour))
	// Not resolved: must not influence it either.
	unresolvedID := addIncident(t, s, "prod", "stuck", now.Add(-50*time.Minute), now)
	noErr(t, s.RecordDiagnosis(ctx, unresolvedID, "CrashLoopBackOff"))
	ua := addAction(t, s, unresolvedID, "restart_pod", false)
	noErr(t, s.MarkExecuted(ctx, ua))
	noErr(t, s.MarkVerified(ctx, ua, "unresolved"))

	d1 := resolve("fast", now.Add(-2*time.Minute))
	d2 := resolve("medium", now.Add(-10*time.Minute))
	d3 := resolve("slow", now.Add(-40*time.Minute))

	ov, err := s.OverviewStats(ctx, since)
	noErr(t, err)
	if ov.MTTRMedianSeconds == nil {
		t.Fatal("MTTR is nil with three resolved incidents in the window")
	}
	if got := *ov.MTTRMedianSeconds; math.Abs(got-d2) > 0.05 {
		t.Fatalf("odd-count median = %.3f, want %.3f (the middle of %.1f, %.1f, %.1f)", got, d2, d1, d2, d3)
	}

	// A fourth in-window incident makes the median the mean of the middle pair.
	d4 := resolve("slower", now.Add(-55*time.Minute))
	ov, err = s.OverviewStats(ctx, since)
	noErr(t, err)
	wantEven := (d3 + d2) / 2 // sorted: d1 < d2 < d3 < d4
	if got := *ov.MTTRMedianSeconds; math.Abs(got-wantEven) > 0.05 {
		t.Fatalf("even-count median = %.3f, want %.3f (mean of %.1f and %.1f; d4=%.1f)", got, wantEven, d2, d3, d4)
	}
}

// DeriveState is shared by both stores; this pins its rules.
func TestDeriveState(t *testing.T) {
	now := time.Now()
	action := func(mut func(*store.ActionRow)) *store.ActionRow {
		a := &store.ActionRow{ID: "a1", ActionType: "restart_pod", Status: "pending"}
		if mut != nil {
			mut(a)
		}
		return a
	}
	cases := []struct {
		name        string
		status      string
		latest      *store.ActionRow
		hasApproval bool
		denied      bool
		want        string
	}{
		{"pending diagnosis", "pending_diagnosis", nil, false, false, store.StateDiagnosing},
		{"detected", "detected", nil, false, false, store.StateDiagnosing},
		{"diagnosed without action", "diagnosed", nil, false, false, store.StateNoAction},
		{"approval needed and nothing decided", "diagnosed", action(func(a *store.ActionRow) { a.RequiresApproval = true }), false, false, store.StateAwaitingApproval},
		{"denied wins over awaiting", "diagnosed", action(func(a *store.ActionRow) { a.RequiresApproval = true }), false, true, store.StateDenied},
		{"approved but not yet executed", "diagnosed", action(func(a *store.ActionRow) { a.RequiresApproval = true }), true, false, store.StateExecuting},
		{"auto-approved and pending", "diagnosed", action(nil), false, false, store.StateExecuting},
		{"executed but not verified", "diagnosed", action(func(a *store.ActionRow) { a.ExecutedAt = &now }), false, false, store.StateExecuting},
		{"executed after approval", "diagnosed", action(func(a *store.ActionRow) { a.RequiresApproval = true; a.ExecutedAt = &now }), true, false, store.StateExecuting},
		{"resolved", "diagnosed", action(func(a *store.ActionRow) { a.ExecutedAt = &now; a.VerifiedAt = &now; a.Outcome = "resolved" }), false, false, store.StateResolved},
		{"unresolved", "diagnosed", action(func(a *store.ActionRow) { a.ExecutedAt = &now; a.VerifiedAt = &now; a.Outcome = "unresolved" }), false, false, store.StateUnresolved},
		{"unresolved after approval", "diagnosed", action(func(a *store.ActionRow) {
			a.RequiresApproval = true
			a.ExecutedAt = &now
			a.VerifiedAt = &now
			a.Outcome = "unresolved"
		}), true, false, store.StateUnresolved},
		{"diagnosing ignores a stray action", "pending_diagnosis", action(nil), false, false, store.StateDiagnosing},
	}
	for _, c := range cases {
		if got := store.DeriveState(c.status, c.latest, c.hasApproval, c.denied); got != c.want {
			t.Errorf("%s: DeriveState = %q, want %q", c.name, got, c.want)
		}
	}
}

// ---- helpers -----------------------------------------------------------------

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func sameTime(t *testing.T, what string, got, want time.Time) {
	t.Helper()
	if d := got.Sub(want); d < -time.Millisecond || d > time.Millisecond {
		t.Errorf("%s = %s, want %s", what, got.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
	}
}

// jsonEqual compares JSON semantically: Postgres JSONB normalises whitespace
// and key order, so a byte comparison would fail for a correct store.
func jsonEqual(t *testing.T, got json.RawMessage, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("stored value %q is not JSON: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("bad expectation %q: %v", want, err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Fatalf("value = %s, want %s", got, want)
	}
}

func addUser(t *testing.T, s store.Full, email, role string) store.User {
	t.Helper()
	u, err := s.CreateUser(context.Background(), email, "hash", "Test User", role)
	noErr(t, err)
	return u
}

func addIncident(t *testing.T, s store.Store, ns, name string, firstSeen, lastSeen time.Time) string {
	t.Helper()
	id, err := s.CreatePendingIncident(context.Background(), ns, "Pod", name, firstSeen, lastSeen)
	noErr(t, err)
	return id
}

func addAction(t *testing.T, s store.Store, incidentID, actionType string, requiresApproval bool) string {
	t.Helper()
	reason := "auto_approved"
	if requiresApproval {
		reason = "manual_mode"
	}
	id, err := s.CreateRemediationAction(context.Background(), incidentID, actionType, requiresApproval, reason)
	noErr(t, err)
	return id
}

// disableUser has no production method yet (no admin UI disables users), so
// each implementation is reached through its own back door.
func disableUser(t *testing.T, s store.Full, userID string) {
	t.Helper()
	switch v := s.(type) {
	case *store.MemoryStore:
		u := v.Users[userID]
		now := time.Now().UTC()
		u.DisabledAt = &now
		v.Users[userID] = u
	default:
		_, err := pgHarness.pool.Exec(context.Background(), `UPDATE users SET disabled_at = now() WHERE id = $1`, userID)
		noErr(t, err)
	}
}

type auditProbe struct {
	noIncident bool
	actor      string
	detail     map[string]any
}

// systemAuditRows reads audit rows of an event type straight from storage:
// IncidentDetail only shows incident-scoped events, so it cannot see them.
func systemAuditRows(t *testing.T, s store.Full, eventType string) []auditProbe {
	t.Helper()
	var out []auditProbe
	switch v := s.(type) {
	case *store.MemoryStore:
		for _, e := range v.AuditEntries {
			if e.EventType == eventType {
				out = append(out, auditProbe{noIncident: e.IncidentID == "", actor: e.Actor, detail: e.Detail})
			}
		}
	default:
		rows, err := pgHarness.pool.Query(context.Background(),
			`SELECT incident_id IS NULL, COALESCE(actor, ''), detail FROM audit_log WHERE event_type = $1`, eventType)
		noErr(t, err)
		defer rows.Close()
		for rows.Next() {
			var p auditProbe
			var raw []byte
			noErr(t, rows.Scan(&p.noIncident, &p.actor, &raw))
			noErr(t, json.Unmarshal(raw, &p.detail))
			out = append(out, p)
		}
		noErr(t, rows.Err())
	}
	return out
}

// ---- Postgres harness --------------------------------------------------------

// The Postgres leg runs in its own schema, created once per test process,
// holding a fresh copy of every migration. DATABASE_URL may point at a
// database that holds real data, so the suite never truncates or alters the
// tables the application uses.
var pgHarness = &pgEnv{}

type pgEnv struct {
	once   sync.Once
	err    error
	schema string
	base   *pgxpool.Pool // default search_path: creates and drops the schema
	pool   *pgxpool.Pool // search_path = schema: TRUNCATE and the probes above
	store  *store.PostgresStore
}

func (e *pgEnv) freshStore(t *testing.T, dsn string) store.Full {
	t.Helper()
	migrations := filepath.Join(repoRoot(t), "backend", "migrations")
	e.once.Do(func() { e.err = e.setup(dsn, migrations) })
	if e.err != nil {
		t.Fatalf("set up Postgres contract schema: %v", e.err)
	}
	e.truncate(t)
	return e.store
}

func (e *pgEnv) setup(dsn, migrationsDir string) error {
	ctx := context.Background()
	base, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	e.base = base
	e.schema = fmt.Sprintf("sage_contract_%d", time.Now().UnixNano())
	if _, err := base.Exec(ctx, "CREATE SCHEMA "+e.schema); err != nil {
		return fmt.Errorf("create schema (the DATABASE_URL role needs CREATE on the database): %w", err)
	}

	scoped, err := withSearchPath(dsn, e.schema)
	if err != nil {
		return err
	}
	if e.pool, err = pgxpool.New(ctx, scoped); err != nil {
		return err
	}

	files, err := filepath.Glob(filepath.Join(migrationsDir, "*.sql"))
	if err != nil || len(files) == 0 {
		return fmt.Errorf("no migrations found in %s: %v", migrationsDir, err)
	}
	// Apply everything twice: the Helm Job re-runs every migration on each
	// upgrade, so a second pass must be a no-op rather than an error.
	for pass := 1; pass <= 2; pass++ {
		for _, f := range files {
			sql, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			if _, err := e.pool.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("apply %s (pass %d): %w", filepath.Base(f), pass, err)
			}
		}
	}

	e.store, err = store.NewPostgresStore(ctx, scoped)
	return err
}

func (e *pgEnv) truncate(t *testing.T) {
	t.Helper()
	_, err := e.pool.Exec(context.Background(),
		`TRUNCATE audit_log, approvals, dead_letter_dispatches, remediation_actions, incidents,
		          sessions, oauth_identities, users, clusters, app_settings, credentials CASCADE`)
	noErr(t, err)
}

func (e *pgEnv) close() {
	if e.base == nil {
		return
	}
	if e.pool != nil {
		e.pool.Close()
	}
	if e.schema != "" {
		_, _ = e.base.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+e.schema+" CASCADE")
	}
	e.base.Close()
}

func withSearchPath(dsn, schema string) (string, error) {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return "", err
		}
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		return u.String(), nil
	}
	return dsn + " search_path=" + schema, nil // keyword/value DSN
}
