// backend/tests/store/memory_test.go
package store_test

import (
	"context"
	"testing"
	"time"

	"sre-platform/backend/internal/store"
)

func TestMemoryStore_SatisfiesStoreInterface(t *testing.T) {
	var _ store.Store = store.NewMemoryStore()

	ctx := context.Background()
	s := store.NewMemoryStore()
	now := time.Now().UTC()

	incidentID, err := s.CreatePendingIncident(ctx, "default", "Pod", "web-1", now, now)
	if err != nil || incidentID == "" {
		t.Fatalf("CreatePendingIncident: id=%q err=%v", incidentID, err)
	}
	if got := s.Incidents[incidentID].Status; got != "pending_diagnosis" {
		t.Fatalf("expected status 'pending_diagnosis' right after creation, got %q", got)
	}

	if err := s.RecordDiagnosis(ctx, incidentID, "CrashLoopBackOff"); err != nil {
		t.Fatalf("RecordDiagnosis: %v", err)
	}
	if got := s.Incidents[incidentID]; got.Status != "diagnosed" || got.FailureMode != "CrashLoopBackOff" {
		t.Fatalf("expected status 'diagnosed' and failure_mode 'CrashLoopBackOff' after RecordDiagnosis, got status=%q failure_mode=%q", got.Status, got.FailureMode)
	}

	actionID, err := s.CreateRemediationAction(ctx, incidentID, "restart_pod", false, "auto_approved")
	if err != nil || actionID == "" {
		t.Fatalf("CreateRemediationAction: id=%q err=%v", actionID, err)
	}

	if err := s.MarkExecuted(ctx, actionID); err != nil {
		t.Fatalf("MarkExecuted: %v", err)
	}
	if err := s.MarkVerified(ctx, actionID, "resolved"); err != nil {
		t.Fatalf("MarkVerified: %v", err)
	}
	if err := s.WriteAudit(ctx, incidentID, "remediation_verified", map[string]any{"outcome": "resolved"}); err != nil {
		t.Fatalf("WriteAudit: %v", err)
	}

	if s.Actions[actionID].Status != "verified" {
		t.Errorf("expected action status 'verified', got %q", s.Actions[actionID].Status)
	}
	if len(s.AuditEntries) != 1 {
		t.Errorf("expected 1 audit entry, got %d", len(s.AuditEntries))
	}
}

func TestMemoryStore_RecordDiagnosis_UnknownIncidentErrors(t *testing.T) {
	s := store.NewMemoryStore()
	if err := s.RecordDiagnosis(context.Background(), "does-not-exist", "CrashLoopBackOff"); err == nil {
		t.Fatal("expected an error recording a diagnosis for an unknown incident id")
	}
}

// DecideApproval must leave the in-memory action and approvals exactly as
// RecordApprovalDecision does, because handler tests read them from there; only
// the winner may touch them.
func TestMemoryStore_DecideApproval_MatchesRecordApprovalDecision(t *testing.T) {
	ctx := context.Background()
	s := store.NewMemoryStore()
	now := time.Now().UTC()
	incidentID, err := s.CreatePendingIncident(ctx, "default", "Pod", "web-1", now, now)
	if err != nil {
		t.Fatal(err)
	}

	for _, decision := range []string{"approved", "denied"} {
		viaOld, err := s.CreateRemediationAction(ctx, incidentID, "restart_pod", true, "manual_mode")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.RecordApprovalDecision(ctx, viaOld, "alice", decision); err != nil {
			t.Fatal(err)
		}

		viaNew, err := s.CreateRemediationAction(ctx, incidentID, "restart_pod", true, "manual_mode")
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ParkApproval(ctx, viaNew, incidentID, []byte(`{}`), now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		before := len(s.Approvals)
		res, err := s.DecideApproval(ctx, viaNew, "alice", decision, nil, now)
		if err != nil || res.Outcome != store.DecideWon {
			t.Fatalf("%s: outcome %q err %v, want won", decision, res.Outcome, err)
		}
		if got, want := s.Actions[viaNew].Status, s.Actions[viaOld].Status; got != want {
			t.Errorf("%s: action status %q after DecideApproval, %q after RecordApprovalDecision", decision, got, want)
		}
		if len(s.Approvals) != before+1 {
			t.Fatalf("%s: approvals %d -> %d, want one new row", decision, before, len(s.Approvals))
		}
		last := s.Approvals[len(s.Approvals)-1]
		if last.ActionID != viaNew || last.DecidedBy != "alice" || last.Decision != decision {
			t.Errorf("%s: approvals row = %+v", decision, last)
		}

		// A loser changes neither the action nor the approvals.
		other := map[string]string{"approved": "denied", "denied": "approved"}[decision]
		if _, err := s.DecideApproval(ctx, viaNew, "bob", other, nil, now); err != nil {
			t.Fatal(err)
		}
		if s.Actions[viaNew].Status != decision || len(s.Approvals) != before+1 {
			t.Errorf("%s: a losing decide changed the action (%q) or approvals (%d)", decision, s.Actions[viaNew].Status, len(s.Approvals))
		}
	}
}

// What a caller gets back must not alias the store's own copy.
func TestMemoryStore_ParkedApprovalIsCopied(t *testing.T) {
	ctx := context.Background()
	s := store.NewMemoryStore()
	now := time.Now().UTC()
	incidentID, _ := s.CreatePendingIncident(ctx, "default", "Pod", "web-1", now, now)
	actionID, _ := s.CreateRemediationAction(ctx, incidentID, "restart_pod", true, "manual_mode")

	in := []byte(`{"a":1}`)
	if err := s.ParkApproval(ctx, actionID, incidentID, in, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	in[2] = 'X' // the caller reuses its buffer

	res, err := s.DecideApproval(ctx, actionID, "alice", "approved", nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Approval.Context) != `{"a":1}` {
		t.Fatalf("stored context followed the caller's buffer: %s", res.Approval.Context)
	}
	res.Approval.Context[2] = 'Y'
	again, _ := s.DecideApproval(ctx, actionID, "bob", "denied", nil, now)
	if string(again.Approval.Context) != `{"a":1}` {
		t.Fatalf("stored context followed a returned copy: %s", again.Approval.Context)
	}
}
