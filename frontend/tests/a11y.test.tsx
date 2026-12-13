import { render } from '@testing-library/react'
import { axe, toHaveNoViolations } from 'jest-axe'
import type { ReactNode } from 'react'
import '@testing-library/jest-dom'
import IncidentDetailPage from '@/app/(app)/incidents/[id]/page'
import OverviewPage from '@/app/(app)/overview/page'
import SignInPage from '@/app/(auth)/sign-in/page'
import SignUpPage from '@/app/(auth)/sign-up/page'
import AuthLayout from '@/app/(auth)/layout'
import Home from '@/app/page'
import { ClusterList } from '@/components/clusters/ClusterList'
import { ConnectWizard } from '@/components/clusters/ConnectWizard'
import { CredentialsForm } from '@/components/settings/CredentialsForm'
import { RemediationForm } from '@/components/settings/RemediationForm'
import { TrustLadder } from '@/components/settings/TrustLadder'
import { MobileNav } from '@/components/shell/MobileNav'
import { Sidebar } from '@/components/shell/Sidebar'
import { SkipLink } from '@/components/shell/SkipLink'
import { getMe, getProviders } from '@/lib/api-server'
import { loadActiveCluster, loadOrRedirect } from '@/lib/incident-data'
import type { CredentialsSettings, IncidentDetail, PermissionsSettings } from '@/lib/types'
import { inCluster, makeCluster, Shell } from './shell-fixtures'

expect.extend(toHaveNoViolations)

jest.mock('next/navigation', () => ({
  redirect: (to: string) => {
    throw new Error(`NEXT_REDIRECT ${to}`)
  },
  usePathname: () => '/overview',
  useRouter: () => ({ replace: jest.fn(), refresh: jest.fn(), push: jest.fn() }),
  useSearchParams: () => new URLSearchParams(),
}))
jest.mock('@/lib/api-server', () => ({ getMe: jest.fn(), getProviders: jest.fn() }))
jest.mock('@/lib/incident-data', () => ({
  loadActiveCluster: jest.fn(),
  loadOrRedirect: jest.fn(),
  serverNow: () => Date.parse('2026-11-12T10:00:30Z'),
}))

const me = jest.mocked(getMe)
const providersCall = jest.mocked(getProviders)
const active = jest.mocked(loadActiveCluster)
const load = jest.mocked(loadOrRedirect)

// jsdom cannot lay anything out or compute colours, so axe's colour-contrast
// rule is switched off here. tests/contrast.test.ts covers the token pairs.
const check = async (container: HTMLElement) =>
  axe(container, { rules: { 'color-contrast': { enabled: false } } })

const incident: IncidentDetail = {
  id: 'inc-1',
  namespace: 'demo',
  kind: 'Deployment',
  name: 'web',
  failure_mode: 'image_pull_backoff',
  state: 'resolved',
  first_seen: '2026-11-12T10:00:00Z',
  last_seen: '2026-11-12T10:03:10Z',
  action_type: 'rollback_deployment',
  requires_approval: false,
  outcome: 'Deployment rolled back and healthy',
  actions: [
    {
      id: 'a1',
      action_type: 'rollback_deployment',
      status: 'verified',
      approval_reason: 'Auto mode',
      outcome: 'ok',
      requires_approval: false,
      executed_at: '2026-11-12T10:00:20Z',
      verified_at: '2026-11-12T10:01:00Z',
      created_at: '2026-11-12T10:00:10Z',
    },
  ],
  approvals: [{ action_id: 'a1', decision: 'approved', decided_by: 'ada', decided_at: '2026-11-12T10:00:15Z' }],
  audit_events: [{ event_type: 'remediation_verified', detail: null, actor: null, created_at: '2026-11-12T10:01:00Z' }],
}

const permissions: PermissionsSettings = {
  actions: [
    { name: 'restart_pod', enabled: true, effective: 'auto' },
    { name: 'patch_resources', enabled: false, effective: 'disabled' },
  ],
  read_tools: [{ name: 'get_pod_logs', enabled: true }],
  safety_floor: ['delete_pvc'],
}

// The three newest actions and read tools, with the chips and notes they add.
const permissionsNewActions: PermissionsSettings = {
  actions: [
    { name: 'restart_pod', enabled: true, effective: 'auto' },
    { name: 'suspend_cronjob', enabled: true, effective: 'approval', approval_only: true },
    { name: 'set_image_pull_secret', enabled: true, effective: 'approval', approval_only: true },
    { name: 'cleanup_failed_pod', enabled: true, effective: 'auto' },
    { name: 'rollout_restart', enabled: false, effective: 'disabled' },
  ],
  read_tools: [
    { name: 'describe_cronjob', enabled: true },
    { name: 'list_pull_secret_candidates', enabled: false },
  ],
  safety_floor: ['delete_pvc'],
}

