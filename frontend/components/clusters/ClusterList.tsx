import { PageHeader } from '@/components/shell/PageHeader'
import { ButtonLink } from '@/components/ui'
import type { Cluster } from '@/lib/types'
import { ClusterLoadError } from './ClusterLoadError'
import { ClusterTable } from './ClusterTable'

type ClusterListProps = {
  /** null when the list could not be loaded. */
  clusters: Cluster[] | null
  isAdmin: boolean
  now: number
}

function ConnectLink() {
  return <ButtonLink href="/clusters/new" variant="primary">Connect a cluster</ButtonLink>
}

// The whole Clusters screen. Connecting is admin-only. The action sits in the
// header, and stays there when the list fails to load because connecting does
// not depend on the list. An empty list moves it into the empty state, where
// it is the one thing to do, so it is not shown twice.
export function ClusterList({ clusters, isAdmin, now }: ClusterListProps) {
  const empty = clusters !== null && clusters.length === 0
  return (
    <>
      <PageHeader
        title="Clusters"
        description="Where SAGE watches and heals."
        actions={isAdmin && !empty ? <ConnectLink /> : undefined}
      />
      {clusters === null ? (
        <ClusterLoadError message="SAGE could not load clusters." href="/clusters" />
      ) : empty ? (
        <div className="flex max-w-prose flex-col items-start gap-4">
          <p className="text-muted">
            No clusters connected yet.{isAdmin ? '' : ' Ask an admin to connect one.'}
          </p>
          {isAdmin && <ConnectLink />}
        </div>
      ) : (
        <ClusterTable clusters={clusters} now={now} />
      )}
    </>
  )
}
