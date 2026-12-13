import { render, screen } from '@testing-library/react'
import '@testing-library/jest-dom'
import IncidentDetailPage from '@/app/(app)/incidents/[id]/page'
import IncidentsPage from '@/app/(app)/incidents/page'
import OverviewPage from '@/app/(app)/overview/page'
import { ApiError } from '@/lib/api'
import { loadActiveCluster, loadOrRedirect } from '@/lib/incident-data'
import { inCluster, Shell, stagingCluster } from './shell-fixtures'

jest.mock('next/navigation', () => ({
  usePathname: () => '/overview',
  useRouter: () => ({ replace: jest.fn(), refresh: jest.fn(), push: jest.fn() }),
  useSearchParams: () => new URLSearchParams(),
}))
jest.mock('@/lib/incident-data', () => ({
  loadActiveCluster: jest.fn(),
  loadOrRedirect: jest.fn(),
  serverNow: () => Date.parse('2026-11-12T10:00:30Z'),
}))

const active = jest.mocked(loadActiveCluster)
const load = jest.mocked(loadOrRedirect)

async function show(element: Promise<React.ReactNode> | React.ReactNode) {
  render(<Shell>{await element}</Shell>)
}

const detail = {
  id: 'inc-1',
  namespace: 'demo',
  kind: 'Deployment',
  name: 'web',
  failure_mode: 'image_pull_backoff',
  state: 'resolved',
  first_seen: '2026-11-12T10:00:00Z',
  last_seen: '2026-11-12T10:03:10Z',
  action_type: '',
  requires_approval: null,
  outcome: '',
  actions: [],
  approvals: [],
  audit_events: [],
}

beforeEach(() => jest.resetAllMocks())

describe.each([
  ['Overview', () => OverviewPage({ searchParams: Promise.resolve({}) }), 'incident'],
  ['Incidents', () => IncidentsPage({ searchParams: Promise.resolve({}) }), 'incident'],
])('%s for a cluster without data', (title, page) => {
  test('shows the notice and never asks the backend for incidents', async () => {
    active.mockResolvedValue({ cluster: stagingCluster })
    await show(page())
    expect(screen.getByRole('heading', { level: 1, name: title })).toBeInTheDocument()
    expect(screen.getByText(/SAGE has no incident data for this cluster yet/)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Open staging-eu' })).toHaveAttribute('href', '/clusters/c2')
    expect(load).not.toHaveBeenCalled()
  })

  test('the in-cluster cluster flagged without data does not blame the agent', async () => {
    active.mockResolvedValue({ cluster: { ...inCluster, data_available: false } })
    await show(page())
    expect(screen.getByText('SAGE has no data for this cluster yet.')).toBeInTheDocument()
    expect(load).not.toHaveBeenCalled()
  })

  test('a failed cluster list shows the error with a reload link', async () => {
    active.mockResolvedValue({ error: new ApiError(502, 'unknown', 'Bad Gateway') })
    await show(page())
    expect(screen.getByRole('alert')).toHaveTextContent('SAGE could not reach its backend.')
    expect(load).not.toHaveBeenCalled()
  })
})

describe('incident detail', () => {
  const params = (id: string) => ({ params: Promise.resolve({ id }) })

  test('a failed load has an h1 and a reload link that keeps the active filters', async () => {
    load.mockResolvedValue({ error: new ApiError(500, 'internal', 'boom') })
    await show(
      IncidentDetailPage({
        ...params('inc 1'),
        searchParams: Promise.resolve({ cluster: 'home', state: 'denied', namespace: 'demo', limit: '100' }),
      }),
    )
    expect(screen.getByRole('heading', { level: 1, name: 'Incident' })).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Reload this page' })).toHaveAttribute(
      'href',
      '/incidents/inc%201?cluster=home&state=denied&namespace=demo&limit=100',
    )
  })

  test('a failed load without filters reloads the bare incident URL', async () => {
    load.mockResolvedValue({ error: new ApiError(502, 'unknown', 'Bad Gateway') })
    await show(IncidentDetailPage({ ...params('inc-1'), searchParams: Promise.resolve({}) }))
    expect(screen.getByRole('link', { name: 'Reload this page' })).toHaveAttribute('href', '/incidents/inc-1')
  })

  test('a loaded incident shows its header, facts and timeline', async () => {
    load.mockResolvedValue({ data: detail })
    await show(IncidentDetailPage({ ...params('inc-1'), searchParams: Promise.resolve({}) }))
    expect(screen.getByRole('heading', { level: 1 })).toHaveTextContent('demo/Deployment/web')
    expect(screen.getByText('First to last seen')).toBeInTheDocument()
    expect(screen.getByRole('heading', { level: 2, name: 'Timeline' })).toBeInTheDocument()
  })
})
