'use client'

import { useEffect, useId, useRef, useState, type FormEvent } from 'react'
import { useRouter } from 'next/navigation'
import { AuthMessage } from '@/components/auth/AuthMessage'
import { failureMessage } from '@/components/auth/auth-errors'
import { Button, Dialog, TextField } from '@/components/ui'
import { ApiError, clusters as clustersApi } from '@/lib/api'
import type { Cluster } from '@/lib/types'
import { TokenReveal } from './TokenReveal'

type Pending = 'rotate' | 'delete' | null

// Admin actions for an agent cluster. The cluster list belongs to the layout,
// so each success calls router.refresh() to make the switcher and the rest of
// the shell read the change.
export function ClusterActions({ cluster }: { cluster: Pick<Cluster, 'id' | 'name'> }) {
  const router = useRouter()
  const formId = useId()
  const [dialog, setDialog] = useState<Pending>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [typedName, setTypedName] = useState('')
  // The new token is held only while it is on screen.
  const [newToken, setNewToken] = useState<string | null>(null)
  // The token appears below the button that was clicked, so a screen reader
  // user would not know it is there: focus moves to its heading.
  const tokenHeading = useRef<HTMLHeadingElement>(null)
  const hasToken = newToken !== null
  useEffect(() => {
    if (hasToken) tokenHeading.current?.focus()
  }, [hasToken])

  function open(which: Exclude<Pending, null>) {
    setError(null)
    setTypedName('')
    setDialog(which)
  }

  function close() {
    if (!busy) setDialog(null)
  }

  async function rotate() {
    setBusy(true)
    setError(null)
    try {
      const result = await clustersApi.rotateToken(cluster.id)
      setNewToken(result.agent_token)
      setDialog(null)
      router.refresh()
    } catch (failure) {
      setError(failureMessage(failure))
    } finally {
      setBusy(false)
    }
  }

  async function remove(event: FormEvent) {
    event.preventDefault()
    // The button is disabled until the name matches; Enter in the field must obey the same rule.
    if (busy || typedName !== cluster.name) return
    setBusy(true)
    setError(null)
    try {
      await clustersApi.remove(cluster.id)
    } catch (failure) {
      // Already gone is the outcome the person asked for.
      if (!(failure instanceof ApiError && failure.status === 404)) {
        setError(failureMessage(failure))
        setBusy(false)
        return
      }
    }
    setBusy(false)
    router.replace('/clusters')
    router.refresh()
  }

  return (
    <div className="flex flex-col gap-6">
      {newToken !== null && (
        <section aria-labelledby={`${formId}-token`} className="max-w-2xl border-y border-line py-5">
          <h3 ref={tokenHeading} tabIndex={-1} id={`${formId}-token`} className="mb-1 text-lg focus:outline-none">
            New agent token
          </h3>
          <p className="mb-4 text-sm text-muted">The old token no longer works. Update the agent with this one.</p>
          <TokenReveal token={newToken} />
          <Button type="button" className="mt-4" onClick={() => setNewToken(null)}>
            I&apos;ve saved the token
          </Button>
        </section>
      )}

      <div className="flex flex-wrap gap-3">
        <Button type="button" onClick={() => open('rotate')}>
          Rotate token
        </Button>
        <Button type="button" variant="danger" onClick={() => open('delete')}>
          Delete cluster
        </Button>
      </div>

      <Dialog
        open={dialog === 'rotate'}
        onClose={close}
        title="Rotate the agent token?"
        description="The current token stops working at once. Any agent using it must be updated with the new token."
        actions={
          <>
            <Button type="button" variant="ghost" onClick={close} disabled={busy}>
              Cancel
            </Button>
            <Button type="button" variant="primary" onClick={rotate} loading={busy}>
              Rotate token
            </Button>
          </>
        }
      >
        {error && <AuthMessage tone="error">{error}</AuthMessage>}
      </Dialog>

      <Dialog
        open={dialog === 'delete'}
        onClose={close}
        title={`Delete ${cluster.name}?`}
        description="SAGE forgets this cluster and its token. This cannot be undone."
        actions={
          <>
            <Button type="button" variant="ghost" onClick={close} disabled={busy}>
              Cancel
            </Button>
            <Button type="submit" form={formId} variant="danger" loading={busy} disabled={typedName !== cluster.name}>
              Delete cluster
            </Button>
          </>
        }
      >
        <form id={formId} onSubmit={remove} className="flex flex-col gap-3">
          {error && <AuthMessage tone="error">{error}</AuthMessage>}
          <TextField
            label={`Type ${cluster.name} to confirm`}
            value={typedName}
            onChange={(event) => setTypedName(event.target.value)}
            autoComplete="off"
            spellCheck={false}
          />
        </form>
      </Dialog>
    </div>
  )
}
