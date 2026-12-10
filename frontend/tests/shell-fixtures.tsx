import type { ReactNode } from 'react'
import { ShellProvider } from '@/components/shell/ShellProvider'
import type { Cluster, User } from '@/lib/types'

// Shared by the shell-*.test.tsx files. Each test file still mocks
// next/navigation itself, because jest.mock only applies to the file that calls it.

export function makeCluster(overrides: Partial<Cluster> & Pick<Cluster, 'id'>): Cluster {
  return {
    name: overrides.id,
    environment: 'production',
    mode: 'agent',
    status: 'connected',
    k8s_version: '',
    node_count: null,
    last_seen: null,
    created_at: '2026-01-01T00:00:00Z',
    data_available: false,
    ...overrides,
  }
}

export const inCluster = makeCluster({
  id: 'home',
  name: 'sage-kind',
  environment: 'development',
  mode: 'in_cluster',
  data_available: true,
})
export const stagingCluster = makeCluster({ id: 'c2', name: 'staging-eu', environment: 'staging' })

export const admin: User = { id: 'u1', email: 'ada@example.com', name: 'Ada Lovelace', role: 'admin' }
export const viewer: User = { id: 'u2', email: 'vic@example.com', name: 'Vic Viewer', role: 'viewer' }

export function Shell({
  me = admin,
  clusters = [inCluster, stagingCluster],
  clustersUnavailable,
  children,
}: {
  me?: User
  clusters?: Cluster[]
  clustersUnavailable?: boolean
  children: ReactNode
}) {
  return (
    <ShellProvider me={me} clusters={clusters} clustersUnavailable={clustersUnavailable}>
      {children}
    </ShellProvider>
  )
}
