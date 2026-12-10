import Link from 'next/link'
import { Chip, Table, TBody, TD, TH, THead, TR } from '@/components/ui'
import { environmentLabel, nodeCountText } from '@/lib/cluster-status'
import { formatAbsoluteTime, formatRelativeTime } from '@/lib/incident-state'
import type { Cluster } from '@/lib/types'
import { StatusChip } from './StatusChip'

const DASH = '—'

type ClusterTableProps = {
  clusters: Cluster[]
  /** Date.now() from the page; a prop so the relative times are testable and the server and browser agree. */
  now: number
}

// Rows, not cards: a table scans down a column, and a wide one scrolls
// sideways in a focusable region at phone width.
export function ClusterTable({ clusters, now }: ClusterTableProps) {
  return (
    <Table label="Clusters">
      <THead>
        <TR>
          <TH>Name</TH>
          <TH>Environment</TH>
          <TH>Status</TH>
          <TH>Kubernetes version</TH>
          <TH numeric>Nodes</TH>
          <TH>Last seen</TH>
        </TR>
      </THead>
      <TBody>
        {clusters.map((cluster) => (
          <TR key={cluster.id}>
            <TD className="min-w-44">
              <Link
                href={`/clusters/${encodeURIComponent(cluster.id)}`}
                className="font-medium break-words underline decoration-line-strong underline-offset-4 hover:decoration-accent"
              >
                {cluster.name}
              </Link>
              {cluster.mode === 'in_cluster' && <Chip className="ml-2 align-middle">In-cluster</Chip>}
            </TD>
            <TD>{environmentLabel(cluster.environment)}</TD>
            <TD>
              <StatusChip cluster={cluster} />
            </TD>
            <TD className={cluster.k8s_version ? 'font-mono text-meta' : undefined}>{cluster.k8s_version || DASH}</TD>
            <TD numeric>{nodeCountText(cluster)}</TD>
            <TD className="whitespace-nowrap">
              {cluster.last_seen ? (
                <time dateTime={cluster.last_seen} title={formatAbsoluteTime(cluster.last_seen)}>
                  {formatRelativeTime(cluster.last_seen, now)}
                </time>
              ) : (
                DASH
              )}
            </TD>
          </TR>
        ))}
      </TBody>
    </Table>
  )
}
