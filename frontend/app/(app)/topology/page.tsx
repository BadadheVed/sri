'use client'

import { useMemo, useState, type CSSProperties, type ReactNode } from 'react'
import Link from 'next/link'
import { useRouter } from 'next/navigation'
import { Background, Controls, MiniMap, ReactFlow, type Edge } from '@xyflow/react'
import '@xyflow/react/dist/style.css'
import { Button } from '@/components/ui'
import { ConnectionChip } from '@/components/topology/ConnectionChip'
import { NamespacePanel } from '@/components/topology/NamespacePanel'
import { TopologyEmpty } from '@/components/topology/TopologyEmpty'
import { PageHeader } from '@/components/shell/PageHeader'
import { useShell } from '@/components/shell/ShellProvider'
import { StopStreaming, useTopologyStream } from '@/hooks/useTopologyStream'
import { useResolvedTheme } from '@/hooks/useResolvedTheme'
import { ApiError, topologyTicket } from '@/lib/api'
import { noDataSentence } from '@/lib/cluster-status'
import {
  edgeLabel,
  edgeStyle,
  memoLayout,
  type TopologyEdge,
  type TopologyNode,
} from '@/lib/topology'
import TopologyNodeCard, { type ServiceFlowNode } from './TopologyNodeCard'

const nodeTypes = { service: TopologyNodeCard }

// The nodes are controlled and nothing writes React Flow's measurements back
// into them, so the minimap (which only draws nodes that have dimensions) would
// stay empty. These match the card's width and a typical card height.
const NODE_WIDTH = 220
const NODE_HEIGHT = 100

// Identity caches: unchanged snapshot objects map to the same React Flow objects.
const nodeCache = new WeakMap<TopologyNode, { x: number; y: number; flow: ServiceFlowNode }>()
const edgeCache = new WeakMap<TopologyEdge, Edge>()

// React Flow reads its colours from --xy-* variables. Pointing them at the
// SAGE tokens restyles the canvas, controls and minimap in both themes with no
// colour value of its own; colorMode covers what is left (its own defaults).
const flowVars = {
  '--xy-background-color': 'var(--bg)',
  '--xy-background-pattern-color': 'var(--line)',
  '--xy-edge-stroke': 'var(--muted)',
  '--xy-edge-label-color': 'var(--text)',
  '--xy-edge-label-background-color': 'var(--surface)',
  '--xy-handle-background-color': 'var(--line-strong)',
  '--xy-handle-border-color': 'var(--surface)',
  '--xy-controls-button-background-color': 'var(--surface)',
  '--xy-controls-button-background-color-hover': 'var(--surface-2)',
  '--xy-controls-button-color': 'var(--text)',
  '--xy-controls-button-border-color': 'var(--line)',
  '--xy-minimap-background-color': 'var(--surface)',
  '--xy-minimap-mask-background-color': 'color-mix(in oklab, var(--bg) 70%, transparent)',
  '--xy-minimap-node-background-color': 'var(--line-strong)',
  '--xy-attribution-background-color': 'color-mix(in oklab, var(--surface) 80%, transparent)',
} as CSSProperties

const SIGN_IN = `/sign-in?next=${encodeURIComponent('/topology')}`

// A ticket call that never answers would leave the stream "connecting" for
// good; past this it counts as a failed attempt and the hook backs off.
const TICKET_TIMEOUT_MS = 15_000

// The ticket is single use, so this runs for every connection attempt.
async function ticketUrl(base: string): Promise<string> {
  const controller = new AbortController()
  let timer: ReturnType<typeof setTimeout> | undefined
  const timedOut = new Promise<never>((_, reject) => {
    timer = setTimeout(() => {
      controller.abort()
      reject(new Error('The topology ticket request timed out'))
    }, TICKET_TIMEOUT_MS)
  })
  try {
    const t = await Promise.race([topologyTicket(controller.signal), timedOut])
    return `${base}${base.includes('?') ? '&' : '?'}ticket=${encodeURIComponent(t.ticket)}`
  } finally {
    clearTimeout(timer)
  }
}

