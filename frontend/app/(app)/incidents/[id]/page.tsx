import type { Metadata } from 'next'
import { IncidentFacts, IncidentHeader } from '@/components/incidents/IncidentFacts'
import { IncidentTimeline } from '@/components/incidents/IncidentTimeline'
import { LoadError } from '@/components/incidents/LoadError'
import { PageHeader } from '@/components/shell/PageHeader'
import { loadOrRedirect } from '@/lib/incident-data'
import { incidentsHref, parseIncidentQuery } from '@/lib/incident-state'
import type { IncidentDetail } from '@/lib/types'

export const metadata: Metadata = { title: 'Incident' }

export default async function IncidentDetailPage({
  params,
  searchParams,
}: {
  params: Promise<{ id: string }>
  searchParams: Promise<Record<string, string | string[] | undefined>>
}) {
  const { id } = await params
  const query = parseIncidentQuery(await searchParams)
  // The list's filters, so Back returns to the same view.
  const filters = {
    cluster: query.cluster,
    state: query.state,
    namespace: query.namespace,
    limit: query.limit > 50 ? query.limit : undefined,
  }
  const backHref = incidentsHref('/incidents', filters)
  const incidentPath = `/incidents/${encodeURIComponent(id)}`

  const loaded = await loadOrRedirect<IncidentDetail>(incidentPath, { missing: true })
  if ('error' in loaded) {
    // A page of its own needs a title, and the reload keeps the filters Back uses.
    return (
      <>
        <PageHeader title="Incident" />
        <LoadError status={loaded.error.status} reloadHref={incidentsHref(incidentPath, filters)} />
      </>
    )
  }
  const incident = loaded.data

  return (
    <>
      <IncidentHeader incident={incident} backHref={backHref} />
      <IncidentFacts incident={incident} />
      <section className="mt-10" aria-labelledby="timeline">
        <h2 id="timeline" className="mb-3 text-xl">
          Timeline
        </h2>
        <IncidentTimeline incident={incident} />
      </section>
    </>
  )
}
