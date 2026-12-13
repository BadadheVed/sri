'use client'

import { useState } from 'react'
import { useRouter } from 'next/navigation'
import { AuthMessage } from '@/components/auth/AuthMessage'
import { failureMessage } from '@/components/auth/auth-errors'
import { Button, Chip, ThemeToggle } from '@/components/ui'
import { ApiError, auth } from '@/lib/api'
import { useShell } from './ShellProvider'

// Not a dropdown: the few things a person needs (who they are, theme, sign
// out) stay in view, so there is nothing to open and nothing to miss.
export function UserMenu() {
  const { me } = useShell()
  const router = useRouter()
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<string | null>(null)

  async function signOut() {
    if (pending) return
    setPending(true)
    setError(null)
    try {
      await auth.logout()
    } catch (failure) {
      // 401: the session had already ended, which is what signing out was for.
      if (!(failure instanceof ApiError && failure.status === 401)) {
        setPending(false)
        setError(`Could not sign out. ${failureMessage(failure)}`)
        return
      }
    }
    // pending stays true: the page is about to change, and a second request
    // would only fail with a 401.
    router.replace('/sign-in')
    // The layout holds the user and the cluster list, so it has to render again.
    router.refresh()
  }

  return (
    <div className="flex flex-col gap-3">
      <div className="min-w-0">
        <p className="font-medium [overflow-wrap:anywhere]">{me.name}</p>
        <p className="text-sm text-muted [overflow-wrap:anywhere]">{me.email}</p>
      </div>
      <div>
        <Chip>{me.role === 'admin' ? 'Admin' : 'Viewer'}</Chip>
      </div>
      <ThemeToggle className="self-start" />
      {error && <AuthMessage tone="error">{error}</AuthMessage>}
      <Button type="button" variant="secondary" size="sm" loading={pending} onClick={signOut}>
        Sign out
      </Button>
    </div>
  )
}
