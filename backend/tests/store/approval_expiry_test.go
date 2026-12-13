package store_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sre-platform/backend/internal/store"
)

func TestApprovalExpiryFinalizesAction(t *testing.T) {
	t.Run("memory", func(t *testing.T) { checkApprovalExpiry(t, store.NewMemoryStore()) })
	t.Run("postgres", func(t *testing.T) { checkApprovalExpiry(t, pgHarness.freshStore(t, testDSN(t))) })
}

func checkApprovalExpiry(t *testing.T, s store.Full) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	clickIncident, clickAction := parkApproval(t, s, "click", now)
	sweepIncident, sweepAction := parkApproval(t, s, "sweep", now)
	abandonedIncident, abandonedAction := parkApproval(t, s, "abandoned", now.Add(time.Hour))
	approvedIncident, approvedAction := parkApproval(t, s, "approved", now.Add(time.Hour))
	for _, id := range []string{clickIncident, sweepIncident, abandonedIncident, approvedIncident} {
		noErr(t, s.RecordDiagnosis(ctx, id, "CrashLoopBackOff"))
	}
	wantOutcome(t, "approve live action", decide(t, s, approvedAction, "alice", "approved", now), store.DecideWon)
	wantOutcome(t, "click expired action", decide(t, s, clickAction, "alice", "approved", now), store.DecideExpired)
	expired, err := s.ExpireStale(ctx, now)
	noErr(t, err)
	if len(expired) != 1 || expired[0].ActionID != sweepAction {
		t.Fatalf("ExpireStale = %+v, want only %s", expired, sweepAction)
	}
	noErr(t, s.AbandonApproval(ctx, abandonedAction))
	noErr(t, s.AbandonApproval(ctx, approvedAction))
	for _, id := range []string{clickIncident, sweepIncident, abandonedIncident} {
		detail, err := s.IncidentDetail(ctx, id)
		noErr(t, err)
		if detail.State != store.StateUnresolved || detail.Outcome != "not_executed" {
			t.Fatalf("expired incident %s has state %q, outcome %q", id, detail.State, detail.Outcome)
		}
	}
	for _, id := range []string{clickIncident, sweepIncident} {
		detail, err := s.IncidentDetail(ctx, id)
		noErr(t, err)
		if len(detail.AuditEvents) != 1 || detail.AuditEvents[0].EventType != "approval_expired" || detail.AuditEvents[0].Detail["reason"] != "ttl" {
			t.Fatalf("expired incident %s has audit entries %+v, want one TTL expiry", id, detail.AuditEvents)
		}
	}
	detail, err := s.IncidentDetail(ctx, approvedIncident)
	noErr(t, err)
	if detail.State != store.StateExecuting || detail.Outcome != "" {
		t.Fatalf("abandon changed a won approval to state %q, outcome %q", detail.State, detail.Outcome)
	}
}

func TestPostgresStore_ApprovalExpiryRollsBackWithFailedOutcome(t *testing.T) {
	s := pgHarness.freshStore(t, testDSN(t))
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	incidentID, actionID := parkApproval(t, s, "failed-expiry", now)
	_, err := pgHarness.pool.Exec(ctx, `
		CREATE FUNCTION reject_expiry_outcome() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'outcome write refused by test'; END $$;
		CREATE TRIGGER reject_expiry_outcome BEFORE UPDATE ON remediation_actions
		FOR EACH ROW EXECUTE FUNCTION reject_expiry_outcome()`)
	noErr(t, err)
	t.Cleanup(func() {
		_, err := pgHarness.pool.Exec(ctx, `DROP TRIGGER reject_expiry_outcome ON remediation_actions; DROP FUNCTION reject_expiry_outcome()`)
		noErr(t, err)
	})
	if _, err := s.ExpireStale(ctx, now); err == nil {
		t.Fatal("bulk expiry committed after the outcome write failed")
	}
	if _, err := s.DecideApproval(ctx, actionID, "alice", "approved", nil, now); err == nil {
		t.Fatal("clicked expiry committed after the outcome write failed")
	}
	p, err := s.GetApproval(ctx, actionID)
	noErr(t, err)
	detail, err := s.IncidentDetail(ctx, incidentID)
	noErr(t, err)
	if p.State != "pending" || detail.Outcome != "" || len(detail.AuditEvents) != 0 {
		t.Fatalf("failed expiry left state %q, outcome %q, audit %+v", p.State, detail.Outcome, detail.AuditEvents)
	}
}

func TestPostgresStore_ApprovalExpiryMigrationRepairsOlderRows(t *testing.T) {
	s := pgHarness.freshStore(t, testDSN(t))
	ctx := context.Background()
	now := time.Now().UTC()
	incidentID, actionID := parkApproval(t, s, "old-expired", now)
	_, pendingAction := parkApproval(t, s, "still-pending", now.Add(time.Hour))
	// A pre-fix expiry could commit just this update and lose its outcome.
	_, err := pgHarness.pool.Exec(ctx, `UPDATE pending_approvals SET state = 'expired' WHERE action_id = $1`, actionID)
	noErr(t, err)
	migration, err := os.ReadFile(filepath.Join(repoRoot(t), "backend", "migrations", "0006_pending_approval_choice.sql"))
	noErr(t, err)
	for range 2 {
		_, err := pgHarness.pool.Exec(ctx, string(migration))
		noErr(t, err)
	}
	detail, err := s.IncidentDetail(ctx, incidentID)
	noErr(t, err)
	if detail.Outcome != "not_executed" {
		t.Fatalf("older expired action outcome = %q, want not_executed", detail.Outcome)
	}
	var pendingOutcome *string
	noErr(t, pgHarness.pool.QueryRow(ctx, `SELECT outcome FROM remediation_actions WHERE id = $1`, pendingAction).Scan(&pendingOutcome))
	if pendingOutcome != nil {
		t.Fatalf("migration changed pending action outcome to %q", *pendingOutcome)
	}
}
