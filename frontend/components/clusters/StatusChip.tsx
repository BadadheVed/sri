import { Chip } from '@/components/ui'
import { clusterStatusInfo } from '@/lib/cluster-status'
import type { Cluster } from '@/lib/types'

// The status is always said in words; the tone only backs them up. Mode is part
// of the input because "pending" means "waiting for an agent" for one mode and
// "starting" for the other.
export function StatusChip({ cluster }: { cluster: Pick<Cluster, 'status' | 'mode'> }) {
  const { label, tone } = clusterStatusInfo(cluster)
  return <Chip tone={tone}>{label}</Chip>
}
