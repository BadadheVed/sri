import Link from 'next/link'
import { cn } from '@/lib/cn'
import type { OverviewWindow } from '@/lib/types'

const WINDOWS: { value: OverviewWindow; label: string }[] = [
  { value: '24h', label: '24 hours' },
  { value: '7d', label: '7 days' },
  { value: '30d', label: '30 days' },
]

// Links, not a script-driven select: each choice is a URL, so it works without
// JavaScript, survives a reload and keeps ?cluster=.
export function WindowSelect({ value, cluster }: { value: OverviewWindow; cluster?: string }) {
  return (
    <nav aria-label="Time window" className="flex overflow-hidden rounded-ctl border border-line-strong">
      {WINDOWS.map(({ value: option, label }) => {
        const params = new URLSearchParams()
        if (cluster) params.set('cluster', cluster)
        params.set('window', option)
        const current = option === value
        return (
          <Link
            key={option}
            href={`/overview?${params.toString()}`}
            aria-current={current ? 'true' : undefined}
            className={cn(
              'flex min-h-10 items-center px-3 text-sm not-first:border-l not-first:border-line-strong sm:min-h-8',
              current ? 'bg-surface-2 font-semibold text-text' : 'text-muted hover:bg-surface-2 hover:text-text',
            )}
          >
            {label}
          </Link>
        )
      })}
    </nav>
  )
}
