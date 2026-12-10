import { act, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import '@testing-library/jest-dom'
import { ApiError } from '@/lib/api'
import { StopStreaming, type StreamStatus } from '@/hooks/useTopologyStream'
import type { Cluster } from '@/lib/types'
import { inCluster, makeCluster, stagingCluster } from './shell-fixtures'

jest.mock('@xyflow/react', () => ({
  ReactFlow: ({
    nodes,
    edges,
    colorMode,
    children,
  }: {
    nodes: { initialWidth?: number; initialHeight?: number }[]
    edges: { id: string; label?: string; style?: { stroke?: string; strokeDasharray?: string } }[]
    colorMode?: string
    children?: React.ReactNode
  }) => (
    <div
      data-testid="flow"
      data-color-mode={colorMode}
      data-node-size={nodes.map((n) => `${n.initialWidth}x${n.initialHeight}`).join(',')}
    >
      {nodes.length}n/{edges.length}e
      {edges.map((e) => (
        <i
          key={e.id}
          data-testid="edge"
          data-label={e.label ?? ''}
          data-stroke={e.style?.stroke}
          data-dash={e.style?.strokeDasharray ?? ''}
        />
      ))}
      {children}
    </div>
  ),
  Background: () => <i data-testid="background" />,
  Controls: () => <i data-testid="controls" />,
  MiniMap: () => <i data-testid="minimap" />,
  Handle: () => null,
  Position: { Left: 'left', Right: 'right' },
}))
jest.mock('@xyflow/react/dist/style.css', () => ({}), { virtual: true })

type StreamState = {
  namespaces: { name: string; services: number }[]
  snapshot: unknown
  status: StreamStatus
  selected: string[]
  namespacesLoaded: boolean
}
const subscribe = jest.fn()
let streamState: StreamState
let lastGetUrl: (() => Promise<string>) | undefined
jest.mock('@/hooks/useTopologyStream', () => ({
  ...jest.requireActual('@/hooks/useTopologyStream'),
  useTopologyStream: (getUrl: (() => Promise<string>) | undefined) => {
    lastGetUrl = getUrl
    return { ...streamState, subscribe }
  },
}))

const replace = jest.fn()
// useRouter returns the same object on every render in Next, so the mock must too.
const router = { replace }
jest.mock('next/navigation', () => ({ useRouter: () => router }))

jest.mock('@/lib/api', () => ({
  ...jest.requireActual('@/lib/api'),
  topologyTicket: jest.fn(),
}))
import { topologyTicket } from '@/lib/api'
const ticket = topologyTicket as jest.MockedFunction<typeof topologyTicket>

let activeCluster: Cluster | null
jest.mock('@/components/shell/ShellProvider', () => ({
  useShell: () => ({ activeCluster }),
}))

import TopologyPage from '../app/(app)/topology/page'

const WS = 'ws://backend.test/ws/topology'
const node = (id: string) => ({ id, namespace: 'a', name: id.split('/')[1], stub: false, ports: [] })
const withTraffic = {
  ts: 't',
  nodes: [node('a/x'), node('a/y')],
  edges: [{ source: 'a/x', target: 'a/y', requests_per_second: 4.2, errors_per_second: 0 }],
}

beforeEach(() => {
  process.env.NEXT_PUBLIC_TOPOLOGY_WS_URL = WS
  activeCluster = inCluster
  streamState = {
    namespaces: [
      { name: 'a', services: 2 },
      { name: 'b', services: 1 },
    ],
    snapshot: withTraffic,
    status: 'open',
    selected: ['a'],
    namespacesLoaded: true,
  }
  lastGetUrl = undefined
  subscribe.mockClear()
  replace.mockClear()
  ticket.mockReset()
  ticket.mockResolvedValue({ ticket: 'tk', expires_at: 'later' })
})
afterEach(() => {
  delete process.env.NEXT_PUBLIC_TOPOLOGY_WS_URL
})

describe('streaming layout', () => {
  it('lists namespaces with counts and checks the selected one', () => {
    render(<TopologyPage />)
    expect(screen.getByLabelText('a')).toBeChecked()
    expect(screen.getByLabelText('b')).not.toBeChecked()
    expect(screen.getByText('2 services')).toBeInTheDocument()
    expect(screen.getByText('1 service')).toBeInTheDocument()
    expect(screen.getByTestId('flow')).toHaveTextContent('2n/1e')
  })

  it('has no <main> of its own: the shell owns it', () => {
    const { container } = render(<TopologyPage />)
    expect(container.querySelector('main')).toBeNull()
    expect(screen.getByRole('heading', { level: 1, name: 'Topology' })).toBeInTheDocument()
  })

  it('marks itself wide so the shell can lift the width cap, and fits the content height', () => {
    const { container } = render(<TopologyPage />)
    const root = container.firstElementChild as HTMLElement
    expect(root).toHaveAttribute('data-wide-page')
    // It fills what the shell leaves, so a notice above it (the cluster list failing to load) cannot push it past the viewport.
    expect(root.className).toContain('lg:min-h-0')
    expect(root.className).toContain('lg:flex-1')
    expect(root.className).not.toMatch(/100vh|calc\(/)
  })

  it('explains the edge labels and dashed edges', () => {
    render(<TopologyPage />)
    expect(screen.getByText(/Edge label: requests per second\. Dashed edge: errors seen\./)).toBeInTheDocument()
  })

  it('subscribes with the toggled selection', async () => {
    render(<TopologyPage />)
    await userEvent.click(screen.getByLabelText('b'))
    expect(subscribe).toHaveBeenLastCalledWith(['a', 'b'])
    await userEvent.click(screen.getByLabelText('a'))
    expect(subscribe).toHaveBeenLastCalledWith([])
  })

  it('colours edges from tokens, dashed only for errors', () => {
    streamState.snapshot = {
      ts: 't',
      nodes: [node('a/x'), node('a/y'), node('a/z')],
      edges: [
        { source: 'a/x', target: 'a/y', requests_per_second: 12, errors_per_second: 0.5 },
        { source: 'a/y', target: 'a/z', requests_per_second: 0.2, errors_per_second: 0 },
      ],
    }
    render(<TopologyPage />)
    const [err, quiet] = screen.getAllByTestId('edge')
    expect(err).toHaveAttribute('data-stroke', 'var(--bad)')
    expect(err).toHaveAttribute('data-dash', '6 4')
    expect(err).toHaveAttribute('data-label', '12 req/s')
    expect(quiet).toHaveAttribute('data-stroke', 'var(--muted)')
    expect(quiet).toHaveAttribute('data-dash', '')
  })

  it('gives nodes initial dimensions so the minimap can draw them', () => {
    render(<TopologyPage />)
    expect(screen.getByTestId('flow')).toHaveAttribute('data-node-size', '220x100,220x100')
  })

  it('draws the canvas furniture', () => {
    render(<TopologyPage />)
    expect(screen.getByTestId('background')).toBeInTheDocument()
    expect(screen.getByTestId('controls')).toBeInTheDocument()
    expect(screen.getByTestId('minimap')).toBeInTheDocument()
  })

  it('sets the flow colour mode from the current theme and follows a change', async () => {
    document.documentElement.setAttribute('data-theme', 'light')
    render(<TopologyPage />)
    expect(screen.getByTestId('flow')).toHaveAttribute('data-color-mode', 'light')
    await act(async () => {
      document.documentElement.setAttribute('data-theme', 'dark')
    })
    expect(screen.getByTestId('flow')).toHaveAttribute('data-color-mode', 'dark')
    document.documentElement.removeAttribute('data-theme')
  })
})

describe('connection chip', () => {
  it.each([
    ['open', 'Live'],
    ['connecting', 'Connecting'],
    ['reconnecting', 'Reconnecting'],
    ['closed', 'Closed'],
  ] as const)('%s reads %s in a polite live region', (status, word) => {
    streamState.status = status
    render(<TopologyPage />)
    const chip = screen.getByTestId('status')
    expect(chip).toHaveAttribute('aria-live', 'polite')
    expect(chip).toHaveTextContent(word)
  })
})

describe('empty snapshot', () => {
  it('says no traffic has been seen when subscribed and there are no edges', () => {
    streamState.snapshot = { ts: 't', nodes: [node('a/x')], edges: [] }
    render(<TopologyPage />)
    expect(screen.getByText('No traffic seen in the selected namespaces yet.')).toBeInTheDocument()
  })

  it('does not say it while edges exist', () => {
    render(<TopologyPage />)
    expect(screen.queryByText(/No traffic seen/)).not.toBeInTheDocument()
  })

  it('asks for a namespace when none is selected', () => {
    streamState.selected = []
    streamState.snapshot = null
    render(<TopologyPage />)
    expect(screen.getByText('Select a namespace to see its services.')).toBeInTheDocument()
  })

  it('says so when the backend reported no namespaces', () => {
    streamState.namespaces = []
    streamState.selected = []
    streamState.snapshot = null
    render(<TopologyPage />)
    expect(screen.getByText('No namespaces reported yet.')).toBeInTheDocument()
  })

  it('says Connecting before the first namespaces frame, not that none were reported', () => {
    streamState.namespaces = []
    streamState.selected = []
    streamState.snapshot = null
    streamState.namespacesLoaded = false
    streamState.status = 'connecting'
    render(<TopologyPage />)
    expect(screen.getByText('Connecting…')).toBeInTheDocument()
    expect(screen.queryByText('No namespaces reported yet.')).not.toBeInTheDocument()
  })
})

describe('states with nothing to stream', () => {
  it('missing WS url: explains how to configure it and does not stream', () => {
    delete process.env.NEXT_PUBLIC_TOPOLOGY_WS_URL
    render(<TopologyPage />)
    expect(
      screen.getByText(
        "Live topology isn't configured. Set NEXT_PUBLIC_TOPOLOGY_WS_URL to the backend's WebSocket address.",
      ),
    ).toBeInTheDocument()
    expect(screen.queryByTestId('flow')).not.toBeInTheDocument()
    expect(screen.queryByTestId('status')).not.toBeInTheDocument()
    expect(lastGetUrl).toBeUndefined()
  })

  it('cluster without data: explains, links to the cluster page, does not stream', () => {
    activeCluster = stagingCluster
    render(<TopologyPage />)
    expect(
      screen.getByText(
        'SAGE has no topology data for this cluster yet. Remote clusters need the cluster agent, which is not built yet.',
      ),
    ).toBeInTheDocument()
    expect(screen.getByRole('link', { name: 'Open staging-eu' })).toHaveAttribute('href', '/clusters/c2')
    expect(screen.queryByTestId('flow')).not.toBeInTheDocument()
    expect(lastGetUrl).toBeUndefined()
  })

  it('the in-cluster cluster without data does not blame a missing agent', () => {
    activeCluster = { ...inCluster, data_available: false }
    render(<TopologyPage />)
    expect(screen.getByText('SAGE has no data for this cluster yet.')).toBeInTheDocument()
    expect(document.body).not.toHaveTextContent(/cluster agent/)
  })

  it('shows the cluster state before the config state', () => {
    delete process.env.NEXT_PUBLIC_TOPOLOGY_WS_URL
    activeCluster = stagingCluster
    render(<TopologyPage />)
    expect(screen.getByText(/no topology data for this cluster/)).toBeInTheDocument()
  })

  it('streams when there is no active cluster (the cluster list failed to load)', () => {
    activeCluster = null
    render(<TopologyPage />)
    expect(screen.getByTestId('flow')).toBeInTheDocument()
    expect(lastGetUrl).toBeDefined()
  })
})

describe('getUrl', () => {
  it('builds base?ticket=… and asks the API on every call', async () => {
    ticket
      .mockResolvedValueOnce({ ticket: 'one', expires_at: 'x' })
      .mockResolvedValueOnce({ ticket: 'two', expires_at: 'x' })
    render(<TopologyPage />)
    await expect(lastGetUrl!()).resolves.toBe(`${WS}?ticket=one`)
    await expect(lastGetUrl!()).resolves.toBe(`${WS}?ticket=two`)
    expect(ticket).toHaveBeenCalledTimes(2)
  })

  it('uses & when the base already has a query, and encodes the ticket', async () => {
    process.env.NEXT_PUBLIC_TOPOLOGY_WS_URL = `${WS}?x=1`
    ticket.mockResolvedValue({ ticket: 'a b/c+d', expires_at: 'x' })
    render(<TopologyPage />)
    await expect(lastGetUrl!()).resolves.toBe(`${WS}?x=1&ticket=a%20b%2Fc%2Bd`)
  })

  it('does not call the API until the hook asks for a url', () => {
    render(<TopologyPage />)
    expect(ticket).not.toHaveBeenCalled()
  })

  it('keeps the same getUrl across re-renders so the stream is not restarted', () => {
    const { rerender } = render(<TopologyPage />)
    const first = lastGetUrl
    rerender(<TopologyPage />)
    expect(lastGetUrl).toBe(first)
  })

  it('401: sends the user to sign-in and stops the stream', async () => {
    ticket.mockRejectedValue(new ApiError(401, 'unauthorized', 'Sign in'))
    render(<TopologyPage />)
    await expect(lastGetUrl!()).rejects.toBeInstanceOf(StopStreaming)
    expect(replace).toHaveBeenCalledWith('/sign-in?next=%2Ftopology')
  })

  it('topology_disabled: shows that live topology is off and stops the stream', async () => {
    ticket.mockRejectedValue(new ApiError(503, 'topology_disabled', 'off'))
    render(<TopologyPage />)
    await act(async () => {
      await expect(lastGetUrl!()).rejects.toBeInstanceOf(StopStreaming)
    })
    expect(screen.getByText('Live topology is off on this server.')).toBeInTheDocument()
    expect(screen.queryByTestId('flow')).not.toBeInTheDocument()
    expect(replace).not.toHaveBeenCalled()
  })

  it('a ticket request that hangs fails after 15 s so the hook can back off and retry', async () => {
    jest.useFakeTimers()
    try {
      ticket.mockReturnValue(new Promise(() => {}))
      render(<TopologyPage />)
      const attempt = lastGetUrl!()
      const outcome = expect(attempt).rejects.toThrow(/timed out/i)
      await jest.advanceTimersByTimeAsync(14999)
      let settled = false
      attempt.catch(() => (settled = true))
      await jest.advanceTimersByTimeAsync(0)
      expect(settled).toBe(false)
      await jest.advanceTimersByTimeAsync(1)
      await outcome
    } finally {
      jest.useRealTimers()
    }
  })

  it('other errors are rethrown so the hook backs off and retries', async () => {
    const failure = new ApiError(502, 'unknown', 'Bad gateway')
    ticket.mockRejectedValue(failure)
    render(<TopologyPage />)
    await expect(lastGetUrl!()).rejects.toBe(failure)
    expect(replace).not.toHaveBeenCalled()
    expect(screen.getByTestId('flow')).toBeInTheDocument()
  })

  it('a network failure is also retried, not treated as fatal', async () => {
    const failure = new TypeError('fetch failed')
    ticket.mockRejectedValue(failure)
    render(<TopologyPage />)
    await expect(lastGetUrl!()).rejects.toBe(failure)
  })
})

describe('live topology off', () => {
  const turnOff = async () => {
    ticket.mockRejectedValue(new ApiError(503, 'topology_disabled', 'off'))
    await act(async () => {
      await expect(lastGetUrl!()).rejects.toBeInstanceOf(StopStreaming)
    })
  }

  it('clears when the active cluster changes', async () => {
    const { rerender } = render(<TopologyPage />)
    await turnOff()
    expect(screen.getByText('Live topology is off on this server.')).toBeInTheDocument()
    activeCluster = makeCluster({ id: 'c3', name: 'second', mode: 'in_cluster', data_available: true })
    rerender(<TopologyPage />)
    expect(screen.queryByText('Live topology is off on this server.')).not.toBeInTheDocument()
    expect(screen.getByTestId('flow')).toBeInTheDocument()
  })

  it('offers Try again, which asks for a new stream', async () => {
    render(<TopologyPage />)
    await turnOff()
    const before = lastGetUrl
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }))
    expect(screen.queryByText('Live topology is off on this server.')).not.toBeInTheDocument()
    expect(screen.getByTestId('flow')).toBeInTheDocument()
    expect(lastGetUrl).not.toBe(before)
  })
})

it('the chip sits in the page header', () => {
  render(<TopologyPage />)
  const header = screen.getByRole('banner')
  expect(within(header).getByTestId('status')).toBeInTheDocument()
})
