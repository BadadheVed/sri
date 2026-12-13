import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom'
import { ClusterSwitcher } from '@/components/shell/ClusterSwitcher'
import type { Cluster } from '@/lib/types'
import { inCluster, makeCluster, Shell, stagingCluster } from './shell-fixtures'

const mockRouter = { replace: jest.fn(), refresh: jest.fn(), push: jest.fn() }
let mockPathname = '/overview'
let mockSearch = new URLSearchParams()

jest.mock('next/navigation', () => ({
  usePathname: () => mockPathname,
  useRouter: () => mockRouter,
  useSearchParams: () => mockSearch,
}))

function setup(clusters: Cluster[] = [inCluster, stagingCluster], clustersUnavailable?: boolean) {
  const events = userEvent.setup()
  render(
    <Shell clusters={clusters} clustersUnavailable={clustersUnavailable}>
      <ClusterSwitcher />
    </Shell>,
  )
  return events
}

const select = () => screen.getByRole('combobox', { name: 'Cluster' })

beforeEach(() => {
  jest.resetAllMocks()
  mockPathname = '/overview'
  mockSearch = new URLSearchParams()
})

describe('ClusterSwitcher', () => {
  test('is a native select labelled Cluster that lists every cluster as name (environment)', () => {
    setup()
    expect(select().tagName).toBe('SELECT')
    expect(within(select()).getAllByRole('option').map((o) => o.textContent)).toEqual([
      'sage-kind (development)',
      'staging-eu (staging)',
    ])
  })

  test('carries the whole label in a title, for when the rail cuts a long name off', () => {
    mockSearch = new URLSearchParams('cluster=c2')
    setup()
    expect(select()).toHaveAttribute('title', 'staging-eu (staging)')
  })

  test('shows the active cluster as selected', () => {
    mockSearch = new URLSearchParams('cluster=c2')
    setup()
    expect(select()).toHaveValue('c2')
  })

  test('selects the in-cluster cluster when the URL names none or an unknown one', () => {
    setup([stagingCluster, inCluster])
    expect(select()).toHaveValue('home')
  })

  test('selecting a cluster replaces the URL with the same path and the new cluster id', async () => {
    const events = setup()
    await events.selectOptions(select(), 'staging-eu (staging)')
    expect(mockRouter.replace).toHaveBeenCalledTimes(1)
    expect(mockRouter.replace).toHaveBeenCalledWith('/overview?cluster=c2')
    expect(mockRouter.push).not.toHaveBeenCalled()
  })

  test('keeps the path and the other query parameters, replacing only cluster', async () => {
    mockPathname = '/incidents'
    mockSearch = new URLSearchParams('state=denied&cluster=home')
    const events = setup()
    await events.selectOptions(select(), 'c2')
    expect(mockRouter.replace).toHaveBeenCalledWith('/incidents?state=denied&cluster=c2')
  })

  test('keeps the URL hash when switching', async () => {
    window.location.hash = '#details'
    try {
      const events = setup()
      await events.selectOptions(select(), 'c2')
      expect(mockRouter.replace).toHaveBeenCalledWith('/overview?cluster=c2#details')
    } finally {
      window.location.hash = ''
    }
  })

  describe('status', () => {
    // The words come from lib/cluster-status.ts, the same ones the Clusters screen uses.
    function status() {
      return screen.getByText(/^(connected|waiting for agent|starting|degraded|disconnected)$/i)
    }

    test.each([
      ['connected', 'Connected', 'good'],
      ['pending', 'Waiting for agent', 'neutral'],
      ['degraded', 'Degraded', 'warn'],
      ['disconnected', 'Disconnected', 'bad'],
    ] as const)('says %s in words, with a %s-toned chip', (state, word, tone) => {
      mockSearch = new URLSearchParams('cluster=c2')
      setup([inCluster, { ...stagingCluster, status: state }])
      expect(status()).toHaveTextContent(word)
      expect(status()).toHaveAttribute('data-tone', tone)
    })

    test('describes the select, so a screen reader hears the status with the cluster', () => {
      setup()
      expect(select()).toHaveAccessibleDescription('Connected')
    })

    test('follows the active cluster, not the first one', () => {
      mockSearch = new URLSearchParams('cluster=c2')
      setup([inCluster, { ...stagingCluster, status: 'degraded' }])
      expect(status()).toHaveTextContent('Degraded')
    })

    test('a pending agent cluster says it is waiting for the agent, once', () => {
      mockSearch = new URLSearchParams('cluster=c2')
      setup([inCluster, { ...stagingCluster, status: 'pending' }])
      expect(screen.getAllByText('Waiting for agent')).toHaveLength(1)
      expect(select()).toHaveAccessibleDescription('Waiting for agent')
    })

    test('a pending in-cluster cluster is starting: it is not waiting for an agent', () => {
      setup([{ ...inCluster, status: 'pending' }, stagingCluster])
      expect(status()).toHaveTextContent('Starting')
      expect(screen.queryByText('Waiting for agent')).not.toBeInTheDocument()
    })

    test('does not render an agent status for a cluster that is not active', () => {
      setup([inCluster, { ...makeCluster({ id: 'c9', name: 'later' }), status: 'pending' }])
      expect(screen.queryByText('Waiting for agent')).not.toBeInTheDocument()
    })
  })

  describe('with no clusters', () => {
    test('says so and links to the Clusters screen instead of rendering an empty select', () => {
      setup([])
      expect(screen.queryByRole('combobox')).not.toBeInTheDocument()
      expect(screen.getByText('No clusters yet')).toBeInTheDocument()
      expect(screen.getByRole('link', { name: 'Go to Clusters' })).toHaveAttribute('href', '/clusters')
    })

    test('when the list could not be loaded, says that instead of claiming there are none', () => {
      setup([], true)
      expect(screen.queryByRole('combobox')).not.toBeInTheDocument()
      expect(screen.getByText('Clusters unavailable')).toBeInTheDocument()
      expect(screen.queryByText('No clusters yet')).not.toBeInTheDocument()
      expect(screen.getByRole('link', { name: 'Go to Clusters' })).toHaveAttribute('href', '/clusters')
    })
  })
})
