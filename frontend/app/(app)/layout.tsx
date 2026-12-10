import type { ReactNode } from 'react'
import { redirect } from 'next/navigation'
import { AuthMessage } from '@/components/auth/AuthMessage'
import { MobileNav } from '@/components/shell/MobileNav'
import { ShellProvider } from '@/components/shell/ShellProvider'
import { Sidebar } from '@/components/shell/Sidebar'
import { SkipLink } from '@/components/shell/SkipLink'
import { Logo } from '@/components/ui'
import { ApiError } from '@/lib/api'
import { getMe, serverRequest } from '@/lib/api-server'
import type { Cluster, User } from '@/lib/types'

const UNREACHABLE = 'SAGE could not reach its backend. Check that it is running, then reload this page.'
const SERVER_FAILED = 'SAGE hit an error on the server. Reload this page, and check the backend log if it keeps happening.'
const CLUSTERS_FAILED =
  'SAGE could not load the cluster list. Reload this page, and check the backend log if it keeps happening.'

// A gateway error means the Go backend is down (the proxy answers 502).
function isUnreachable(error: ApiError): boolean {
  return error.status === 502 || error.status === 503 || error.status === 504
}

// Only ApiError is a backend problem the person can act on. Anything else,
// including the signal Next throws out of headers() to mark a route dynamic,
// must keep propagating, so it is rethrown instead of swallowed.
function backendFailure(error: unknown): ApiError {
  if (error instanceof ApiError) return error
  throw error
}

function BackendDown({ error }: { error: ApiError }) {
  return (
    <main id="main" className="mx-auto flex min-h-dvh max-w-md flex-col justify-center gap-6 px-4 py-10">
      <Logo />
      <AuthMessage tone="notice">{isUnreachable(error) ? UNREACHABLE : SERVER_FAILED}</AuthMessage>
    </main>
  )
}

// Everything behind sign-in: the rail, the mobile bar and the content area. The
// proxy only checks that a cookie exists, so this is where a session that has
// expired is caught. It runs on a full load and on router.refresh(), not on
// every client navigation, so a page that gets a 401 later has to handle it.
export default async function AppLayout({ children }: { children: ReactNode }) {
  let me: User | null
  try {
    me = await getMe()
  } catch (error) {
    // Without a user there is no shell to draw; say why instead of showing Next's error page.
    return <BackendDown error={backendFailure(error)} />
  }
  // redirect() works by throwing, so it stays out of any try block.
  if (!me) redirect('/sign-in')

  let clusters: Cluster[] = []
  let clustersError: ApiError | null = null
  try {
    // A Go nil slice arrives as null.
    clusters = (await serverRequest<Cluster[] | null>('/clusters')) ?? []
  } catch (error) {
    // The shell still renders: the person can reach Settings or sign out even
    // when this one call fails.
    clustersError = backendFailure(error)
  }

  return (
    <ShellProvider me={me} clusters={clusters} clustersUnavailable={clustersError !== null}>
      <SkipLink />
      <Sidebar />
      <MobileNav />
      <div className="lg:pl-[232px]">
        {/* tabIndex -1 lets the skip link move focus here; it is not a tab stop.
            A page that needs the full width (the topology graph) renders an
            element with data-wide-page, which lifts the width cap and makes
            this a viewport-high column that page fills. */}
        <main
          id="main"
          tabIndex={-1}
          className="max-w-[1120px] px-4 py-6 focus:outline-none has-[[data-wide-page]]:max-w-none has-[[data-wide-page]]:lg:flex has-[[data-wide-page]]:lg:h-dvh has-[[data-wide-page]]:lg:flex-col sm:px-8 sm:py-8"
        >
          {clustersError && (
            <AuthMessage tone="notice" className="mb-6 max-w-2xl">
              {isUnreachable(clustersError) ? UNREACHABLE : CLUSTERS_FAILED}
            </AuthMessage>
          )}
          {children}
        </main>
      </div>
    </ShellProvider>
  )
}
