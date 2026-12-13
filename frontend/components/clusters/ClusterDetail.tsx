import type { ReactNode } from 'react'
import Link from 'next/link'
import { ArrowLeft } from 'lucide-react'
import { AuthMessage } from '@/components/auth/AuthMessage'
import { ButtonLink } from '@/components/ui'
import { withCluster } from '@/lib/cluster-context'
import { environmentLabel, modeLabel, noDataSentence, nodeCountText } from '@/lib/cluster-status'
import { formatAbsoluteTime, formatRelativeTime } from '@/lib/incident-state'
import type { Cluster } from '@/lib/types'
import { ClusterActions } from './ClusterActions'
import { StatusChip } from './StatusChip'

const DASH = '—'

function Fact({ term, children }: { term: string; children: ReactNode }) {
  return (
    <div className="grid gap-1 py-3 sm:grid-cols-[10rem_1fr] sm:gap-4">
      <dt className="text-sm text-muted">{term}</dt>
      <dd className="min-w-0 break-words">{children}</dd>
    </div>
  )
}

type ClusterDetailProps = {
  cluster: Cluster
  isAdmin: boolean
  /** Date.now() from the page; a prop so the relative time is testable. */
  now: number
}

export function ClusterDetail({ cluster, isAdmin, now }: ClusterDetailProps) {
  const inCluster = cluster.mode === 'in_cluster'
  return (
    <>
      <header className="mb-8">
        <Link href="/clusters" className="mb-4 inline-flex min-h-10 items-center gap-1.5 text-sm text-muted hover:text-text">
          <ArrowLeft aria-hidden="true" className="size-4" />
          Back to clusters
        </Link>
        <h1 className="font-display text-2xl font-semibold tracking-[-0.02em] break-words sm:text-3xl">{cluster.name}</h1>
        <div className="mt-3 flex flex-wrap items-center gap-x-3 gap-y-2">
          <StatusChip cluster={cluster} />
          <span className="text-muted">{environmentLabel(cluster.environment)}</span>
        </div>
      </header>

      <section aria-label="Facts">
        <dl className="divide-y divide-line border-y border-line">
          <Fact term="Mode">{modeLabel(cluster.mode)}</Fact>
          <Fact term="Kubernetes version">
            {cluster.k8s_version ? <span className="font-mono text-meta">{cluster.k8s_version}</span> : DASH}
          </Fact>
          <Fact term="Nodes">{nodeCountText(cluster)}</Fact>
          <Fact term="Last seen">
            {cluster.last_seen ? (
              <time dateTime={cluster.last_seen} title={formatAbsoluteTime(cluster.last_seen)}>
                {formatRelativeTime(cluster.last_seen, now)}
              </time>
            ) : (
              DASH
            )}
          </Fact>
          <Fact term="Created">
            <time dateTime={cluster.created_at}>{formatAbsoluteTime(cluster.created_at)}</time>
          </Fact>
        </dl>
      </section>

      <section aria-label="Data" className="mt-8">
        {cluster.data_available ? (
          <div className="flex flex-wrap gap-3">
            <ButtonLink href={withCluster('/topology', cluster.id)}>View topology</ButtonLink>
            <ButtonLink href={withCluster('/incidents', cluster.id)}>View incidents</ButtonLink>
          </div>
        ) : (
          <AuthMessage tone="notice" className="max-w-2xl">
            {noDataSentence(cluster, 'incident or topology')}
          </AuthMessage>
        )}
      </section>

      {inCluster ? (
        <p className="mt-8 text-muted">This is the cluster SAGE runs in. It can&apos;t be removed.</p>
      ) : (
        isAdmin && (
          <section aria-labelledby="manage" className="mt-10">
            <h2 id="manage" className="mb-4 text-xl">
              Manage this cluster
            </h2>
            <ClusterActions cluster={cluster} />
          </section>
        )
      )}
    </>
  )
}
