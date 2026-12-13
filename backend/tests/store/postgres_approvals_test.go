package store_test

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"sre-platform/backend/internal/store"
)

// These cases need Postgres behaviour the in-memory store has no equivalent
// of (row locks, a trigger, the session's default isolation level), so they
// are not part of the shared contract suite. They run in the same per-process
// schema and skip without DATABASE_URL.

// A caller that finds a pending row past its expiry marks it expired. If a
// winner on another replica (whose clock is behind) commits between that
// caller's read and its marking, the marking matches nothing and the caller
// must say who won, not "expired".
//
// Made deterministic with a row lock: the test holds the row FOR UPDATE, so
// the loser's claim (which does not match the old row version and therefore
// does not wait) and its read both run, and its expiry-marking UPDATE then
// waits. The test commits the "other replica's" decision while it waits.
func TestPostgresStore_DecideApproval_LoserOfTheExpiryMarkRaceIsToldWhoWon(t *testing.T) {
	s := pgHarness.freshStore(t, testDSN(t))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	base := time.Now().UTC().Truncate(time.Microsecond)
	_, actionID := parkApproval(t, s, "mark-race", base.Add(time.Hour))

	winner, err := pgHarness.pool.Begin(ctx)
	noErr(t, err)
	defer func() { _ = winner.Rollback(ctx) }() // releases the lock if the test bails out early
	_, err = winner.Exec(ctx, `SELECT 1 FROM pending_approvals WHERE action_id = $1 FOR UPDATE`, actionID)
	noErr(t, err)

	type outcome struct {
		res store.DecideResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		// A clock two hours ahead: the row is past its expiry for this caller.
		res, err := s.DecideApproval(ctx, actionID, "alice", "approved", nil, base.Add(2*time.Hour))
		done <- outcome{res, err}
	}()

	waitForBlockedExpiryMark(t, ctx)

	_, err = winner.Exec(ctx,
		`UPDATE pending_approvals SET state = 'approved', decided_by = 'bob', decided_at = $2 WHERE action_id = $1`,
		actionID, base)
	noErr(t, err)
	noErr(t, winner.Commit(ctx))

	select {
	case got := <-done:
		noErr(t, got.err)
		wantOutcome(t, "loser of the expiry-mark race", got.res, store.DecideAlreadyDecided)
		if got.res.Approval.State != "approved" || got.res.Approval.DecidedBy != "bob" {
			t.Errorf("loser was told %+v, want approved by bob", got.res.Approval)
		}
	case <-ctx.Done():
		t.Fatal("DecideApproval did not return after the winner committed")
	}

	// The decision stands: nothing re-marked the row.
	var state string
	noErr(t, pgHarness.pool.QueryRow(ctx, `SELECT state FROM pending_approvals WHERE action_id = $1`, actionID).Scan(&state))
	if state != "approved" {
		t.Errorf("row state = %q, want approved", state)
	}
}

// waitForBlockedExpiryMark waits until some session is parked on a row lock
// inside the expiry-marking UPDATE of DecideApproval.
func waitForBlockedExpiryMark(t *testing.T, ctx context.Context) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var n int
		noErr(t, pgHarness.pool.QueryRow(ctx,
			`SELECT count(*) FROM pg_stat_activity
			 WHERE datname = current_database() AND wait_event_type = 'Lock' AND query LIKE $1`,
			`%UPDATE pending_approvals SET state = 'expired'%expires_at <= %`).Scan(&n))
		if n > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("DecideApproval never reached its expiry-marking UPDATE")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The approvals row must be written in the claim's transaction. A trigger that
