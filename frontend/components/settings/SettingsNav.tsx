'use client'

import Link from 'next/link'
import { usePathname } from 'next/navigation'
import { useShell } from '@/components/shell/ShellProvider'
import { withCluster } from '@/lib/cluster-context'
import { cn } from '@/lib/cn'

const items = [
  { href: '/settings/remediation', label: 'Mode and limits' },
  { href: '/settings/permissions', label: 'Permissions' },
  { href: '/settings/credentials', label: 'API keys and integrations' },
]

// A tab strip that scrolls sideways on narrow screens and a vertical rail from
// 1024px. The same links serve both, so there is one list to keep right.
export function SettingsNav() {
  const pathname = usePathname()
  const { activeCluster } = useShell()
  const clusterId = activeCluster?.id ?? null

  return (
    <nav aria-label="Settings" className="-mx-4 sm:-mx-8 lg:mx-0 lg:w-56 lg:shrink-0">
      <ul className="flex gap-1 overflow-x-auto border-b border-line px-4 sm:px-8 lg:flex-col lg:overflow-visible lg:border-b-0 lg:px-0">
        {items.map(({ href, label }) => {
          const active = pathname === href
          return (
            <li key={href} className="shrink-0">
              <Link
                href={withCluster(href, clusterId)}
                aria-current={active ? 'page' : undefined}
                className={cn(
                  'flex min-h-10 items-center border-b-2 px-3 text-[15px] whitespace-nowrap transition-colors lg:border-b-0 lg:border-l-2',
                  active
                    ? 'border-accent font-semibold text-text lg:bg-surface-2'
                    : 'border-transparent font-medium text-muted hover:text-text lg:hover:bg-surface-2',
                )}
              >
                {label}
              </Link>
            </li>
          )
        })}
      </ul>
    </nav>
  )
}
