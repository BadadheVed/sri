import Link from 'next/link'
import { Table, TBody, TD, TH, THead, TR } from '@/components/ui'
import {
  failureModeWords,
  formatAbsoluteTime,
  formatRelativeTime,
  incidentsHref,
} from '@/lib/incident-state'
import type { IncidentSummary } from '@/lib/types'
import { StateChip } from './StateChip'

export type IncidentTableQuery = { cluster?: string; state?: string; namespace?: string; limit?: number }

type IncidentTableProps = {
  incidents: IncidentSummary[]
  /** Date.now() from the page; a prop so the relative times are testable. */
  now: number
  /** The list's current filters, carried into each detail link so its back link can restore them. */
  query: IncidentTableQuery
}

// Rows, not cards: a table scans down a column and wide ones scroll sideways
// in a focusable region at phone width.
export function IncidentTable({ incidents, now, query }: IncidentTableProps) {
  return (
    <Table label="Incidents">
      <THead>
        <TR>
          <TH>Target</TH>
          <TH>Failure</TH>
          <TH>State</TH>
          <TH>Action</TH>
          <TH>Seen</TH>
        </TR>
      </THead>
      <TBody>
        {incidents.map((incident) => {
          const target = `${incident.namespace}/${incident.kind}/${incident.name}`
          return (
            <TR key={incident.id}>
              <TD className="min-w-56 font-mono text-meta break-all">
                <Link
                  href={incidentsHref(`/incidents/${encodeURIComponent(incident.id)}`, query)}
                  className="underline decoration-line-strong underline-offset-4 hover:decoration-accent"
                >
                  {target}
                </Link>
              </TD>
              <TD className="whitespace-nowrap">{failureModeWords(incident.failure_mode)}</TD>
              <TD>
                <StateChip state={incident.state} />
              </TD>
              <TD>
                {incident.action_type ? <span className="font-mono text-meta">{incident.action_type}</span> : '—'}
                {incident.requires_approval === true && <span className="block text-sm text-muted">Needs approval</span>}
              </TD>
              <TD className="whitespace-nowrap">
                <time dateTime={incident.last_seen} title={formatAbsoluteTime(incident.last_seen)}>
                  {formatRelativeTime(incident.last_seen, now)}
                </time>
              </TD>
            </TR>
          )
        })}
      </TBody>
    </Table>
  )
}
