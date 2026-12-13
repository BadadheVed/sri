import fs from 'fs'
import path from 'path'

import { EVENT_NAMES, humaniseEventName } from '@/lib/incident-state'

// Every incident audit event the Go reconciler writes either has a hand-written
// label in EVENT_NAMES or is listed here on purpose, because the words of its
// name already read fine ("approval_denied" shows as "Approval denied").
const UNLABELLED_ON_PURPOSE = [
  'action_rejected_invalid_params',
  'approval_context_corrupt',
  'approval_context_lost',
  'approval_denied',
  'approval_duplicate_ignored',
  'approval_expired',
  'approval_park_failed',
  'approval_post_failed',
  'approval_unavailable',
  'remediation_failed',
  'remediation_panicked',
  'verification_failed',
]

const reconcileDir = path.join(__dirname, '..', '..', 'backend', 'internal', 'reconcile')
const run = fs.existsSync(reconcileDir) ? test : test.skip

function backendEvents(): string[] {
  const events = new Set<string>()
  for (const file of fs.readdirSync(reconcileDir).filter((f) => f.endsWith('.go'))) {
    const src = fs.readFileSync(path.join(reconcileDir, file), 'utf8')
    // store.WriteAudit(ctx, incidentID, "event", ...)
    for (const m of src.matchAll(/WriteAudit\(ctx,\s*[^,]+,\s*"([a-z_]+)"/g)) events.add(m[1])
    // failRemediation(..., diag, "event", "outcome", ...): the event is the literal just before an outcome literal.
    for (const m of src.matchAll(/"((?:remediation|verification)_[a-z_]+)"\s*,\s*"(?:not_executed|unverified|unresolved)"/g)) events.add(m[1])
  }
  return [...events].sort()
}

describe('audit event labels follow the backend', () => {
  run('the backend writes at least the events this test knows about', () => {
    const events = backendEvents()
    for (const known of ['diagnosis_no_action', 'action_not_applicable', 'approval_granted', 'failed_pod_evidence', 'remediation_failed', 'verification_failed']) {
      expect(events).toContain(known)
    }
  })

  run('every event type the backend writes has a label or is listed as unlabelled on purpose', () => {
    const missing = backendEvents().filter((e) => !(e in EVENT_NAMES) && !UNLABELLED_ON_PURPOSE.includes(e))
    expect(missing).toEqual([])
  })

  run('nothing is both labelled and listed as unlabelled, and nothing listed is gone from the backend', () => {
    const events = backendEvents()
    expect(UNLABELLED_ON_PURPOSE.filter((e) => e in EVENT_NAMES)).toEqual([])
    expect(UNLABELLED_ON_PURPOSE.filter((e) => !events.includes(e))).toEqual([])
  })

  run('no label is for an event the backend does not write', () => {
    const events = backendEvents()
    expect(Object.keys(EVENT_NAMES).filter((e) => !events.includes(e))).toEqual([])
  })

  test('an unlabelled event still reads as plain words', () => {
    expect(humaniseEventName('approval_denied')).toBe('Approval denied')
  })
})
