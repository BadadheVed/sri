import Link from 'next/link'
import { Info } from 'lucide-react'
import { noDataSentence } from '@/lib/cluster-status'
import type { Cluster } from '@/lib/types'

// Incident data exists only for the cluster SAGE runs in. For any other
// cluster the screens show this instead of zeros that would look like a
// healthy cluster.
export function NoDataNotice({ cluster }: { cluster: Pick<Cluster, 'id' | 'name'> & Partial<Pick<Cluster, 'mode'>> }) {
  return (
    <div className="flex max-w-2xl gap-2.5 rounded-ctl border border-line-strong bg-surface-2 p-4 text-sm">
      <Info aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-info" />
      <div className="flex flex-col gap-2">
        <p>{noDataSentence({ mode: cluster.mode ?? 'agent' }, 'incident')}</p>
        <p>
          <Link href={`/clusters/${encodeURIComponent(cluster.id)}`} className="font-medium underline underline-offset-4">
            Open {cluster.name}
          </Link>{' '}
          to see its status.
        </p>
      </div>
    </div>
  )
}
