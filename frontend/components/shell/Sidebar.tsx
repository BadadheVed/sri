'use client'

import Link from 'next/link'
import { usePathname } from 'next/navigation'
import { Activity, Boxes, LayoutDashboard, MessageSquare, Network, Settings, type LucideIcon } from 'lucide-react'
import { Logo } from '@/components/ui'
import { withCluster } from '@/lib/cluster-context'
import { cn } from '@/lib/cn'
import { ClusterSwitcher } from './ClusterSwitcher'
import { useShell } from './ShellProvider'
import { UserMenu } from './UserMenu'

type NavItem = {
  href: string
  label: string
  Icon: LucideIcon
}

const items: NavItem[] = [
  { href: '/overview', label: 'Overview', Icon: LayoutDashboard },
  { href: '/incidents', label: 'Incidents', Icon: Activity },
  { href: '/topology', label: 'Topology', Icon: Network },
  { href: '/chat', label: 'Ask SAGE', Icon: MessageSquare },
  { href: '/clusters', label: 'Clusters', Icon: Boxes },
  { href: '/settings', label: 'Settings', Icon: Settings },
]

// Whole segments, so /settings/permissions activates Settings and
// /incidents-archive does not activate Incidents.
function isActive(pathname: string, href: string): boolean {
  return pathname === href || pathname.startsWith(`${href}/`)
}

// The six screens. The rail and the mobile panel both render it.
export function NavLinks({ onNavigate }: { onNavigate?: () => void }) {
  const pathname = usePathname()
  const { activeCluster } = useShell()
  const clusterId = activeCluster?.id ?? null

  return (
    <nav aria-label="Main">
      <ul className="flex flex-col gap-1">
        {items.map(({ href, label, Icon }) => {
          const active = isActive(pathname, href)
          return (
            <li key={href}>
              <Link
                // Every link carries the active cluster, Clusters and Settings too, so a
                // visit to either does not reset the choice to the in-cluster cluster.
                href={withCluster(href, clusterId)}
                aria-current={active ? 'page' : undefined}
                onClick={onNavigate}
                // Weight and a left rule mark the current screen, so it does
                // not depend on telling two colours apart.
                className={cn(
                  'flex min-h-10 items-center gap-3 rounded-r-ctl border-l-2 px-3 text-[15px] transition-colors',
                  active
                    ? 'border-accent bg-surface-2 font-semibold text-text'
                    : 'border-transparent font-medium text-muted hover:bg-surface-2 hover:text-text',
                )}
              >
                <Icon aria-hidden="true" className={cn('size-4 shrink-0', active && 'text-accent')} />
                {label}
              </Link>
            </li>
          )
        })}
      </ul>
    </nav>
  )
}

// The fixed 232px rail from 1024px up; below that the mobile bar takes over.
export function Sidebar() {
  const { activeCluster } = useShell()

  return (
    <aside
      aria-label="Sidebar"
      className="fixed inset-y-0 left-0 z-20 hidden w-[232px] flex-col gap-6 overflow-y-auto border-r border-line bg-surface px-4 py-5 lg:flex"
    >
      <Link
        href={withCluster('/overview', activeCluster?.id ?? null)}
        className="inline-flex min-h-10 items-center self-start rounded-ctl"
      >
        <Logo />
      </Link>
      <ClusterSwitcher />
      <NavLinks />
      <div className="mt-auto border-t border-line pt-4">
        <UserMenu />
      </div>
    </aside>
  )
}
