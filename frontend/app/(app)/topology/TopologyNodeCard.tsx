'use client'

import { Handle, Position, type Node, type NodeProps } from '@xyflow/react'
import { cn } from '@/lib/cn'
import type { TopologyNode } from '@/lib/topology'

export type ServiceNodeData = { node: TopologyNode } & Record<string, unknown>
export type ServiceFlowNode = Node<ServiceNodeData, 'service'>

// A stub is a service the edges point at that is not one of the selected
// namespaces' own services, so it is dashed and faded: present, not in focus.
export default function TopologyNodeCard({ data }: NodeProps<ServiceFlowNode>) {
  const { node } = data
  return (
    <div
      data-stub={node.stub || undefined}
      className={cn(
        'w-[220px] rounded-ctl border bg-surface px-3 py-2.5 text-text',
        node.stub ? 'border-dashed border-line-strong opacity-60' : 'border-line',
      )}
    >
      <Handle type="target" position={Position.Left} />
      <p className="truncate font-sans text-sm font-semibold" title={node.name}>
        {node.name}
      </p>
      <p className="truncate text-xs text-muted" title={node.namespace}>
        {node.namespace}
        {node.stub ? ' (outside the selection)' : ''}
      </p>
      {node.ports.length > 0 && (
        <ul aria-label="Ports" className="mt-2 flex list-none flex-wrap gap-1 p-0">
          {node.ports.map((p) => (
            <li
              key={`${p.port}/${p.protocol}`}
              className="rounded-chip border border-line bg-surface-2 px-1.5 font-mono text-xs text-muted"
            >
              {p.port}/{p.protocol} to {p.targetPort}
            </li>
          ))}
        </ul>
      )}
      <Handle type="source" position={Position.Right} />
    </div>
  )
}
