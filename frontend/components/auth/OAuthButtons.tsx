'use client'

import { useId, type ComponentType } from 'react'
import { GitBranch } from 'lucide-react'
import { Button } from '@/components/ui'
import { navigateTo } from '@/lib/navigate'
import { safeNext } from '@/lib/safe-next'
import type { Providers } from '@/lib/types'

type Provider = 'github' | 'google'

// Marks drawn here, not the companies' logos: a branch for GitHub, a plain
// "G" stroke for Google.
function GoogleMark() {
  return (
    <svg aria-hidden="true" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" className="size-4">
      <path d="M20 12a8 8 0 1 1-2.35-5.65" />
      <path d="M12 12h8" />
    </svg>
  )
}

function GitHubMark() {
  return <GitBranch aria-hidden="true" className="size-4" />
}

const OPTIONS: { provider: Provider; label: string; Mark: ComponentType }[] = [
  { provider: 'github', label: 'Continue with GitHub', Mark: GitHubMark },
  { provider: 'google', label: 'Continue with Google', Mark: GoogleMark },
]

type OAuthButtonsProps = {
  /** null when the server could not be asked: nothing is known to be enabled. */
  providers: Providers | null
  next?: string
}

export function OAuthButtons({ providers, next }: OAuthButtonsProps) {
  const base = useId()
  const target = safeNext(next)

  function start(provider: Provider) {
    const query = target ? `?next=${encodeURIComponent(target)}` : ''
    navigateTo(`/api/auth/oauth/${provider}/start${query}`)
  }

  const missing = providers === null ? 'Unavailable until the backend is reachable' : 'Not configured on this server'

  return (
    <div className="flex flex-col gap-4">
      {OPTIONS.map(({ provider, label, Mark }) => {
        const enabled = providers?.[provider] === true
        const hintId = `${base}-${provider}`
        return (
          <div key={provider} className="flex flex-col gap-1.5">
            {/* aria-disabled, not disabled: the button stays in the tab order,
                so a keyboard or screen-reader user can still find out why. */}
            <Button
              type="button"
              variant="secondary"
              aria-disabled={enabled ? undefined : true}
              aria-describedby={enabled ? undefined : hintId}
              onClick={() => enabled && start(provider)}
              className="w-full aria-disabled:pointer-events-none aria-disabled:opacity-50"
            >
              <Mark />
              {label}
            </Button>
            {!enabled && (
              <p id={hintId} className="text-sm text-muted">
                {missing}
              </p>
            )}
          </div>
        )
      })}
    </div>
  )
}
