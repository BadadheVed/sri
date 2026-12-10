'use client'

import { Button } from '@/components/ui'

type ErrorViewProps = {
  /** Re-fetch and re-render what failed. */
  onRetry: () => void
  /** Next's hash of the error: it matches the line in the server log, and says nothing itself. */
  digest?: string
}

// The words and the one action for every error page. It never prints the
// error: a message or stack from the server can name hosts, queries or paths.
export function ErrorView({ onRetry, digest }: ErrorViewProps) {
  return (
    <div className="flex max-w-xl flex-col items-start gap-4">
      <h1 className="font-display text-3xl font-semibold tracking-[-0.02em]">Something went wrong</h1>
      <p className="text-muted">
        SAGE could not show this page. Try again. If it keeps happening, check the backend log.
      </p>
      <Button type="button" variant="primary" onClick={onRetry}>
        Try again
      </Button>
      {digest && (
        <p className="text-sm text-muted">
          Error reference: <code className="text-meta">{digest}</code>
        </p>
      )}
    </div>
  )
}
