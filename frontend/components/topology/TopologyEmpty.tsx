import type { ReactNode } from 'react'
import { Info } from 'lucide-react'

// What stands in for the graph when there is nothing to stream: not
// configured, no data for this cluster, or switched off on the server.
export function TopologyEmpty({ children }: { children: ReactNode }) {
  return (
    <div className="flex max-w-2xl gap-2.5 rounded-ctl border border-line-strong bg-surface-2 p-4 text-sm">
      <Info aria-hidden="true" className="mt-0.5 size-4 shrink-0 text-info" />
      <div className="flex flex-col gap-2">{children}</div>
    </div>
  )
}
