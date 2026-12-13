'use client'

import { createContext, useContext, useMemo, type ReactNode } from 'react'
import { useSearchParams } from 'next/navigation'
import { resolveActiveCluster } from '@/lib/cluster-context'
import type { Cluster, User } from '@/lib/types'

type ShellValue = {
  me: User
  clusters: Cluster[]
  /** True when the cluster list could not be loaded, so an empty list does not mean "no clusters". */
  clustersUnavailable: boolean
  /** The cluster the URL names, else the in-cluster one, else the first, else null. */
  activeCluster: Cluster | null
  isAdmin: boolean
}

const ShellContext = createContext<ShellValue | null>(null)

type ShellProviderProps = {
  me: User
  clusters: Cluster[]
  clustersUnavailable?: boolean
  children: ReactNode
}

// The layout is a server component and never sees the query string, so the
// active cluster is derived here, on the client, from ?cluster= and follows it
// as the URL changes.
export function ShellProvider({ me, clusters, clustersUnavailable = false, children }: ShellProviderProps) {
  const param = useSearchParams().get('cluster')

  const value = useMemo<ShellValue>(
    () => ({
      me,
      clusters,
      clustersUnavailable,
      activeCluster: resolveActiveCluster(param, clusters),
      isAdmin: me.role === 'admin',
    }),
    [me, clusters, clustersUnavailable, param],
  )

  return <ShellContext.Provider value={value}>{children}</ShellContext.Provider>
}

export function useShell(): ShellValue {
  const value = useContext(ShellContext)
  if (!value) throw new Error('useShell must be used inside <ShellProvider>')
  return value
}
