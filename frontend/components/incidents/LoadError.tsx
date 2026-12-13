import { AuthMessage } from '@/components/auth/AuthMessage'

// A gateway error means the Go backend is down (the proxy answers 502).
function unreachable(status: number): boolean {
  return status === 502 || status === 503 || status === 504
}

// A plain anchor on purpose: a client-side link to the same URL would not
// fetch again, and a reload is what the person needs.
export function LoadError({ status, reloadHref }: { status: number; reloadHref: string }) {
  return (
    <AuthMessage tone="error" className="max-w-2xl">
      {unreachable(status)
        ? 'SAGE could not reach its backend. Check that it is running, then reload this page. '
        : 'SAGE could not load this data. Reload this page, and check the backend log if it keeps happening. '}
      <a href={reloadHref} className="font-medium underline underline-offset-4">
        Reload this page
      </a>
    </AuthMessage>
  )
}
