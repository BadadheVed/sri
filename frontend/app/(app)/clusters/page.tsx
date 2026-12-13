import type { Metadata } from 'next'
import { redirect } from 'next/navigation'
import { ClusterList } from '@/components/clusters/ClusterList'
import { getMe } from '@/lib/api-server'
import { loadClusters, serverNow } from '@/lib/incident-data'

export const metadata: Metadata = { title: 'Clusters' }

export default async function ClustersPage() {
  const me = await getMe()
  if (!me) redirect('/sign-in')

  const loaded = await loadClusters()
  return (
    <ClusterList
      // A Go nil slice arrives as null, which is an empty list; a failed load is null here.
      clusters={'error' in loaded ? null : (loaded.data ?? [])}
      isAdmin={me.role === 'admin'}
      now={serverNow()}
    />
  )
}
