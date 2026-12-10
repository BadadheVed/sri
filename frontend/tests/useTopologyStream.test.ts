import { StrictMode, createElement, type ReactNode } from 'react'
import { renderHook, act } from '@testing-library/react'
import { StopStreaming, useTopologyStream } from '@/hooks/useTopologyStream'

class MockWS {
  static instances: MockWS[] = []
  onopen: (() => void) | null = null
  onclose: (() => void) | null = null
  onmessage: ((e: { data: string }) => void) | null = null
  onerror: (() => void) | null = null
  sent: string[] = []
  closed = false
  readyState = 0
  constructor(public url: string) {
    MockWS.instances.push(this)
  }
  send(d: string) {
    this.sent.push(d)
  }
  close() {
    this.closed = true
    this.readyState = 3
    this.onclose?.()
  }
  open() {
    this.readyState = 1
    this.onopen?.()
  }
  recv(o: unknown) {
    this.onmessage?.({ data: JSON.stringify(o) })
  }
  drop() {
    this.readyState = 3
    this.onclose?.()
  }
}

const last = () => MockWS.instances[MockWS.instances.length - 1]
const snap = (n: string) => ({
  type: 'snapshot',
  ts: 't',
  nodes: [{ id: `a/${n}`, namespace: 'a', name: n, stub: false, ports: [] }],
  edges: [],
})
const nsMsg = { type: 'namespaces', items: [{ name: 'a', services: 2 }, { name: 'b', services: 1 }] }

// Lets pending promises (getUrl) settle, and moves fake timers, inside act.
const tick = async (ms = 0) => {
  await act(async () => {
    await jest.advanceTimersByTimeAsync(ms)
  })
}

// A getUrl that hands out a different single-use ticket every call.
const ticketed = () => {
  let n = 0
  return jest.fn(async () => `ws://x/ws?ticket=t${++n}`)
}

beforeEach(() => {
  jest.useFakeTimers()
  MockWS.instances = []
  ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = MockWS
})
afterEach(() => jest.useRealTimers())

const setup = async (getUrl = ticketed()) => {
  const hook = renderHook(() => useTopologyStream(getUrl))
  await tick()
  return { ...hook, getUrl }
}

it('connects and reports status', async () => {
  const { result, getUrl } = await setup()
  expect(getUrl).toHaveBeenCalledTimes(1)
  expect(last().url).toBe('ws://x/ws?ticket=t1')
  expect(result.current.status).toBe('connecting')
  act(() => last().open())
  expect(result.current.status).toBe('open')
})

it('is closed and opens nothing without a getUrl', async () => {
  const { result } = renderHook(() => useTopologyStream(undefined))
  await tick(60000)
  expect(result.current.status).toBe('closed')
  expect(MockWS.instances).toHaveLength(0)
})

it('auto-subscribes to first namespace', async () => {
  const { result } = await setup()
  act(() => last().open())
  act(() => last().recv(nsMsg))
  expect(result.current.namespaces).toHaveLength(2)
  expect(result.current.selected).toEqual(['a'])
  expect(last().sent.map((s) => JSON.parse(s))).toEqual([{ type: 'subscribe', namespaces: ['a'] }])
})

it('auto-subscribes on a later namespaces frame when the first one was empty', async () => {
  const { result } = await setup()
  act(() => last().open())
  act(() => last().recv({ type: 'namespaces', items: [] }))
  expect(result.current.selected).toEqual([])
  expect(last().sent).toEqual([])
  act(() => last().recv(nsMsg))
  expect(result.current.namespaces).toHaveLength(2)
  expect(result.current.selected).toEqual(['a'])
  expect(last().sent.map((s) => JSON.parse(s))).toEqual([{ type: 'subscribe', namespaces: ['a'] }])
  // a further refresh does not override the selection
  act(() => last().recv({ type: 'namespaces', items: [{ name: 'b', services: 1 }, { name: 'a', services: 3 }] }))
  expect(result.current.selected).toEqual(['a'])
  expect(result.current.namespaces[1].services).toBe(3)
  expect(last().sent).toHaveLength(1)
})

