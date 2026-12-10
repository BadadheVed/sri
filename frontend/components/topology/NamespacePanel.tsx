'use client'

import { Checkbox } from '@/components/ui'
import type { NamespaceInfo } from '@/lib/topology'

type NamespacePanelProps = {
  namespaces: NamespaceInfo[]
  selected: string[]
  onToggle: (name: string) => void
  /** True until the first namespaces frame: the list is not here yet, which is not the same as empty. */
  loading?: boolean
}

const services = (n: number) => `${n} ${n === 1 ? 'service' : 'services'}`

// A 240px column beside the graph from 1024px; above the graph below that,
// where the list scrolls inside a short box so the graph stays on screen.
export function NamespacePanel({ namespaces, selected, onToggle, loading = false }: NamespacePanelProps) {
  return (
    <section aria-labelledby="topology-namespaces" className="flex min-h-0 flex-col lg:w-60 lg:shrink-0">
      <h2 id="topology-namespaces" className="mb-2 text-base">
        Namespaces
      </h2>
      {namespaces.length === 0 ? (
        <p className="text-sm text-muted">{loading ? 'Connecting…' : 'No namespaces reported yet.'}</p>
      ) : (
        <ul
          aria-label="Namespaces to show"
          tabIndex={0}
          className="m-0 max-h-40 list-none overflow-y-auto p-0 lg:max-h-none lg:flex-1"
        >
          {namespaces.map((ns) => (
            <li key={ns.name}>
              <Checkbox
                label={ns.name}
                description={services(ns.services)}
                checked={selected.includes(ns.name)}
                onChange={() => onToggle(ns.name)}
              />
            </li>
          ))}
        </ul>
      )}
      <p className="mt-3 border-t border-line pt-3 text-sm text-muted">
        Edge label: requests per second. Dashed edge: errors seen.
      </p>
    </section>
  )
}
