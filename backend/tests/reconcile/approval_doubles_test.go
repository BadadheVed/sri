// backend/tests/reconcile/approval_doubles_test.go
package reconcile_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"sre-platform/backend/internal/store"
)

// plainStore is a store.Store and nothing more: embedding the interface (not
// the MemoryStore) hides ParkApproval and the rest of store.ApprovalStore, the
// way an older store implementation would.
type plainStore struct{ store.Store }

// spyStore is a MemoryStore that can fail or watch the approval calls.
type spyStore struct {
	*store.MemoryStore

	parkErr             error  // when set, ParkApproval fails with it
	decideErr           error  // when set, DecideApproval fails with it
	mangleContext       bool   // park valid JSON that is not an approval context
	failIncidentCreates int    // CreatePendingIncident fails this many more times
	onPark              func() // called at the start of ParkApproval

	mu        sync.Mutex
	contexts  [][]byte
	abandoned []string
	expires   int
	parkCalls int
}

func (s *spyStore) ParkApproval(ctx context.Context, actionID, incidentID string, contextJSON []byte, expiresAt time.Time) error {
	if s.onPark != nil {
		s.onPark()
	}
	s.mu.Lock()
	s.parkCalls++
	s.contexts = append(s.contexts, append([]byte(nil), contextJSON...))
	err := s.parkErr
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if s.mangleContext {
		contextJSON = []byte(`{"incident":"not an object"}`)
	}
	return s.MemoryStore.ParkApproval(ctx, actionID, incidentID, contextJSON, expiresAt)
}

func (s *spyStore) AbandonApproval(ctx context.Context, actionID string) error {
	s.mu.Lock()
	s.abandoned = append(s.abandoned, actionID)
	s.mu.Unlock()
	return s.MemoryStore.AbandonApproval(ctx, actionID)
}

func (s *spyStore) DecideApproval(ctx context.Context, actionID, decidedBy, decision string, chosenParams json.RawMessage, now time.Time) (store.DecideResult, error) {
	s.mu.Lock()
	err := s.decideErr
	s.mu.Unlock()
	if err != nil {
		return store.DecideResult{}, err
	}
	return s.MemoryStore.DecideApproval(ctx, actionID, decidedBy, decision, chosenParams, now)
}

func (s *spyStore) ExpireStale(ctx context.Context, now time.Time) ([]store.ExpiredApproval, error) {
	s.mu.Lock()
	s.expires++
	s.mu.Unlock()
	return s.MemoryStore.ExpireStale(ctx, now)
}

func (s *spyStore) CreatePendingIncident(ctx context.Context, namespace, kind, name string, firstSeen, lastSeen time.Time) (string, error) {
	s.mu.Lock()
	if s.failIncidentCreates > 0 {
		s.failIncidentCreates--
		s.mu.Unlock()
		return "", errors.New("store unavailable")
	}
	s.mu.Unlock()
	return s.MemoryStore.CreatePendingIncident(ctx, namespace, kind, name, firstSeen, lastSeen)
}

func (s *spyStore) expireCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.expires
}

func (s *spyStore) abandonedIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.abandoned...)
}

func (s *spyStore) parked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.parkCalls > 0
}

func (s *spyStore) lastContext() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.contexts) == 0 {
		return nil
	}
	return s.contexts[len(s.contexts)-1]
}

// panickingRemediator is a remediator whose restart_pod blows up.
type panickingRemediator struct{ *countingRestarter }

func (panickingRemediator) RestartPod(context.Context, string, string) error { panic("boom") }
