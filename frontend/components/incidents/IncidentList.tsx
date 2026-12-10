import Link from 'next/link'
import { DEFAULT_LIMIT, MAX_LIMIT, incidentsHref } from '@/lib/incident-state'
import type { IncidentSummary } from '@/lib/types'
import { IncidentTable } from './IncidentTable'

type IncidentListProps = {
  incidents: IncidentSummary[]
  now: number
  query: { cluster?: string; state?: string; namespace?: string; limit: number }
}

// The table, or the words for why there is no table. An empty list and an
// empty filtered list say different things and point at different next steps.
export function IncidentList({ incidents, now, query }: IncidentListProps) {
  const filtered = Boolean(query.state || query.namespace)

  if (incidents.length === 0) {
    return filtered ? (
      <p className="text-muted">
        No incidents match these filters.{' '}
        <Link href={incidentsHref('/incidents', { cluster: query.cluster })} className="text-text underline underline-offset-4">
          Clear filters
        </Link>
      </p>
    ) : (
      <p className="text-muted">No incidents yet. When a pod fails, it appears here within seconds.</p>
    )
  }

  // The list is full when it holds exactly what was asked for, so there may be more.
  const mayHaveMore = incidents.length >= query.limit
  const canShowMore = mayHaveMore && query.limit < MAX_LIMIT
  // Detail links carry the filters and a raised page size, so the back link restores the same list.
  const detailQuery = {
    cluster: query.cluster,
    state: query.state,
    namespace: query.namespace,
    limit: query.limit > DEFAULT_LIMIT ? query.limit : undefined,
  }

  return (
    <>
      <IncidentTable incidents={incidents} now={now} query={detailQuery} />
      <div className="mt-4 flex flex-wrap items-center gap-x-4 gap-y-2 text-sm text-muted">
        <p>Showing {incidents.length} most recent</p>
        {canShowMore && (
          <Link
            href={incidentsHref('/incidents', { ...detailQuery, limit: Math.min(MAX_LIMIT, query.limit + DEFAULT_LIMIT) })}
            className="inline-flex min-h-10 items-center text-text underline underline-offset-4"
          >
            Show more
          </Link>
        )}
        {mayHaveMore && !canShowMore && <p>That is the most the list shows. Filter by state or namespace to narrow it.</p>}
      </div>
    </>
  )
}
