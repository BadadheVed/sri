import type { Metadata } from 'next'
import Link from 'next/link'
import { IncidentTable } from '@/components/incidents/IncidentTable'
import { LoadError } from '@/components/incidents/LoadError'
import { NoDataNotice } from '@/components/incidents/NoDataNotice'
import { OverviewFigures, OverviewStates } from '@/components/incidents/OverviewPanels'
import { WindowSelect } from '@/components/incidents/WindowSelect'
import { PageHeader } from '@/components/shell/PageHeader'
import { loadActiveCluster, loadOrRedirect, serverNow } from '@/lib/incident-data'
import { incidentsHref, parseIncidentQuery, parseWindow } from '@/lib/incident-state'
import type { IncidentSummary, Overview } from '@/lib/types'

export const metadata: Metadata = { title: 'Overview' }

export default async function OverviewPage({
  searchParams,
}: {
  searchParams: Promise<Record<string, string | string[] | undefined>>
}) {
  const params = await searchParams
  const window = parseWindow(params.window)
  const clusterParam = parseIncidentQuery(params).cluster
  const active = await loadActiveCluster(clusterParam)

  // Reload goes back to this same view, cluster and window included.
  const reloadParams = new URLSearchParams({ window })
  if (clusterParam) reloadParams.set('cluster', clusterParam)
  const reloadHref = `/overview?${reloadParams.toString()}`
  if ('error' in active) {
    return (
      <>
        <PageHeader title="Overview" description="How many incidents are open and how long fixes take." />
        <LoadError status={active.error.status} reloadHref={reloadHref} />
      </>
    )
  }

  const { cluster } = active
  const description = cluster
    ? `Incidents in ${cluster.name}, and how long fixes take.`
    : 'How many incidents are open and how long fixes take.'

  // Incident data exists only for the cluster SAGE runs in; showing zeros for
  // any other cluster would look like good news.
  if (cluster && !cluster.data_available) {
    return (
      <>
        <PageHeader title="Overview" description={description} />
        <NoDataNotice cluster={cluster} />
      </>
    )
  }

  const [overview, recent] = await Promise.all([
    loadOrRedirect<Overview>(`/overview?window=${window}`),
    loadOrRedirect<{ items: IncidentSummary[] | null }>('/incidents?limit=8'),
  ])
  const clusterId = cluster?.id
  const now = serverNow()

  return (
    <>
      <PageHeader title="Overview" description={description} actions={<WindowSelect value={window} cluster={clusterId} />} />

      {'error' in overview ? (
        <LoadError status={overview.error.status} reloadHref={reloadHref} />
      ) : (
        <>
          <OverviewFigures overview={overview.data} />
          <section className="mt-10" aria-labelledby="by-state">
            <h2 id="by-state" className="mb-3 text-xl">
              By state
            </h2>
            <OverviewStates counts={overview.data.counts_by_state} cluster={clusterId} />
          </section>
        </>
      )}

      <section className="mt-10" aria-labelledby="recent">
        <div className="mb-3 flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
          <h2 id="recent" className="text-xl">
            Recent incidents
          </h2>
          <Link
            href={incidentsHref('/incidents', { cluster: clusterId })}
            className="inline-flex min-h-10 items-center text-sm underline underline-offset-4"
          >
            View all incidents
          </Link>
        </div>
        {'error' in recent ? (
          <LoadError status={recent.error.status} reloadHref={reloadHref} />
        ) : (recent.data.items ?? []).length === 0 ? (
          <p className="text-muted">No incidents in this window. When a pod fails, it appears here within seconds.</p>
        ) : (
          <IncidentTable incidents={recent.data.items ?? []} now={now} query={{ cluster: clusterId }} />
        )}
      </section>
    </>
  )
}
