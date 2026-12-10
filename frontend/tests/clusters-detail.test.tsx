import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom'
import { ClusterActions } from '@/components/clusters/ClusterActions'
import { ClusterDetail } from '@/components/clusters/ClusterDetail'
import { ApiError, clusters as clustersApi } from '@/lib/api'
import type { Cluster } from '@/lib/types'
import { inCluster, makeCluster } from './shell-fixtures'

const mockRouter = { replace: jest.fn(), refresh: jest.fn(), push: jest.fn() }
jest.mock('next/navigation', () => ({
  useRouter: () => mockRouter,
}))

jest.mock('@/lib/api', () => {
  const actual = jest.requireActual('@/lib/api')
  return { ...actual, clusters: { list: jest.fn(), get: jest.fn(), create: jest.fn(), rotateToken: jest.fn(), remove: jest.fn() } }
})
const api = jest.mocked(clustersApi)

const now = Date.parse('2026-11-12T10:00:30Z')
const home: Cluster = {
  ...inCluster,
  status: 'connected',
  k8s_version: 'v1.31.0',
  node_count: 3,
  last_seen: '2026-11-12T10:00:18Z',
  created_at: '2026-11-01T08:30:00Z',
}
const remote: Cluster = makeCluster({
  id: 'c2',
  name: 'staging-eu',
  environment: 'staging',
  status: 'pending',
  created_at: '2026-11-10T12:00:00Z',
})

const WARNING = 'Shown once. SAGE stores only a hash. If you lose it, rotate the token from the cluster page.'
const NO_DATA =
  'SAGE has no incident or topology data for this cluster yet. Remote clusters need the cluster agent, which is not built yet.'

beforeEach(() => {
  jest.resetAllMocks()
  window.localStorage.clear()
})

function fact(term: string): HTMLElement {
  return screen.getByText(term, { selector: 'dt' }).closest('div') as HTMLElement
}

