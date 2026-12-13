import Link from 'next/link'
import { INCIDENT_STATES, formatMttr, incidentStateInfo, incidentsHref } from '@/lib/incident-state'
import type { Overview } from '@/lib/types'

// A ruled definition list, not a grid of cards. Numerals use the display face.
export function OverviewFigures({ overview }: { overview: Overview }) {
  const figures = [
    { term: 'Open incidents', value: String(overview.open), hint: null },
    { term: 'Resolved in the window', value: String(overview.counts_by_state.resolved ?? 0), hint: null },
    {
      term: 'Median time to resolve',
      value: formatMttr(overview.mttr_seconds_median),
      hint: overview.mttr_seconds_median === null ? 'No resolved incidents in this window.' : null,
    },
  ]
  return (
    <dl className="grid divide-y divide-line border-y border-line sm:grid-cols-3 sm:divide-x sm:divide-y-0">
      {figures.map(({ term, value, hint }) => (
        <div key={term} className="py-4 sm:px-6 sm:first:pl-0 sm:last:pr-0">
          <dt className="text-sm text-muted">{term}</dt>
          <dd className="mt-1 font-display text-4xl font-semibold tracking-[-0.02em] tabular-nums">{value}</dd>
          {hint && <dd className="mt-1 text-sm text-muted">{hint}</dd>}
        </div>
      ))}
    </dl>
  )
}

// Every state, zeros included, so the list is the same shape every time.
export function OverviewStates({ counts, cluster }: { counts: Overview['counts_by_state']; cluster?: string }) {
  return (
    <ul className="grid max-w-3xl gap-x-12 border-t border-line md:grid-cols-2">
      {INCIDENT_STATES.map((state) => (
        <li key={state} className="border-b border-line">
          <Link
            href={incidentsHref('/incidents', { cluster, state })}
            className="flex min-h-11 items-center justify-between gap-4 px-1 hover:bg-surface-2"
          >
            <span>{incidentStateInfo(state).label}</span>
            <span className="font-display text-lg font-semibold tabular-nums">{counts[state] ?? 0}</span>
          </Link>
        </li>
      ))}
    </ul>
  )
}