// refuses the INSERT makes the claim roll back with it, so the approval stays
// pending and can still be decided. If the INSERT ran after the commit, or on
// another connection, the approval would be left decided with no approvals row.
func TestPostgresStore_DecideApproval_ApprovalsInsertSharesTheClaimTransaction(t *testing.T) {
	s := pgHarness.freshStore(t, testDSN(t))
	ctx := context.Background()
	base := time.Now().UTC().Truncate(time.Microsecond)
	incidentID, actionID := parkApproval(t, s, "atomic", base.Add(time.Hour))

	// Created in the harness schema (its search_path), dropped before the test ends.
	for _, q := range []string{
		`CREATE FUNCTION refuse_approvals_insert() RETURNS trigger LANGUAGE plpgsql
		 AS $$ BEGIN RAISE EXCEPTION 'approvals insert refused by the test'; END $$`,
		`CREATE TRIGGER refuse_approvals_insert BEFORE INSERT ON approvals
		 FOR EACH ROW EXECUTE FUNCTION refuse_approvals_insert()`,
	} {
		_, err := pgHarness.pool.Exec(ctx, q)
		noErr(t, err)
	}
	dropped := false
	dropTrigger := func() {
		if dropped {
			return
		}
		dropped = true
		_, err := pgHarness.pool.Exec(ctx, `DROP TRIGGER IF EXISTS refuse_approvals_insert ON approvals`)
		noErr(t, err)
		_, err = pgHarness.pool.Exec(ctx, `DROP FUNCTION IF EXISTS refuse_approvals_insert()`)
		noErr(t, err)
	}
	t.Cleanup(dropTrigger)

	if res, err := s.DecideApproval(ctx, actionID, "alice", "approved", nil, base); err == nil {
		t.Fatalf("DecideApproval succeeded (%q) although the approvals INSERT was refused", res.Outcome)
	}

	// The claim was rolled back with the failed INSERT.
	var state string
	var decidedBy *string
	noErr(t, pgHarness.pool.QueryRow(ctx,
		`SELECT state, decided_by FROM pending_approvals WHERE action_id = $1`, actionID).Scan(&state, &decidedBy))
	if state != "pending" || decidedBy != nil {
		t.Fatalf("after the failed decision the row is state=%q decided_by=%v, want pending and unset", state, decidedBy)
	}
	if n := pendingCount(t, s, base); n != 1 {
		t.Errorf("pending count after the failed decision = %d, want 1", n)
	}

	dropTrigger()
	wantOutcome(t, "decide once the trigger is gone", decide(t, s, actionID, "alice", "approved", base), store.DecideWon)
	wantApprovalRow(t, approvalRowsFor(t, s, incidentID), actionID, "alice", "approved")
}

// The claim relies on READ COMMITTED: a loser that waited on the winner's row
// lock re-checks the row and updates nothing. Under the stricter levels the
// same wait ends in SQLSTATE 40001, so DecideApproval must ask for READ
// COMMITTED itself instead of trusting the server default. Here every session
// of the store starts with a SERIALIZABLE default.
func TestPostgresStore_DecideApproval_DoesNotDependOnTheServerDefaultIsolation(t *testing.T) {
	dsn := testDSN(t)
	pgHarness.freshStore(t, dsn) // creates the schema and empties it
	s := strictIsolationStore(t, dsn)
	contractApprovalConcurrent(t, s)
}

// strictStore holds a PostgresStore whose sessions default to
// SERIALIZABLE. It is built once per test process because a PostgresStore has
// no Close, so one per run would leak a pool each time under -count=N.
var strictStore struct {
	once  sync.Once
	store *store.PostgresStore
	err   error
}

func strictIsolationStore(t *testing.T, dsn string) *store.PostgresStore {
	t.Helper()
	strictStore.once.Do(func() {
		ctx := context.Background()
		scoped, err := withSearchPath(dsn, pgHarness.schema)
		if err != nil {
			strictStore.err = err
			return
		}
		strict, err := withRuntimeParam(scoped, "default_transaction_isolation", "serializable")
		if err != nil {
			strictStore.err = err
			return
		}
		// Prove the setup does what the test says before relying on it.
		probe, err := pgxpool.New(ctx, strict)
		if err != nil {
			strictStore.err = err
			return
		}
		defer probe.Close()
		var level string
		if err := probe.QueryRow(ctx, `SHOW default_transaction_isolation`).Scan(&level); err != nil {
			strictStore.err = err
			return
		}
		if level != "serializable" {
			strictStore.err = fmt.Errorf("the session default is %q, want serializable", level)
			return
		}
		strictStore.store, strictStore.err = store.NewPostgresStore(ctx, strict)
	})
	if strictStore.err != nil {
		t.Fatalf("set up the SERIALIZABLE-default store: %v", strictStore.err)
	}
	return strictStore.store
}

// withRuntimeParam adds a server runtime parameter to the DSN, which pgx sends
// in the startup message.
func withRuntimeParam(dsn, key, value string) (string, error) {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			return "", err
		}
		q := u.Query()
		q.Set(key, value)
		u.RawQuery = q.Encode()
		return u.String(), nil
	}
	return dsn + " " + key + "=" + value, nil // keyword/value DSN
}
