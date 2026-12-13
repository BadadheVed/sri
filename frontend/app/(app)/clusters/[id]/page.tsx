import type { Metadata } from 'next'
import { redirect } from 'next/navigation'
import { ClusterDetail } from '@/components/clusters/ClusterDetail'
import { ClusterLoadError } from '@/components/clusters/ClusterLoadError'
import { getMe } from '@/lib/api-server'
import { loadOrRedirect, serverNow } from '@/lib/incident-data'
import type { Cluster } from '@/lib/types'

export const metadata: Metadata = { title: 'Cluster' }

export default async function ClusterDetailPage({ params }: { params: Promise<{ id: string }> }) {
  const { id } = await params
  const me = await getMe()
  if (!me) redirect('/sign-in')

  const href = `/clusters/${encodeURIComponent(id)}`
  // missing: a 404 (or an id the client refuses to send) becomes notFound().
  const loaded = await loadOrRedirect<Cluster>(`/clusters/${encodeURIComponent(id)}`, { missing: true })
  if ('error' in loaded) {
    return <ClusterLoadError message="SAGE could not load this cluster." href={href} />
  }

  return <ClusterDetail cluster={loaded.data} isAdmin={me.role === 'admin'} now={serverNow()} />
}
