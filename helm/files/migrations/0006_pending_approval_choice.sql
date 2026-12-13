-- What the approver chose in Slack with a decision (set_image_pull_secret: the
-- pull secret's name picked from the dropdown), written in the same statement
-- that claims the decision, for the winning click only. NULL when the action
-- needs no choice. The Helm migration Job re-applies every file on each
-- upgrade, so this is IF NOT EXISTS.

ALTER TABLE pending_approvals ADD COLUMN IF NOT EXISTS chosen_params JSONB;

-- Repair approvals expired by a backend that could stop before recording the
-- action outcome. Later expiries write both rows in the same transaction.
UPDATE remediation_actions AS a SET status = 'failed', outcome = 'not_executed'
FROM pending_approvals AS p
WHERE p.action_id = a.id AND p.state = 'expired'
  AND a.outcome IS NULL AND a.executed_at IS NULL;
