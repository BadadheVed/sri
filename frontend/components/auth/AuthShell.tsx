import type { ReactNode } from 'react'
import Link from 'next/link'
import { HealTimeline } from '@/components/landing/HealTimeline'
import { SkipLink } from '@/components/shell/SkipLink'
import { Logo, ThemeToggle } from '@/components/ui'

// The frame around /sign-in and /sign-up. A server component: the form is the
// only part that needs the browser. On wide screens the form sits left and the
// recorded heal sits right on a quiet panel; below 1024px they stack.
export function AuthShell({ children }: { children: ReactNode }) {
  return (
    <div className="lg:grid lg:min-h-dvh lg:grid-cols-2">
      <SkipLink />
      <div className="flex min-h-dvh flex-col px-4 py-5 sm:px-10 lg:px-16">
        <div className="flex items-center justify-between">
          <Link href="/" aria-label="SAGE home" className="rounded-ctl">
            <Logo />
          </Link>
          <ThemeToggle />
        </div>
        {/* Top-aligned, not centred: an error message or a longer form grows
            downward instead of pushing the heading up the page. */}
        <main id="main" tabIndex={-1} className="flex-1 py-10 focus:outline-none sm:py-14 lg:pt-28">
          <div className="w-full max-w-sm">{children}</div>
        </main>
      </div>

      <aside
        aria-label="A recorded heal"
        className="border-t border-line bg-surface px-4 py-12 sm:px-10 lg:flex lg:items-center lg:border-t-0 lg:border-l lg:px-16"
      >
        <div className="w-full max-w-xl">
          <HealTimeline compact />
          <p className="mt-6 text-muted">
            The recorded heal above ran with these exact controls: mode, permissions and a hard safety floor.
          </p>
        </div>
      </aside>
    </div>
  )
}
