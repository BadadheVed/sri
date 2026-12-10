'use client'

import Link from 'next/link'
import { usePathname, useRouter, useSearchParams } from 'next/navigation'
import { Chip, SelectField } from '@/components/ui'
import { withCluster } from '@/lib/cluster-context'
import { clusterStatusInfo } from '@/lib/cluster-status'
import type { Cluster } from '@/lib/types'
import { useShell } from './ShellProvider'

const optionLabel = (cluster: Cluster) => `${cluster.name} (${cluster.environment})`

const textLink = 'font-medium text-text underline underline-offset-4 hover:text-accent'

// The cluster is the product's primary context, so it sits at the top of the
// rail and lives in the URL. Choosing one keeps the screen and its other query
// parameters and only swaps ?cluster=.
export function ClusterSwitcher() {
  const { clusters, clustersUnavailable, activeCluster } = useShell()
  const router = useRouter()
  const pathname = usePathname()
  const query = useSearchParams().toString()

  if (!activeCluster) {
    return (
      <div>
        <p className="text-sm font-medium text-text">Cluster</p>
        <p className="mt-1.5 text-[15px] text-muted">
          {clustersUnavailable ? 'Clusters unavailable' : 'No clusters yet'}
        </p>
        <Link href="/clusters" className={`${textLink} mt-1 inline-flex min-h-10 items-center text-sm`}>
          Go to Clusters
        </Link>
      </div>
    )
  }

  // One status map for the whole product: a pending agent cluster reads
  // "Waiting for agent", a pending in-cluster one "Starting".
  const status = clusterStatusInfo(activeCluster)

  return (
    <SelectField
      label="Cluster"
      value={activeCluster.id}
      // The rail is 232px, so a long "name (environment)" is cut off in the
      // closed select; the title carries the whole of it, and the type is a
      // step smaller with a tighter chevron gutter to keep more of it in view.
      title={optionLabel(activeCluster)}
      className="[&_select]:pr-7 [&_select]:pl-2.5 [&_select]:text-sm"
      // The hash is not part of usePathname or useSearchParams, so it is read from
      // the location at the moment of the change.
      onChange={(event) =>
        router.replace(withCluster(`${pathname}${query ? `?${query}` : ''}${window.location.hash}`, event.target.value))
      }
      hint={
        <Chip tone={status.tone}>{status.label}</Chip>
      }
    >
      {clusters.map((cluster) => (
        <option key={cluster.id} value={cluster.id}>
          {optionLabel(cluster)}
        </option>
      ))}
    </SelectField>
  )
}
