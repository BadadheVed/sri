-- Durable Slack approvals: one row per posted approval request, so a backend
-- restart no longer loses it and a click is claimed exactly once. The Helm
-- migration Job re-applies every file on each upgrade, so everything here is
-- IF NOT EXISTS.

CREATE TABLE IF NOT EXISTS pending_approvals (
    action_id UUID PRIMARY KEY REFERENCES remediation_actions(id),
    incident_id UUID NOT NULL REFERENCES incidents(id),
    -- Opaque to the store: the reconciler keeps the incident and the
    -- diagnosis it needs to resume here.
    context JSONB NOT NULL,
    state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'approved', 'denied', 'expired')),
    decided_by TEXT,
    decided_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL
);

-- ExpireStale and PendingApprovalCount only ever look at pending rows.
CREATE INDEX IF NOT EXISTS pending_approvals_pending_expires_idx
    ON pending_approvals (expires_at) WHERE state = 'pending';