describe('ClusterDetail', () => {
  test('the header names the cluster, its status and its environment', () => {
    render(<ClusterDetail cluster={remote} isAdmin now={now} />)
    expect(screen.getByRole('heading', { level: 1, name: 'staging-eu' })).toBeInTheDocument()
    expect(screen.getByText('Waiting for agent')).toHaveAttribute('data-tone', 'neutral')
    expect(screen.getByText('Staging')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Back to clusters' })).toHaveAttribute('href', '/clusters')
  })

  test('lists mode, version, nodes, last seen and created', () => {
    render(<ClusterDetail cluster={home} isAdmin now={now} />)
    expect(fact('Mode')).toHaveTextContent('In-cluster')
    expect(fact('Kubernetes version')).toHaveTextContent('v1.31.0')
    expect(fact('Nodes')).toHaveTextContent('3')
    expect(fact('Last seen')).toHaveTextContent('12 s ago')
    expect(within(fact('Last seen')).getByText('12 s ago')).toHaveAttribute('title', '2026-11-12 10:00:18 UTC')
    expect(fact('Created')).toHaveTextContent('2026-11-01 08:30:00 UTC')
  })

  test('shows dashes for a cluster that has not reported yet', () => {
    render(<ClusterDetail cluster={remote} isAdmin now={now} />)
    expect(fact('Mode')).toHaveTextContent('Agent')
    expect(fact('Kubernetes version')).toHaveTextContent('—')
    expect(fact('Nodes')).toHaveTextContent('—')
    expect(fact('Last seen')).toHaveTextContent('—')
  })

  test('the in-cluster cluster without data does not blame a missing agent', () => {
    render(<ClusterDetail cluster={{ ...home, data_available: false }} isAdmin now={now} />)
    expect(screen.getByText('SAGE has no data for this cluster yet.')).toBeInTheDocument()
    expect(document.body).not.toHaveTextContent(/cluster agent/)
  })

  test('a degraded cluster that never reported shows a dash for nodes, not 0', () => {
    render(<ClusterDetail cluster={{ ...remote, status: 'degraded', node_count: 0, k8s_version: '' }} isAdmin now={now} />)
    expect(fact('Nodes')).toHaveTextContent('—')
  })

  test('a cluster without data says so plainly and shows no fake data links', () => {
    render(<ClusterDetail cluster={remote} isAdmin now={now} />)
    expect(screen.getByText(NO_DATA)).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'View topology' })).not.toBeInTheDocument()
    expect(screen.queryByRole('link', { name: 'View incidents' })).not.toBeInTheDocument()
  })

  test('the in-cluster cluster links to its topology and incidents with its id', () => {
    render(<ClusterDetail cluster={home} isAdmin now={now} />)
    expect(screen.queryByText(NO_DATA)).not.toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'View topology' })).toHaveAttribute('href', '/topology?cluster=home')
    expect(screen.getByRole('link', { name: 'View incidents' })).toHaveAttribute('href', '/incidents?cluster=home')
  })

  test('the in-cluster cluster has no destructive actions, only the reason', () => {
    render(<ClusterDetail cluster={home} isAdmin now={now} />)
    expect(screen.queryByRole('button', { name: 'Rotate token' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Delete cluster' })).not.toBeInTheDocument()
    expect(screen.getByText("This is the cluster SAGE runs in. It can't be removed.")).toBeInTheDocument()
  })

  test('an admin gets both actions for an agent cluster', () => {
    render(<ClusterDetail cluster={remote} isAdmin now={now} />)
    expect(screen.getByRole('button', { name: 'Rotate token' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Delete cluster' })).toBeInTheDocument()
  })

  test('a viewer sees no actions', () => {
    render(<ClusterDetail cluster={remote} isAdmin={false} now={now} />)
    expect(screen.queryByRole('button')).not.toBeInTheDocument()
    expect(screen.getByText(NO_DATA)).toBeInTheDocument()
  })
})

describe('ClusterActions', () => {
  test('rotating asks first, and cancelling calls nothing', async () => {
    const events = userEvent.setup()
    render(<ClusterActions cluster={remote} />)
    await events.click(screen.getByRole('button', { name: 'Rotate token' }))
    const dialog = screen.getByRole('dialog', { name: 'Rotate the agent token?' })
    expect(dialog).toHaveTextContent('stops working')
    await events.click(within(dialog).getByRole('button', { name: 'Cancel' }))
    expect(api.rotateToken).not.toHaveBeenCalled()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  test('confirming reveals the new token once, with the warning, and refreshes', async () => {
    const events = userEvent.setup()
    api.rotateToken.mockResolvedValue({ agent_token: 'new_tok_999' })
    render(<ClusterActions cluster={remote} />)
    await events.click(screen.getByRole('button', { name: 'Rotate token' }))
    await events.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Rotate token' }))
    expect(api.rotateToken).toHaveBeenCalledWith('c2')
    expect(await screen.findByText('new_tok_999')).toBeInTheDocument()
    expect(screen.getByText(WARNING)).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(mockRouter.refresh).toHaveBeenCalledTimes(1)
    expect(window.localStorage.length).toBe(0)
  })

  test('moves focus to the new-token heading after a rotation', async () => {
    const events = userEvent.setup()
    api.rotateToken.mockResolvedValue({ agent_token: 'new_tok_999' })
    render(<ClusterActions cluster={remote} />)
    await events.click(screen.getByRole('button', { name: 'Rotate token' }))
    await events.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Rotate token' }))
    const heading = await screen.findByRole('heading', { name: 'New agent token' })
    await waitFor(() => expect(heading).toHaveFocus())
  })

  test('dismissing the revealed token removes it from the page', async () => {
    const events = userEvent.setup()
    api.rotateToken.mockResolvedValue({ agent_token: 'new_tok_999' })
    render(<ClusterActions cluster={remote} />)
    await events.click(screen.getByRole('button', { name: 'Rotate token' }))
    await events.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Rotate token' }))
    await screen.findByText('new_tok_999')
    await events.click(screen.getByRole('button', { name: "I've saved the token" }))
    expect(screen.queryByText('new_tok_999')).not.toBeInTheDocument()
    expect(document.body).not.toHaveTextContent('new_tok_999')
  })

  test('a failed rotation says so inside the dialog and keeps it open', async () => {
    const events = userEvent.setup()
    api.rotateToken.mockRejectedValue(new ApiError(500, 'internal', 'boom'))
    render(<ClusterActions cluster={remote} />)
    await events.click(screen.getByRole('button', { name: 'Rotate token' }))
    await events.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Rotate token' }))
    expect(await within(screen.getByRole('dialog')).findByRole('alert')).toHaveTextContent('SAGE hit an error on the server')
    expect(mockRouter.refresh).not.toHaveBeenCalled()
  })

  describe('delete', () => {
    async function openDelete() {
      const events = userEvent.setup()
      render(<ClusterActions cluster={remote} />)
      await events.click(screen.getByRole('button', { name: 'Delete cluster' }))
      const dialog = screen.getByRole('dialog', { name: 'Delete staging-eu?' })
      return { events, dialog, confirm: within(dialog).getByRole('button', { name: 'Delete cluster' }) }
    }

    test('the confirm button stays disabled until the exact name is typed', async () => {
      const { events, dialog, confirm } = await openDelete()
      expect(confirm).toBeDisabled()
      const field = within(dialog).getByRole('textbox', { name: 'Type staging-eu to confirm' })
      await events.type(field, 'staging-e')
      expect(confirm).toBeDisabled()
      await events.type(field, 'u')
      expect(confirm).toBeEnabled()
      await events.type(field, 'x')
      expect(confirm).toBeDisabled()
    })

    test('a different case or extra space does not count', async () => {
      const { events, dialog, confirm } = await openDelete()
      const field = within(dialog).getByRole('textbox')
      await events.type(field, 'STAGING-EU')
      expect(confirm).toBeDisabled()
      await events.clear(field)
      await events.type(field, 'staging-eu ')
      expect(confirm).toBeDisabled()
    })

    test('deleting calls the API, goes back to the list and refreshes the shell', async () => {
      api.remove.mockResolvedValue(undefined)
      const { events, dialog, confirm } = await openDelete()
      await events.type(within(dialog).getByRole('textbox'), 'staging-eu')
      await events.click(confirm)
      await waitFor(() => expect(mockRouter.replace).toHaveBeenCalledWith('/clusters'))
      expect(api.remove).toHaveBeenCalledWith('c2')
      expect(mockRouter.refresh).toHaveBeenCalledTimes(1)
    })

    test('pressing Enter in the field deletes once the name matches', async () => {
      api.remove.mockResolvedValue(undefined)
      const { events, dialog } = await openDelete()
      await events.type(within(dialog).getByRole('textbox'), 'staging-eu{Enter}')
      await waitFor(() => expect(api.remove).toHaveBeenCalledTimes(1))
    })

    test('Enter with a wrong name does nothing', async () => {
      const { events, dialog } = await openDelete()
      await events.type(within(dialog).getByRole('textbox'), 'nope{Enter}')
      expect(api.remove).not.toHaveBeenCalled()
    })

    test('a failed delete stays on the page with the reason', async () => {
      api.remove.mockRejectedValue(new ApiError(502, 'unknown', 'Bad Gateway'))
      const { events, dialog, confirm } = await openDelete()
      await events.type(within(dialog).getByRole('textbox'), 'staging-eu')
      await events.click(confirm)
      expect(await within(dialog).findByRole('alert')).toHaveTextContent('SAGE could not reach its backend')
      expect(mockRouter.replace).not.toHaveBeenCalled()
      expect(mockRouter.refresh).not.toHaveBeenCalled()
    })

    test('a cluster that is already gone leaves for the list too', async () => {
      api.remove.mockRejectedValue(new ApiError(404, 'not_found', 'There is no such cluster.'))
      const { events, dialog, confirm } = await openDelete()
      await events.type(within(dialog).getByRole('textbox'), 'staging-eu')
      await events.click(confirm)
      await waitFor(() => expect(mockRouter.replace).toHaveBeenCalledWith('/clusters'))
    })

    test('cancelling clears what was typed', async () => {
      const { events, dialog } = await openDelete()
      await events.type(within(dialog).getByRole('textbox'), 'staging')
      await events.click(within(dialog).getByRole('button', { name: 'Cancel' }))
      await events.click(screen.getByRole('button', { name: 'Delete cluster' }))
      expect(within(screen.getByRole('dialog')).getByRole('textbox')).toHaveValue('')
    })
  })
})
