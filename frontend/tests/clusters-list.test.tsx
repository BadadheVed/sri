import { render, screen, within } from '@testing-library/react'
import '@testing-library/jest-dom'
import { ClusterList } from '@/components/clusters/ClusterList'
import { ClusterTable } from '@/components/clusters/ClusterTable'
import { StatusChip } from '@/components/clusters/StatusChip'
import { inCluster, makeCluster, stagingCluster } from './shell-fixtures'

const now = Date.parse('2026-11-12T10:00:30Z')

const home = { ...inCluster, k8s_version: 'v1.31.0', node_count: 3, last_seen: '2026-11-12T10:00:18Z' }
const waiting = { ...stagingCluster, status: 'pending' as const }

function row(name: string): HTMLElement {
  return screen.getByRole('link', { name }).closest('tr') as HTMLElement
}

describe('StatusChip', () => {
  test('says the status in words with its tone', () => {
    render(<StatusChip cluster={{ status: 'degraded', mode: 'agent' }} />)
    expect(screen.getByText('Degraded')).toHaveAttribute('data-tone', 'warn')
  })

  test('a pending agent cluster is waiting for the agent, a pending in-cluster one is starting', () => {
    const { rerender } = render(<StatusChip cluster={{ status: 'pending', mode: 'agent' }} />)
    expect(screen.getByText('Waiting for agent')).toHaveAttribute('data-tone', 'neutral')
    rerender(<StatusChip cluster={{ status: 'pending', mode: 'in_cluster' }} />)
    expect(screen.getByText('Starting')).toBeInTheDocument()
  })
})

describe('ClusterTable', () => {
  test('is a labelled table with the six columns', () => {
    render(<ClusterTable clusters={[home]} now={now} />)
    const table = screen.getByRole('table')
    expect(screen.getByRole('region', { name: 'Clusters' })).toContainElement(table)
    expect(within(table).getAllByRole('columnheader').map((th) => th.textContent)).toEqual([
      'Name',
      'Environment',
      'Status',
      'Kubernetes version',
      'Nodes',
      'Last seen',
    ])
  })

  test('shows name as a link to the detail page, environment in words, status, version and nodes', () => {
    render(<ClusterTable clusters={[home, waiting]} now={now} />)
    expect(screen.getByRole('link', { name: 'sage-kind' })).toHaveAttribute('href', '/clusters/home')
    const first = row('sage-kind')
    expect(first).toHaveTextContent('Development')
    expect(within(first).getByText('Connected')).toHaveAttribute('data-tone', 'good')
    expect(within(first).getByText('v1.31.0')).toHaveClass('font-mono')
    expect(first).toHaveTextContent('3')
    expect(row('staging-eu')).toHaveTextContent('Staging')
    expect(within(row('staging-eu')).getByText('Waiting for agent')).toBeInTheDocument()
  })

  test('only the in-cluster cluster carries the In-cluster word chip', () => {
    render(<ClusterTable clusters={[home, waiting]} now={now} />)
    expect(within(row('sage-kind')).getByText('In-cluster')).toBeInTheDocument()
    expect(within(row('staging-eu')).queryByText('In-cluster')).not.toBeInTheDocument()
  })

  test('shows a relative last seen with the absolute time in title and dateTime', () => {
    render(<ClusterTable clusters={[home]} now={now} />)
    const time = within(row('sage-kind')).getByText('12 s ago')
    expect(time.tagName).toBe('TIME')
    expect(time).toHaveAttribute('datetime', '2026-11-12T10:00:18Z')
    expect(time).toHaveAttribute('title', '2026-11-12 10:00:18 UTC')
  })

  test('em dashes for a cluster that has not reported: no version, no node count, never seen', () => {
    render(<ClusterTable clusters={[waiting]} now={now} />)
    const cells = within(row('staging-eu')).getAllByRole('cell')
    expect(cells.map((cell) => cell.textContent)).toEqual(['staging-eu', 'Staging', 'Waiting for agent', '—', '—', '—'])
    expect(document.querySelector('time')).toBeNull()
  })

  test('a node count of zero is a number, not a dash', () => {
    render(<ClusterTable clusters={[{ ...waiting, node_count: 0 }]} now={now} />)
    expect(within(row('staging-eu')).getAllByRole('cell')[4]).toHaveTextContent('0')
  })

  test.each(['degraded', 'disconnected'] as const)('a %s cluster that never reported shows a dash, not 0 nodes', (status) => {
    render(<ClusterTable clusters={[{ ...waiting, status, node_count: 0, k8s_version: '' }]} now={now} />)
    expect(within(row('staging-eu')).getAllByRole('cell')[4]).toHaveTextContent('—')
  })

  test('encodes the id in the link', () => {
    render(<ClusterTable clusters={[makeCluster({ id: 'a b/c', name: 'odd' })]} now={now} />)
    expect(screen.getByRole('link', { name: 'odd' })).toHaveAttribute('href', '/clusters/a%20b%2Fc')
  })
})

describe('ClusterList', () => {
  test('opens with the title and description', () => {
    render(<ClusterList clusters={[home]} isAdmin now={now} />)
    expect(screen.getByRole('heading', { level: 1, name: 'Clusters' })).toBeInTheDocument()
    expect(screen.getByText('Where SAGE watches and heals.')).toBeInTheDocument()
  })

  test('admins get the Connect a cluster action, viewers do not', () => {
    const { rerender } = render(<ClusterList clusters={[home]} isAdmin now={now} />)
    expect(screen.getByRole('link', { name: 'Connect a cluster' })).toHaveAttribute('href', '/clusters/new')
    rerender(<ClusterList clusters={[home]} isAdmin={false} now={now} />)
    expect(screen.queryByRole('link', { name: 'Connect a cluster' })).not.toBeInTheDocument()
  })

  test('with no clusters an admin is told so and offered the action once', () => {
    render(<ClusterList clusters={[]} isAdmin now={now} />)
    expect(screen.getByText('No clusters connected yet.')).toBeInTheDocument()
    expect(screen.queryByRole('table')).not.toBeInTheDocument()
    expect(screen.getAllByRole('link', { name: 'Connect a cluster' })).toHaveLength(1)
  })

  test('with no clusters a viewer gets plain text and no action', () => {
    render(<ClusterList clusters={[]} isAdmin={false} now={now} />)
    expect(screen.getByText(/No clusters connected yet\./)).toBeInTheDocument()
    expect(screen.getByText(/Ask an admin to connect one/)).toBeInTheDocument()
    expect(screen.queryByRole('link')).not.toBeInTheDocument()
  })

  test('a failed load is an inline alert with a retry link, not a crash', () => {
    render(<ClusterList clusters={null} isAdmin now={now} />)
    expect(screen.getByRole('alert')).toHaveTextContent('SAGE could not load clusters.')
    expect(screen.getByRole('link', { name: 'Try again' })).toHaveAttribute('href', '/clusters')
    expect(screen.queryByText('No clusters connected yet.')).not.toBeInTheDocument()
  })

  test('the header action stays on a failed load, so an admin can still connect', () => {
    render(<ClusterList clusters={null} isAdmin now={now} />)
    expect(screen.getByRole('link', { name: 'Connect a cluster' })).toBeInTheDocument()
  })
})