const none = { set: false, last4: '', source: 'none' as const }
const credentials = (storage_enabled: boolean): CredentialsSettings => ({
  storage_enabled,
  llm: { provider: 'anthropic', model: 'claude-sonnet-4-5', key: { set: true, last4: 'a1b2', source: 'stored' } },
  slack: { channel: '#sage', bot_token: { set: true, last4: '', source: 'stored' }, signing_secret: none },
  langfuse: { host: 'https://cloud.langfuse.com', public_key: 'pk', secret_key: { set: true, last4: '', source: 'env' } },
})

// What the real layout wraps around every signed-in page.
function Frame({ children }: { children: ReactNode }) {
  return (
    <Shell>
      <SkipLink />
      <Sidebar />
      <MobileNav />
      <main id="main" tabIndex={-1}>
        {children}
      </main>
    </Shell>
  )
}

const home = { ...inCluster, status: 'connected' as const, k8s_version: 'v1.31.0', node_count: 3, last_seen: '2026-11-12T10:00:18Z' }
const rows = [home, makeCluster({ id: 'c2', name: 'staging-eu', environment: 'staging', status: 'pending' })]

const screens: [string, () => Promise<ReactNode> | ReactNode][] = [
  ['landing', () => <Home />],
  ['sign-in', async () => <AuthLayout>{await SignInPage({ searchParams: Promise.resolve({}) })}</AuthLayout>],
  ['sign-up', async () => <AuthLayout>{await SignUpPage()}</AuthLayout>],
  [
    'overview, empty',
    async () => {
      active.mockResolvedValue({ cluster: inCluster })
      load.mockImplementation((async (path: string) =>
        path.startsWith('/overview')
          ? {
              data: {
                counts_by_state: { diagnosing: 0, awaiting_approval: 0, denied: 0, executing: 0, resolved: 0, unresolved: 0, no_action: 0 },
                open: 0,
                mttr_seconds_median: null,
                window: '7d',
              },
            }
          : { data: { items: [] } }) as typeof loadOrRedirect)
      return <Frame>{await OverviewPage({ searchParams: Promise.resolve({}) })}</Frame>
    },
  ],
  ['clusters, with rows', () => <Frame><ClusterList clusters={rows} isAdmin now={Date.parse('2026-11-12T10:00:30Z')} /></Frame>],
  ['clusters, empty', () => <Frame><ClusterList clusters={[]} isAdmin now={0} /></Frame>],
  ['connect wizard, step 1', () => <Frame><ConnectWizard isAdmin /></Frame>],
  [
    'incident detail',
    async () => {
      load.mockResolvedValue({ data: incident })
      return <Frame>{await IncidentDetailPage({ params: Promise.resolve({ id: 'inc-1' }), searchParams: Promise.resolve({}) })}</Frame>
    },
  ],
  ['settings, remediation', () => <Frame><RemediationForm initial={{ mode: 'manual', max_auto_remediations: 5, source: 'stored' }} enabledActions={['restart_pod']} /></Frame>],
  ['settings, permissions', () => <Frame><TrustLadder initial={permissions} mode="manual" /></Frame>],
  ['settings, permissions, new actions, auto mode', () => <Frame><TrustLadder initial={permissionsNewActions} mode="auto" /></Frame>],
  ['settings, permissions, new actions, manual mode', () => <Frame><TrustLadder initial={permissionsNewActions} mode="manual" /></Frame>],
  ['settings, permissions, read tools not enforced', () => <Frame><TrustLadder initial={{ ...permissions, read_tools_enforced: false }} mode="manual" /></Frame>],
  ['settings, credentials, storage on', () => <Frame><CredentialsForm initial={credentials(true)} /></Frame>],
  ['settings, credentials, storage off', () => <Frame><CredentialsForm initial={credentials(false)} /></Frame>],
]

beforeEach(() => {
  jest.resetAllMocks()
  me.mockResolvedValue(null)
  providersCall.mockResolvedValue({ password: true, github: true, google: false, signup_open: true, needs_setup: false })
})
afterEach(() => document.documentElement.removeAttribute('data-theme'))

describe.each(['light', 'dark'])('%s theme', (theme) => {
  test.each(screens)('%s has no axe violations', async (_name, build) => {
    document.documentElement.setAttribute('data-theme', theme)
    const view = await build()
    const { container } = render(<>{view}</>)
    expect(await check(container)).toHaveNoViolations()
  })
})

// Guards the guard: the harness must actually flag a broken page.
test('axe in this setup does flag an unlabeled input and a skipped heading level', async () => {
  const { container } = render(
    <main>
      <h1>Title</h1>
      <h3>Skipped</h3>
      <input type="text" />
    </main>,
  )
  const ids = (await check(container)).violations.map((v) => v.id)
  expect(ids).toEqual(expect.arrayContaining(['label', 'heading-order']))
})