export default function TopologyPage() {
  const router = useRouter()
  const { activeCluster } = useShell()
  const theme = useResolvedTheme()
  // Not a secret, and absent when live topology is not set up.
  const base = process.env.NEXT_PUBLIC_TOPOLOGY_WS_URL || undefined
  const noData = activeCluster !== null && !activeCluster.data_available
  // "Off" belongs to one cluster and one attempt: it is remembered as the key
  // it was seen under, so a cluster switch or Try again clears it with no effect.
  const [attempt, setAttempt] = useState(0)
  const [disabledKey, setDisabledKey] = useState<string | null>(null)
  const streamKey = `${activeCluster?.id ?? ''}:${attempt}`
  const disabled = disabledKey === streamKey

  // Errors that retrying cannot fix stop the stream with a message; everything
  // else is thrown on so the hook backs off and tries again.
  const getUrl = useMemo(() => {
    if (!base || noData) return undefined
    return async () => {
      try {
        return await ticketUrl(base)
      } catch (error) {
        if (error instanceof ApiError && error.status === 401) {
          router.replace(SIGN_IN)
          throw new StopStreaming('Signed out')
        }
        if (error instanceof ApiError && error.code === 'topology_disabled') {
          setDisabledKey(streamKey)
          throw new StopStreaming('Topology disabled')
        }
        throw error
      }
    }
  }, [base, noData, router, streamKey])

  const { namespaces, namespacesLoaded, snapshot, status, selected, subscribe } = useTopologyStream(getUrl)

  const { nodes, edges } = useMemo(() => {
    if (!snapshot) return { nodes: [] as ServiceFlowNode[], edges: [] as Edge[] }
    const positions = memoLayout(snapshot.nodes)
    const ids = new Set(snapshot.nodes.map((n) => n.id))

    const nodes = snapshot.nodes.map((n) => {
      const pos = positions[n.id]
      const cached = nodeCache.get(n)
      if (cached && cached.x === pos.x && cached.y === pos.y) return cached.flow
      const flow: ServiceFlowNode = {
        id: n.id,
        type: 'service',
        position: { x: pos.x, y: pos.y },
        initialWidth: NODE_WIDTH,
        initialHeight: NODE_HEIGHT,
        data: { node: n },
      }
      nodeCache.set(n, { x: pos.x, y: pos.y, flow })
      return flow
    })

    const edges = snapshot.edges
      .filter((e) => ids.has(e.source) && ids.has(e.target))
      .map((e) => {
        const cached = edgeCache.get(e)
        if (cached) return cached
        const flow: Edge = {
          id: `${e.source}>${e.target}`,
          source: e.source,
          target: e.target,
          label: edgeLabel(e),
          style: edgeStyle(e),
        }
        edgeCache.set(e, flow)
        return flow
      })
    return { nodes, edges }
  }, [snapshot])

  const toggle = (name: string) => {
    const next = selected.includes(name)
      ? selected.filter((s) => s !== name)
      : [...selected, name]
    subscribe(next)
  }

  const where = activeCluster ? ` for ${activeCluster.name}` : ''
  let blocked: ReactNode = null
  if (noData && activeCluster) {
    blocked = (
      <TopologyEmpty>
        <p>{noDataSentence(activeCluster, 'topology')}</p>
        <p>
          <Link
            href={`/clusters/${encodeURIComponent(activeCluster.id)}`}
            className="font-medium underline underline-offset-4"
          >
            Open {activeCluster.name}
          </Link>{' '}
          to see its status.
        </p>
      </TopologyEmpty>
    )
  } else if (!base) {
    blocked = (
      <TopologyEmpty>
        <p>Live topology isn&apos;t configured. Set NEXT_PUBLIC_TOPOLOGY_WS_URL to the backend&apos;s WebSocket address.</p>
      </TopologyEmpty>
    )
  } else if (disabled) {
    blocked = (
      <TopologyEmpty>
        <p>Live topology is off on this server.</p>
        <div>
          <Button type="button" variant="secondary" size="sm" onClick={() => setAttempt((n) => n + 1)}>
            Try again
          </Button>
        </div>
      </TopologyEmpty>
    )
  }

  // Said above the canvas (not over it, where it would hide nodes) while there is little to draw.
  let notice: string | null = null
  if (!blocked) {
    if (selected.length === 0) notice = namespaces.length > 0 ? 'Select a namespace to see its services.' : null
    else if (snapshot && snapshot.edges.length === 0) notice = 'No traffic seen in the selected namespaces yet.'
  }

  return (
    // data-wide-page lets the shell lift its width cap and become a viewport-high
    // column for this route; this fills what is left under any shell notice.
    <div data-wide-page className="flex flex-col lg:min-h-0 lg:flex-1">
      <PageHeader
        title="Topology"
        description={`Services in the cluster${where} and the traffic between them.`}
        actions={blocked ? undefined : <ConnectionChip status={status} />}
      />
      {blocked ?? (
        <div className="flex min-h-0 flex-1 flex-col gap-4 lg:flex-row lg:gap-6">
          <NamespacePanel namespaces={namespaces} selected={selected} onToggle={toggle} loading={!namespacesLoaded} />
          <div className="flex min-w-0 flex-col gap-2 lg:min-h-0 lg:flex-1">
            {notice && <p className="text-sm text-muted">{notice}</p>}
            <div className="h-[70dvh] min-h-80 overflow-hidden rounded-panel border border-line lg:h-auto lg:min-h-0 lg:flex-1">
              <ReactFlow
                nodes={nodes}
                edges={edges}
                nodeTypes={nodeTypes}
                colorMode={theme}
                style={flowVars}
                onlyRenderVisibleElements
                fitView
                nodesConnectable={false}
                aria-label="Service topology graph"
              >
                <Background gap={20} size={1.5} />
                <Controls showInteractive={false} />
                <MiniMap pannable zoomable style={{ width: 160, height: 110 }} className="max-sm:hidden!" />
              </ReactFlow>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}
