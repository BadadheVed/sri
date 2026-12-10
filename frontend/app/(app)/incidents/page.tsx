import type { Metadata } from 'next'
import { IncidentFilters } from '@/components/incidents/IncidentFilters'
import { IncidentList } from '@/components/incidents/IncidentList'
import { LoadError } from '@/components/incidents/LoadError'
import { NoDataNotice } from '@/components/incidents/NoDataNotice'
import { PageHeader } from '@/components/shell/PageHeader'
import { loadActiveCluster, loadOrRedirect, serverNow } from '@/lib/incident-data'
import { incidentsHref, parseIncidentQuery } from '@/lib/incident-state'
import type { IncidentSummary } from '@/lib/types'

export const metadata: Metadata = { title: 'Incidents' }

const DESCRIPTION = 'What SAGE detected in the selected cluster, what it decided and what happened.'

export default async function IncidentsPage({
  searchParams,
}: {
  searchParams: Promise<Record<string, string | string[] | undefined>>
}) {
  const query = parseIncidentQuery(await searchParams)
  const active = await loadActiveCluster(query.cluster)

  if ('error' in active) {
    return (
      <>
        <PageHeader title="Incidents" description={DESCRIPTION} />
        <LoadError status={active.error.status} reloadHref={incidentsHref('/incidents', query)} />
      </>
    )
  }

  const { cluster } = active
  if (cluster && !cluster.data_available) {
    return (
      <>
        <PageHeader title="Incidents" description={DESCRIPTION} />
        <NoDataNotice cluster={cluster} />
      </>
    )
  }

  const clusterId = cluster?.id
  const loaded = await loadOrRedirect<{ items: IncidentSummary[] | null }>(
    // The backend takes no cluster parameter; the filters are the whole query.
    incidentsHref('/incidents', { state: query.state, namespace: query.namespace, limit: query.limit }),
  )

  return (
    <>
      <PageHeader title="Incidents" description={DESCRIPTION} />
      <IncidentFilters cluster={clusterId} state={query.state} namespace={query.namespace} />
      {'error' in loaded ? (
        <LoadError status={loaded.error.status} reloadHref={incidentsHref('/incidents', { ...query, cluster: clusterId })} />
      ) : (
        <IncidentList
          incidents={loaded.data.items ?? []}
          now={serverNow()}
          query={{ cluster: clusterId, state: query.state, namespace: query.namespace, limit: query.limit }}
        />
      )}
    </>
  )
}
