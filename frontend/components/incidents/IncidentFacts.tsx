import { ArrowLeft } from 'lucide-react'
import Link from 'next/link'
import { Chip } from '@/components/ui'
import {
  failureModeWords,
  formatAbsoluteTime,
  formatDuration,
  humaniseOutcome,
  incidentDisplay,
} from '@/lib/incident-state'
import type { IncidentDetail, IncidentSummary } from '@/lib/types'

// The target is the title, with the name in mono because it is a real
// identifier. Long pod names break anywhere rather than overflowing 360px.
// The state chip comes from incidentDisplay, which can tell an approved fix
// that never ran from one that is running.
export function IncidentHeader({ incident, backHref }: { incident: IncidentDetail; backHref: string }) {
  const display = incidentDisplay(incident)
  return (
    <header className="mb-8">
      <Link
        href={backHref}
        className="mb-4 inline-flex min-h-10 items-center gap-1.5 text-sm text-muted hover:text-text"
      >
        <ArrowLeft aria-hidden="true" className="size-4" />
        Back to incidents
      </Link>
      <h1 className="font-display text-2xl font-semibold tracking-[-0.02em] break-all sm:text-3xl">
        <span className="text-muted">
          {incident.namespace}/{incident.kind}/
        </span>
        <span className="font-mono text-[0.9em]">{incident.name}</span>
      </h1>
      <div className="mt-3 flex flex-wrap items-center gap-x-3 gap-y-2">
        <Chip tone={display.tone}>{display.label}</Chip>
        <span className="text-muted">{failureModeWords(incident.failure_mode)}</span>
      </div>
      {display.note && <p className="mt-2 text-sm text-muted">{display.note}</p>}
    </header>
  )
}

function Fact({ term, children }: { term: string; children: React.ReactNode }) {
  return (
    <div className="grid gap-1 py-3 sm:grid-cols-[10rem_1fr] sm:gap-4">
      <dt className="text-sm text-muted">{term}</dt>
      <dd className="min-w-0 break-words">{children}</dd>
    </div>
  )
}

export function IncidentFacts({ incident }: { incident: IncidentSummary }) {
  const seconds = (Date.parse(incident.last_seen) - Date.parse(incident.first_seen)) / 1000
  return (
    <section aria-label="Facts">
      <dl className="divide-y divide-line border-y border-line">
        <Fact term="First seen">
          <time dateTime={incident.first_seen}>{formatAbsoluteTime(incident.first_seen)}</time>
        </Fact>
        <Fact term="Last seen">
          <time dateTime={incident.last_seen}>{formatAbsoluteTime(incident.last_seen)}</time>
        </Fact>
        <Fact term="First to last seen">{formatDuration(seconds)}</Fact>
        <Fact term="Action">
          {incident.action_type ? (
            <>
              <span className="font-mono text-meta">{incident.action_type}</span>
              {incident.requires_approval !== null && (
                <span className="ml-3 text-muted">
                  {incident.requires_approval ? 'Needs approval' : 'Runs without approval'}
                </span>
              )}
            </>
          ) : (
            '—'
          )}
        </Fact>
        <Fact term="Outcome">{incident.outcome ? humaniseOutcome(incident.outcome) : '—'}</Fact>
      </dl>
      <p className="mt-3 text-sm text-muted">
        SAGE does not store the diagnosis confidence or the exact fix parameters yet.
      </p>
    </section>
  )
}