it('does not auto-subscribe if caller already chose', async () => {
  const { result } = await setup()
  act(() => last().open())
  act(() => result.current.subscribe(['b']))
  act(() => last().recv(nsMsg))
  expect(result.current.selected).toEqual(['b'])
  expect(last().sent.map((s) => JSON.parse(s))).toEqual([{ type: 'subscribe', namespaces: ['b'] }])
})

it('reconnects with exponential backoff capped at 15s and resubscribes', async () => {
  const { result } = await setup()
  act(() => last().open())
  act(() => last().recv(nsMsg))
  const delays: number[] = []
  for (let i = 0; i < 6; i++) {
    const count = MockWS.instances.length
    act(() => last().drop())
    expect(result.current.status).toBe('reconnecting')
    let waited = 0
    while (MockWS.instances.length === count) {
      await tick(500)
      waited += 500
    }
    delays.push(waited)
  }
  expect(delays).toEqual([1000, 2000, 4000, 8000, 15000, 15000])
  act(() => last().open())
  expect(last().sent.map((s) => JSON.parse(s))).toEqual([{ type: 'subscribe', namespaces: ['a'] }])
  // backoff resets after a successful open
  const c = MockWS.instances.length
  act(() => last().drop())
  await tick(1000)
  expect(MockWS.instances.length).toBe(c + 1)
})

it('batches snapshots to at most ~1/s keeping the latest', async () => {
  const { result } = await setup()
  act(() => last().open())
  act(() => last().recv(snap('s1')))
  expect(result.current.snapshot?.nodes[0].name).toBe('s1')
  act(() => last().recv(snap('s2')))
  act(() => last().recv(snap('s3')))
  expect(result.current.snapshot?.nodes[0].name).toBe('s1')
  await tick(1000)
  expect(result.current.snapshot?.nodes[0].name).toBe('s3')
})

it('cleans up on unmount', async () => {
  const { unmount } = await setup()
  const ws = last()
  act(() => ws.open())
  unmount()
  expect(ws.closed).toBe(true)
  const c = MockWS.instances.length
  await tick(60000)
  expect(MockWS.instances.length).toBe(c)
})

