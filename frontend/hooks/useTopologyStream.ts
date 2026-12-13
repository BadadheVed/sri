'use client'

import { useCallback, useEffect, useRef, useState } from 'react'
import {
  reconcileSnapshot,
  type NamespaceInfo,
  type Snapshot,
} from '@/lib/topology'

export type StreamStatus = 'connecting' | 'open' | 'reconnecting' | 'closed'

const BASE_DELAY_MS = 1000
const MAX_DELAY_MS = 15000
const FLUSH_INTERVAL_MS = 1000

// Thrown by getUrl when retrying cannot help (signed out, or the server has
// live topology switched off). The stream stops and reports "closed" instead
// of hammering the ticket endpoint on the backoff timer.
export class StopStreaming extends Error {
  constructor(message = 'Topology stream stopped') {
    super(message)
    this.name = 'StopStreaming'
  }
}

// getUrl runs before EVERY (re)connect, never once up front: the backend's
// ticket is single use and expires in 60 s, so a URL reused for a reconnect
// would be refused. Pass a stable function (useCallback) or the stream
// restarts whenever the identity changes. undefined keeps the stream closed.
export function useTopologyStream(getUrl: (() => Promise<string>) | undefined) {
  const [namespaces, setNamespaces] = useState<NamespaceInfo[]>([])
  const [snapshot, setSnapshot] = useState<Snapshot | null>(null)
  const [status, setStatus] = useState<StreamStatus>(getUrl ? 'connecting' : 'closed')
  const [selected, setSelected] = useState<string[]>([])
  // False until the first namespaces frame, so "none reported" is never said
  // while the list is simply not here yet.
  const [namespacesLoaded, setNamespacesLoaded] = useState(false)

  // A different getUrl is a different stream (the person switched cluster), so
  // nothing of the old one may show. Adjusted during render, not in an effect,
  // so the stale data is never painted for a frame.
  const [streamFor, setStreamFor] = useState(() => getUrl)
  if (streamFor !== getUrl) {
    setStreamFor(() => getUrl)
    setNamespaces([])
    setSnapshot(null)
    setSelected([])
    setNamespacesLoaded(false)
    setStatus(getUrl ? 'connecting' : 'closed')
  }

  const wsRef = useRef<WebSocket | null>(null)
  const selectedRef = useRef<string[]>([])

  const sendSubscribe = useCallback((names: string[]) => {
    const ws = wsRef.current
    if (ws && ws.readyState === 1) {
      ws.send(JSON.stringify({ type: 'subscribe', namespaces: names }))
    }
  }, [])

  const subscribe = useCallback(
    (names: string[]) => {
      selectedRef.current = names
      setSelected(names)
      sendSubscribe(names)
    },
    [sendSubscribe],
  )

  useEffect(() => {
    selectedRef.current = []
    if (!getUrl) return
    let disposed = false
    let attempt = 0
    let retryTimer: ReturnType<typeof setTimeout> | undefined
    let flushTimer: ReturnType<typeof setTimeout> | undefined
    let lastFlush = 0
    let pending: Snapshot | null = null

    const flush = () => {
      flushTimer = undefined
      if (!pending) return
      const next = pending
      pending = null
      lastFlush = Date.now()
      setSnapshot((prev) => reconcileSnapshot(prev, next))
    }

    const queueSnapshot = (s: Snapshot) => {
      pending = s
      if (flushTimer !== undefined) return
      const wait = Math.max(0, lastFlush + FLUSH_INTERVAL_MS - Date.now())
      if (wait === 0) flush()
      else flushTimer = setTimeout(flush, wait)
    }

    const scheduleRetry = () => {
      setStatus('reconnecting')
      const delay = Math.min(BASE_DELAY_MS * 2 ** attempt, MAX_DELAY_MS)
      attempt += 1
      retryTimer = setTimeout(() => void connect(), delay)
    }

    const connect = async () => {
      let url: string
      try {
        url = await getUrl()
      } catch (err) {
        // A rejection is a failed attempt, handled here so it is never unhandled.
        if (disposed) return
        if (err instanceof StopStreaming) setStatus('closed')
        else scheduleRetry()
        return
      }
      // Unmounted (or getUrl replaced) while the ticket was in flight.
      if (disposed) return

      let ws: WebSocket
      try {
        ws = new WebSocket(url)
      } catch {
        scheduleRetry()
        return
      }
      wsRef.current = ws

      ws.onopen = () => {
        if (disposed) return
        attempt = 0
        setStatus('open')
        if (selectedRef.current.length > 0) {
          ws.send(
            JSON.stringify({ type: 'subscribe', namespaces: selectedRef.current }),
          )
        }
      }

      ws.onmessage = (ev) => {
        if (disposed) return
        let msg: {
          type?: string
          items?: NamespaceInfo[]
          ts?: string
          nodes?: Snapshot['nodes']
          edges?: Snapshot['edges']
        }
        try {
          msg = JSON.parse(ev.data as string)
        } catch {
          return
        }
        if (msg.type === 'namespaces' && Array.isArray(msg.items)) {
          setNamespaces(msg.items)
          setNamespacesLoaded(true)
          if (selectedRef.current.length === 0 && msg.items.length > 0) {
            subscribe([msg.items[0].name])
          }
        } else if (msg.type === 'snapshot') {
          queueSnapshot({
            ts: msg.ts ?? '',
            nodes: msg.nodes ?? [],
            edges: msg.edges ?? [],
          })
        }
      }

      ws.onerror = () => {
        // onclose follows and drives reconnect
      }

      ws.onclose = () => {
        if (disposed) return
        wsRef.current = null
        scheduleRetry()
      }
    }

    void connect()

    return () => {
      disposed = true
      if (retryTimer !== undefined) clearTimeout(retryTimer)
      if (flushTimer !== undefined) clearTimeout(flushTimer)
      const ws = wsRef.current
      wsRef.current = null
      if (ws) {
        ws.onclose = null
        ws.onmessage = null
        ws.onopen = null
        ws.onerror = null
        ws.close()
      }
    }
  }, [getUrl, subscribe])

  return { namespaces, namespacesLoaded, snapshot, status, selected, subscribe }
}
