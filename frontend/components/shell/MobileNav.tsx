'use client'

import { useId, useRef, useState, type KeyboardEvent } from 'react'
import Link from 'next/link'
import { usePathname, useSearchParams } from 'next/navigation'
import { Menu, X } from 'lucide-react'
import { Button, Logo } from '@/components/ui'
import { withCluster } from '@/lib/cluster-context'
import { ClusterSwitcher } from './ClusterSwitcher'
import { useShell } from './ShellProvider'
import { NavLinks } from './Sidebar'
import { UserMenu } from './UserMenu'

// Below 1024px: a top bar (logo, active cluster, Menu) and a disclosure panel
// under it with what the rail holds. It is a disclosure, not a dialog: the
// page behind it stays reachable, and there is no focus trap to get stuck in.
export function MobileNav() {
  const { activeCluster, clustersUnavailable } = useShell()
  const pathname = usePathname()
  const query = useSearchParams().toString()
  const panelId = useId()
  const toggleRef = useRef<HTMLButtonElement>(null)

  // The panel remembers where it was opened and closes by itself once the
  // location differs (a link, a cluster change, the back button), with no
  // effect to keep in sync. The reset also stops it reopening when the
  // person comes back to that same location later.
  const location = `${pathname}?${query}`
  const [openAt, setOpenAt] = useState<string | null>(null)
  if (openAt !== null && openAt !== location) setOpenAt(null)
  const open = openAt === location

  function onKeyDown(event: KeyboardEvent) {
    if (event.key === 'Escape' && open) {
      setOpenAt(null)
      toggleRef.current?.focus()
    }
  }

  const clusterName = activeCluster?.name ?? (clustersUnavailable ? 'Clusters unavailable' : 'No clusters yet')

  return (
    <div className="sticky top-0 z-30 border-b border-line bg-surface lg:hidden" onKeyDown={onKeyDown}>
      <div className="flex min-h-14 items-center gap-3 px-4">
        <Link href={withCluster('/overview', activeCluster?.id ?? null)} className="inline-flex min-h-10 shrink-0 items-center rounded-ctl">
          <Logo />
        </Link>
        {/* A span, not a p: the base style caps a paragraph at 68ch, which would stop it from pushing Menu to the edge. */}
        <span className="min-w-0 flex-1 truncate text-sm text-muted">{clusterName}</span>
        <Button
          ref={toggleRef}
          type="button"
          variant="secondary"
          size="sm"
          aria-expanded={open}
          aria-controls={panelId}
          onClick={() => setOpenAt(open ? null : location)}
        >
          {open ? <X aria-hidden="true" className="size-4" /> : <Menu aria-hidden="true" className="size-4" />}
          Menu
        </Button>
      </div>

      {open && (
        <div
          id={panelId}
          className="flex max-h-[calc(100dvh-3.5rem)] flex-col gap-6 overflow-y-auto border-t border-line px-4 py-5"
        >
          <ClusterSwitcher />
          <NavLinks onNavigate={() => setOpenAt(null)} />
          <div className="border-t border-line pt-4">
            <UserMenu />
          </div>
        </div>
      )}
    </div>
  )
}