describe('single-use ticket urls', () => {
  it('asks for a fresh url before every reconnect, so each socket gets a different ticket', async () => {
    const { getUrl } = await setup()
    act(() => last().open())
    act(() => last().drop())
    await tick(1000)
    act(() => last().drop())
    await tick(2000)
    expect(getUrl).toHaveBeenCalledTimes(3)
    expect(MockWS.instances.map((w) => w.url)).toEqual([
      'ws://x/ws?ticket=t1',
      'ws://x/ws?ticket=t2',
      'ws://x/ws?ticket=t3',
    ])
  })

  it('treats a rejected getUrl as a failed attempt: reconnecting, then backoff 1s, 2s, 4s', async () => {
    const getUrl = jest.fn<Promise<string>, []>().mockRejectedValue(new Error('ticket call failed'))
    const { result } = renderHook(() => useTopologyStream(getUrl))
    await tick()
    expect(result.current.status).toBe('reconnecting')
    expect(getUrl).toHaveBeenCalledTimes(1)
    expect(MockWS.instances).toHaveLength(0)

    await tick(999)
    expect(getUrl).toHaveBeenCalledTimes(1)
    await tick(1)
    expect(getUrl).toHaveBeenCalledTimes(2)
    await tick(1999)
    expect(getUrl).toHaveBeenCalledTimes(2)
    await tick(1)
    expect(getUrl).toHaveBeenCalledTimes(3)
    await tick(4000)
    expect(getUrl).toHaveBeenCalledTimes(4)
    expect(result.current.status).toBe('reconnecting')
  })

  it('caps the backoff at 15s while getUrl keeps failing', async () => {
    const getUrl = jest.fn<Promise<string>, []>().mockRejectedValue(new Error('down'))
    renderHook(() => useTopologyStream(getUrl))
    await tick()
    // 1+2+4+8 = 15s of waiting for attempts 2..5, then 15s each
    await tick(15000)
    expect(getUrl).toHaveBeenCalledTimes(5)
    await tick(14999)
    expect(getUrl).toHaveBeenCalledTimes(5)
    await tick(1)
    expect(getUrl).toHaveBeenCalledTimes(6)
    await tick(15000)
    expect(getUrl).toHaveBeenCalledTimes(7)
  })

  it('recovers when getUrl succeeds after failing, and resets the backoff on open', async () => {
    const getUrl = jest
      .fn<Promise<string>, []>()
      .mockRejectedValueOnce(new Error('503'))
      .mockResolvedValue('ws://x/ws?ticket=ok')
    const { result } = renderHook(() => useTopologyStream(getUrl))
    await tick()
    expect(result.current.status).toBe('reconnecting')
    await tick(1000)
    expect(last().url).toBe('ws://x/ws?ticket=ok')
    act(() => last().open())
    expect(result.current.status).toBe('open')
    act(() => last().drop())
    await tick(1000)
    expect(MockWS.instances).toHaveLength(2)
  })

  it('does not leak an unhandled rejection when getUrl throws synchronously', async () => {
    const getUrl = jest.fn<Promise<string>, []>(() => {
      throw new Error('boom')
    })
    const { result } = renderHook(() => useTopologyStream(getUrl))
    await tick()
    expect(result.current.status).toBe('reconnecting')
    await tick(1000)
    expect(getUrl).toHaveBeenCalledTimes(2)
  })

  it('treats a constructor failure (bad url) as a failed attempt', async () => {
    const getUrl = jest.fn(async () => 'not a url')
    ;(globalThis as unknown as { WebSocket: unknown }).WebSocket = class {
      constructor() {
        throw new SyntaxError('bad url')
      }
    }
    const { result } = renderHook(() => useTopologyStream(getUrl))
    await tick()
    expect(result.current.status).toBe('reconnecting')
    await tick(1000)
    expect(getUrl).toHaveBeenCalledTimes(2)
  })

  it('stops for good, with status closed, when getUrl throws StopStreaming', async () => {
    const getUrl = jest.fn<Promise<string>, []>().mockRejectedValue(new StopStreaming())
    const { result } = renderHook(() => useTopologyStream(getUrl))
    await tick()
    expect(result.current.status).toBe('closed')
    await tick(60000)
    expect(getUrl).toHaveBeenCalledTimes(1)
    expect(MockWS.instances).toHaveLength(0)
  })

  it('does not open a socket when unmounted while getUrl is pending', async () => {
    let resolve!: (url: string) => void
    const getUrl = jest.fn(() => new Promise<string>((r) => (resolve = r)))
    const { unmount } = renderHook(() => useTopologyStream(getUrl))
    await tick()
    unmount()
    await act(async () => resolve('ws://x/ws?ticket=late'))
    await tick(60000)
    expect(MockWS.instances).toHaveLength(0)
  })

  it('does not retry when getUrl rejects after unmount', async () => {
    let reject!: (e: Error) => void
    const getUrl = jest.fn(() => new Promise<string>((_, r) => (reject = r)))
    const { unmount } = renderHook(() => useTopologyStream(getUrl))
    await tick()
    unmount()
    await act(async () => reject(new Error('late')))
    await tick(60000)
    expect(getUrl).toHaveBeenCalledTimes(1)
    expect(MockWS.instances).toHaveLength(0)
  })

  it('detaches the previous socket handlers when the effect is cleaned up', async () => {
    const { unmount } = await setup()
    const ws = last()
    act(() => ws.open())
    unmount()
    expect(ws.onopen).toBeNull()
    expect(ws.onmessage).toBeNull()
    expect(ws.onclose).toBeNull()
    expect(ws.onerror).toBeNull()
  })

  it('opens exactly one socket under React StrictMode double effects', async () => {
    const wrapper = ({ children }: { children: ReactNode }) => createElement(StrictMode, null, children)
    const getUrl = ticketed()
    const { result, unmount } = renderHook(() => useTopologyStream(getUrl), { wrapper })
    await tick()
    expect(MockWS.instances).toHaveLength(1)
    act(() => last().open())
    expect(result.current.status).toBe('open')
    // the simulated first mount asked for a ticket too; only the second one reached a socket
    expect(MockWS.instances[0].url).toBe(`ws://x/ws?ticket=t${getUrl.mock.calls.length}`)
    unmount()
    expect(MockWS.instances[0].closed).toBe(true)
  })

  it('reconnects to a new getUrl when it changes, closing the old socket', async () => {
    const first = ticketed()
    const second = jest.fn(async () => 'ws://y/ws?ticket=z')
    const { rerender } = renderHook(({ g }) => useTopologyStream(g), { initialProps: { g: first } })
    await tick()
    const old = last()
    act(() => old.open())
    rerender({ g: second as unknown as typeof first })
    await tick()
    expect(old.closed).toBe(true)
    expect(last().url).toBe('ws://y/ws?ticket=z')
  })

  it('goes back to connecting and drops the old data when getUrl changes (a cluster switch)', async () => {
    const first = ticketed()
    const second = jest.fn(async () => 'ws://y/ws?ticket=z')
    const { result, rerender } = renderHook(({ g }) => useTopologyStream(g), { initialProps: { g: first } })
    await tick()
    act(() => last().open())
    act(() => last().recv(nsMsg))
    act(() => last().recv(snap('s1')))
    expect(result.current.status).toBe('open')
    expect(result.current.snapshot).not.toBeNull()

    rerender({ g: second as unknown as typeof first })
    expect(result.current.status).toBe('connecting')
    expect(result.current.snapshot).toBeNull()
    expect(result.current.namespaces).toEqual([])
    expect(result.current.selected).toEqual([])
    expect(result.current.namespacesLoaded).toBe(false)
    await tick()
    // the new socket auto-subscribes afresh instead of replaying the old selection
    act(() => last().open())
    expect(last().sent).toEqual([])
    act(() => last().recv({ type: 'namespaces', items: [{ name: 'q', services: 1 }] }))
    expect(result.current.selected).toEqual(['q'])
  })

  it('does not apply a late snapshot from the previous stream to the new one', async () => {
    const first = ticketed()
    const second = jest.fn(async () => 'ws://y/ws?ticket=z')
    const { result, rerender } = renderHook(({ g }) => useTopologyStream(g), { initialProps: { g: first } })
    await tick()
    act(() => last().open())
    act(() => last().recv(snap('s1')))
    act(() => last().recv(snap('s2')))
    rerender({ g: second as unknown as typeof first })
    await tick(5000)
    expect(result.current.snapshot).toBeNull()
  })

  it('reports closed when getUrl becomes undefined and connecting when it returns', async () => {
    const getUrl = ticketed()
    const { result, rerender } = renderHook(({ g }) => useTopologyStream(g), {
      initialProps: { g: getUrl as (() => Promise<string>) | undefined },
    })
    await tick()
    act(() => last().open())
    rerender({ g: undefined })
    expect(result.current.status).toBe('closed')
    rerender({ g: getUrl })
    expect(result.current.status).toBe('connecting')
  })

  it('reports namespacesLoaded once the first namespaces frame arrives, even an empty one', async () => {
    const { result } = await setup()
    expect(result.current.namespacesLoaded).toBe(false)
    act(() => last().open())
    expect(result.current.namespacesLoaded).toBe(false)
    act(() => last().recv({ type: 'namespaces', items: [] }))
    expect(result.current.namespacesLoaded).toBe(true)
  })
})
