import { useState, useEffect, useCallback, useMemo, useRef } from 'react'
import type { Topology, K8sEvent, ViewMode } from '../types'
import type { ConnectionState } from '../context/ConnectionContext'
import { getApiBase, getCredentialsMode } from '../api/config'

/** What a screen needs from a topology cycle without drawing the graph. */
export type TopologyStatus = Pick<Topology, 'requiresNamespaceFilter' | 'crdDiscoveryStatus'>

interface UseEventSourceReturn {
  /** Set only while the stream asks for topology frames. */
  topology: Topology | null
  /** From topology_status frames, or from topology frames (an older Radar sends those to every tab). */
  topologyStatus: TopologyStatus | null
  connected: boolean
  connecting: boolean
  reconnect: () => void
  applyContextChange: (context: string, switchId?: string) => void
}

interface UseEventSourceOptions {
  onContextSwitchComplete?: () => void
  onContextSwitchProgress?: (message: string) => void
  onContextChanged?: (context: string) => void
  /** handover: the stream was replaced for new parameters, so nothing was missed. */
  onConnectionStateChange?: (status: ConnectionState, opts?: { handover: boolean }) => void
  onDeferredReady?: () => void
  onK8sEvent?: (event: K8sEvent) => void
}

// Dynamic throttle based on cluster size - fast for small, protective for large
function getTopologyThrottleMs(nodeCount: number): number {
  if (nodeCount < 100) return 500    // Small clusters: 0.5s
  if (nodeCount < 300) return 1000   // Medium clusters: 1s
  if (nodeCount < 500) return 2000   // Large clusters: 2s
  return 3000                         // Very large clusters: 3s
}
let streamIDSequence = 0

function newStreamID(): string {
  streamIDSequence += 1
  return `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}-${streamIDSequence}`
}

const INITIAL_RECONNECT_DELAY_MS = 3000
const MAX_RECONNECT_DELAY_MS = 30000 // Cap at 30 seconds
// After a handover the previous stream keeps delivering change events until
// the new one is reading its own (its first status or graph frame, written
// after any initial build). Older servers have no drain barrier, so their
// handover falls back to a reconnect at this deadline instead of assuming
// the old queue drained. Changes sent to both arrive twice meanwhile;
// applying one is idempotent.
const HANDOVER_DRAIN_MS = 3000
// A drain still waiting this long ends as a reconnect: refetch everything.
const HANDOVER_DRAIN_LIMIT_MS = 30000

interface Drain {
  source: EventSource
  successor: EventSource
  successorID: string
  elapsed: boolean
  successorReading: boolean
  serverDrained: boolean
  signalSupported: boolean
  timers: number[]
}

export function useEventSource(
  viewMode: ViewMode = 'resources',
  options?: UseEventSourceOptions,
  /** When set, SSE reconnects with this namespace filter (for large clusters that require server-side filtering) */
  forceNamespaceFilter?: string[],
  /** When true, evaluates NetworkPolicies and annotates edges with allow/block/unprotected */
  showPolicyEffect?: boolean,
  /** When true, the stream carries topology frames; only the Topology screen draws them. */
  wantsTopology = false,
): UseEventSourceReturn {
  const [topology, setTopology] = useState<Topology | null>(null)
  const [topologyStatus, setTopologyStatus] = useState<TopologyStatus | null>(null)
  const [connected, setConnected] = useState(false)
  const [connecting, setConnecting] = useState(true)
  const eventSourceRef = useRef<EventSource | null>(null)
  // A stream opened for new parameters, delivering nothing until its first
  // frame replaces eventSourceRef's stream (see handover).
  const pendingSourceRef = useRef<EventSource | null>(null)
  // The stream whose opening connection_state has been delivered, so the
  // receiver has reconciled anything missed before it. Only that one can be
  // handed over from without missing anything.
  const liveSourceRef = useRef<EventSource | null>(null)
  const drainRef = useRef<Drain | null>(null)
  const liveStreamIDRef = useRef('')
  const pendingStreamIDRef = useRef('')
  const preDrainedRef = useRef<{ source: EventSource; successorID: string } | null>(null)
  const reconnectTimeoutRef = useRef<number | null>(null)
  const waitingForTopologyAfterSwitch = useRef(false)
  const reconnectDelayRef = useRef(INITIAL_RECONNECT_DELAY_MS) // Exponential backoff

  // Throttling state for topology updates
  const lastTopologyUpdateRef = useRef<number>(0)
  const pendingTopologyRef = useRef<Topology | null>(null)
  const throttleTimeoutRef = useRef<number | null>(null)
  const currentNodeCountRef = useRef<number>(0) // Track node count for dynamic throttle

  // SSE namespace filter: only used for large clusters that require server-side filtering.
  // Small/medium clusters get all-namespace data and filter on the frontend.
  const sseNamespaceFilter = forceNamespaceFilter?.join(',') || ''

  const streamParams = useMemo(() => {
    const params = new URLSearchParams()
    if (sseNamespaceFilter) {
      params.set('namespaces', sseNamespaceFilter)
    }
    // view and policyEffect only shape topology frames.
    if (wantsTopology) {
      params.set('topology', '1')
      if (viewMode && viewMode !== 'resources') {
        params.set('view', viewMode)
      }
      if (showPolicyEffect) {
        params.set('policyEffect', 'true')
      }
    }
    return params.toString()
  }, [sseNamespaceFilter, viewMode, showPolicyEffect, wantsTopology])
  const streamParamsRef = useRef(streamParams)
  streamParamsRef.current = streamParams

  // Use ref to avoid stale closures while not triggering reconnection on callback changes
  const optionsRef = useRef(options)
  optionsRef.current = options

  // A completion can reach the tab through either SSE or the connection poll.
  // Reconnects omit the switch ID and must always discard the old snapshot.
  const lastSwitch = useRef('')
  const applyContextChange = useCallback((context: string, switchId?: string) => {
    if (switchId && lastSwitch.current === switchId) return false
    if (switchId) lastSwitch.current = switchId
    if (throttleTimeoutRef.current !== null) window.clearTimeout(throttleTimeoutRef.current)
    throttleTimeoutRef.current = null
    pendingTopologyRef.current = null
    waitingForTopologyAfterSwitch.current = true
    setTopology(null)
    setTopologyStatus(null)
    optionsRef.current?.onContextChanged?.(context)
    return true
  }, [])

  const applyStatus = useCallback((next: TopologyStatus) => {
    const status: TopologyStatus = { requiresNamespaceFilter: Boolean(next.requiresNamespaceFilter), crdDiscoveryStatus: next.crdDiscoveryStatus }
    setTopologyStatus(prev => (prev && prev.requiresNamespaceFilter === status.requiresNamespaceFilter && prev.crdDiscoveryStatus === status.crdDiscoveryStatus ? prev : status))
  }, [])

  // The first topology cycle after context_changed means the new cluster is
  // ready. A tab that doesn't draw the graph sees it as topology_status.
  const finishSwitchWait = useCallback(() => {
    if (!waitingForTopologyAfterSwitch.current) return false
    waitingForTopologyAfterSwitch.current = false
    optionsRef.current?.onContextSwitchComplete?.()
    return true
  }, [])

  // Also restarts the throttle clock, so a new stream's first graph shows at once.
  const clearPendingTopology = useCallback(() => {
    if (throttleTimeoutRef.current !== null) window.clearTimeout(throttleTimeoutRef.current)
    throttleTimeoutRef.current = null
    pendingTopologyRef.current = null
    lastTopologyUpdateRef.current = 0
  }, [])

  // open(false) is a hard reconnect: on mount, after an error, a manual
  // reconnect, or a context change, where frames already queued on the old
  // stream must not arrive. open(true) hands over to new parameters: the old
  // stream keeps delivering until the new one's first frame, which the server
  // writes after subscribing it, so no change event falls between the two.
  // The last connection_state delivered, to report a reconnect after all when
  // a drain can't finish.
  const lastConnectionStateRef = useRef<ConnectionState | null>(null)
  const stopDrain = useCallback(() => {
    const drain = drainRef.current
    if (!drain) return
    drain.timers.forEach(clearTimeout)
    drain.source.close()
    drainRef.current = null
  }, [])
  // The previous stream stopped before it could hand over everything it had.
  const cutDrain = useCallback(() => {
    if (!drainRef.current) return
    stopDrain()
    const state = lastConnectionStateRef.current
    if (state) optionsRef.current?.onConnectionStateChange?.(state, { handover: false })
  }, [stopDrain])
  const finishDrainIfDone = useCallback(() => {
    const drain = drainRef.current
    if (!drain || !drain.successorReading) return
    if (!drain.signalSupported) {
      // A server without the barrier cannot prove its old queue drained.
      if (drain.elapsed) cutDrain()
      return
    }
    if (drain.serverDrained) stopDrain()
  }, [stopDrain, cutDrain])

  const open = useCallback((handover: boolean) => {
    if (reconnectTimeoutRef.current) {
      clearTimeout(reconnectTimeoutRef.current)
      reconnectTimeoutRef.current = null
    }
    pendingSourceRef.current?.close()
    pendingSourceRef.current = null
    pendingStreamIDRef.current = ''
    const replacing = handover && eventSourceRef.current !== null && liveSourceRef.current === eventSourceRef.current
    const handoverFrom = replacing ? liveStreamIDRef.current : ''
    const streamID = newStreamID()
    preDrainedRef.current = null
    if (!replacing) {
      stopDrain()
      setConnecting(true)
      eventSourceRef.current?.close()
      eventSourceRef.current = null
      // Clear stale topology so consumers show loading state instead of old data
      setTopology(null)
      clearPendingTopology()
    }

    const params = new URLSearchParams(streamParamsRef.current)
    params.set('stream_id', streamID)
    if (handoverFrom) params.set('handover_from', handoverFrom)
    const wantsGraph = params.get('topology') === '1'
    const url = `${getApiBase()}/events/stream?${params.toString()}`

    // Mirror the fetch credentials mode: 'include' sets withCredentials so
    // cookies flow cross-origin (embedded in Radar Hub); 'omit' turns them
    // off (pure-bearer auth). Default same-origin standalone behaves as
    // before.
    const es = new EventSource(url, { withCredentials: getCredentialsMode() === 'include' })
    if (replacing) {
      pendingSourceRef.current = es
      pendingStreamIDRef.current = streamID
    } else {
      eventSourceRef.current = es
      liveStreamIDRef.current = streamID
    }
    let connectionStateSeen = false
    // Set at promotion: whether the old stream was still delivering, so
    // nothing fell between the two.
    let handedOver = false

    const current = () => {
      if (pendingSourceRef.current === es) {
        const previous = eventSourceRef.current
        // A drain still running means the previous handover hasn't settled.
        handedOver = previous !== null && liveSourceRef.current === previous && drainRef.current === null
        eventSourceRef.current = es
        pendingSourceRef.current = null
        pendingStreamIDRef.current = ''
        liveStreamIDRef.current = streamID
        stopDrain()
        if (previous && handedOver) {
          const preDrained = preDrainedRef.current
          const drain: Drain = {
            source: previous,
            successor: es,
            successorID: streamID,
            elapsed: false,
            successorReading: false,
            serverDrained: preDrained?.source === previous && preDrained.successorID === streamID,
            signalSupported: false,
            timers: [],
          }
          preDrainedRef.current = null
          drain.timers.push(
            window.setTimeout(() => {
              drain.elapsed = true
              finishDrainIfDone()
            }, HANDOVER_DRAIN_MS),
            window.setTimeout(cutDrain, HANDOVER_DRAIN_LIMIT_MS),
          )
          drainRef.current = drain
        } else {
          previous?.close()
        }
        setTopology(null)
        clearPendingTopology()
        setConnected(true)
        setConnecting(false)
        reconnectDelayRef.current = INITIAL_RECONNECT_DELAY_MS
      }
      return eventSourceRef.current === es
    }
    const listen = (type: string, handle: (event: MessageEvent) => void) => {
      es.addEventListener(type, (event: MessageEvent) => {
        if (current()) handle(event)
      })
    }
    const draining = () => drainRef.current?.source === es
    const reading = () => {
      const drain = drainRef.current
      if (drain?.successor !== es) return
      drain.successorReading = true
      finishDrainIfDone()
    }
    // Change events, cluster switches and deferred readiness still count from a
    // draining stream; its graph, status and connection state are superseded.
    const listenWhileDraining = (type: string, handle: (event: MessageEvent) => void) => {
      es.addEventListener(type, (event: MessageEvent) => {
        if (current() || draining()) handle(event)
      })
    }
    // The server queues this barrier behind every frame already waiting for
    // the old stream. Receiving it proves the browser received them, so the
    // old stream can close without refetching every query. The payload names
    // the successor that crossed the barrier; ignore a barrier left by an
    // abandoned replacement. It can arrive before the successor's opening
    // frame promotes it, so remember it until then.
    es.addEventListener('handover_drained', (event: MessageEvent) => {
      let successorID: string
      try {
        successorID = (JSON.parse(event.data) as { for?: string }).for ?? ''
      } catch {
        return
      }
      const drain = drainRef.current
      if (drain?.source === es) {
        if (successorID !== drain.successorID) return
        drain.serverDrained = true
        finishDrainIfDone()
        return
      }
      if (
        pendingSourceRef.current !== null &&
        eventSourceRef.current === es &&
        successorID === pendingStreamIDRef.current
      ) {
        preDrainedRef.current = { source: es, successorID }
      }
    })

    const retryLater = () => {
      setConnected(false)
      setConnecting(false)
      const delay = reconnectDelayRef.current
      reconnectTimeoutRef.current = window.setTimeout(() => {
        console.log(`SSE reconnecting after ${delay}ms...`)
        open(false)
      }, delay)
      // Increase delay for next attempt (exponential backoff with cap)
      reconnectDelayRef.current = Math.min(delay * 1.5, MAX_RECONNECT_DELAY_MS)
    }

    es.onopen = () => {
      if (eventSourceRef.current !== es) return
      console.log('SSE connected')
      setConnected(true)
      setConnecting(false)
      // Reset backoff on successful connection
      reconnectDelayRef.current = INITIAL_RECONNECT_DELAY_MS
    }

    es.onerror = (error) => {
      if (draining()) {
        cutDrain()
        return
      }
      if (pendingSourceRef.current === es) {
        // The new parameters' stream failed before delivering anything (for
        // example the server's client cap). Fall back to a hard reconnect.
        console.error('SSE error before handover:', error)
        es.close()
        pendingSourceRef.current = null
        pendingStreamIDRef.current = ''
        eventSourceRef.current?.close()
        eventSourceRef.current = null
        stopDrain()
        setTopology(null)
        clearPendingTopology()
        retryLater()
        return
      }
      if (eventSourceRef.current !== es) return
      console.error('SSE error:', error)
      es.close()
      stopDrain()
      // A stream that failed is not one a later parameter change can hand over from.
      eventSourceRef.current = null
      if (pendingSourceRef.current) {
        // A handover is under way: its stream takes over on its first frame,
        // or retries if it fails too.
        return
      }
      retryLater()
    }

    // Handle topology updates with dynamic throttling based on cluster size
    listen('topology', (event) => {
      try {
        reading()
        const data = JSON.parse(event.data) as Topology
        applyStatus(data)
        // An older Radar sends the graph to every tab. One that didn't ask
        // reads only its status, and its arrival as the switch's end.
        if (!wantsGraph) {
          finishSwitchWait()
          return
        }
        const now = Date.now()
        const timeSinceLastUpdate = now - lastTopologyUpdateRef.current

        // Update node count for dynamic throttle calculation
        currentNodeCountRef.current = data.nodes?.length || 0
        const throttleMs = getTopologyThrottleMs(currentNodeCountRef.current)

        // If waiting for topology after context switch, update immediately
        if (waitingForTopologyAfterSwitch.current) {
          lastTopologyUpdateRef.current = now
          setTopology(data)
          finishSwitchWait()
          return
        }

        // Throttle updates: if we updated recently, queue this update
        if (timeSinceLastUpdate < throttleMs) {
          pendingTopologyRef.current = data

          // Schedule update for when throttle period ends (if not already scheduled)
          if (!throttleTimeoutRef.current) {
            const delay = throttleMs - timeSinceLastUpdate
            throttleTimeoutRef.current = window.setTimeout(() => {
              throttleTimeoutRef.current = null
              if (pendingTopologyRef.current) {
                lastTopologyUpdateRef.current = Date.now()
                currentNodeCountRef.current = pendingTopologyRef.current.nodes?.length || 0
                setTopology(pendingTopologyRef.current)
                pendingTopologyRef.current = null
              }
            }, delay)
          }
        } else {
          // Enough time has passed, update immediately
          lastTopologyUpdateRef.current = now
          pendingTopologyRef.current = null
          setTopology(data)
        }
      } catch (e) {
        console.error('Failed to parse topology:', e)
      }
    })

    listen('topology_status', (event) => {
      try {
        reading()
        applyStatus(JSON.parse(event.data) as TopologyStatus)
        finishSwitchWait()
      } catch (e) {
        console.error('Failed to parse topology_status:', e)
      }
    })

    // Handle K8s events
    listenWhileDraining('k8s_event', (event) => {
      try {
        const data = JSON.parse(event.data) as K8sEvent
        data.timestamp = Date.now()
        optionsRef.current?.onK8sEvent?.(data)
      } catch (e) {
        console.error('Failed to parse event:', e)
      }
    })

    // Handle heartbeat (just log, keeps connection alive)
    listen('heartbeat', () => {
      // Connection is alive
    })

    // Handle context switch progress events
    listen('context_switch_progress', (event) => {
      try {
        const data = JSON.parse(event.data) as { message: string }
        optionsRef.current?.onContextSwitchProgress?.(data.message)
      } catch (e) {
        console.error('Failed to parse context_switch_progress event:', e)
      }
    })

    // Handle context changed event - clear state while new data loads
    listenWhileDraining('context_changed', (event) => {
      try {
        const data = JSON.parse(event.data) as { context: string; switchId?: string }
        console.log('Context changed to:', data.context)
        // A stream opened for new parameters, or one that took over while this
        // one drains, may already hold the previous cluster's frames, which
        // would end the switch early.
        const replacing = pendingSourceRef.current !== null || draining()
        if (applyContextChange(data.context, data.switchId)) {
          if (replacing) open(false)
          else stopDrain()
        }
      } catch (e) {
        console.error('Failed to parse context_changed event:', e)
      }
    })

    // Handle deferred informer sync completion — refetch dashboard data
    listenWhileDraining('deferred_ready', () => {
      optionsRef.current?.onDeferredReady?.()
    })

    // Handle connection state events (for graceful startup)
    listen('connection_state', (event) => {
      try {
        // Every stream opens with the current state. After a handover nothing
        // was missed, which the receiver needs to know so it doesn't refetch
        // every query as it would after a reconnect.
        const handover = handedOver && !connectionStateSeen
        connectionStateSeen = true
        const payload = JSON.parse(event.data) as ConnectionState & { handoverDrain?: boolean }
        const { handoverDrain, ...data } = payload
        const drain = drainRef.current
        if (drain?.successor === es && handoverDrain) {
          drain.signalSupported = true
          finishDrainIfDone()
        }
        lastConnectionStateRef.current = data
        optionsRef.current?.onConnectionStateChange?.(data, { handover })
        liveSourceRef.current = es
      } catch (e) {
        console.error('Failed to parse connection_state event:', e)
      }
    })
  }, [applyContextChange, applyStatus, finishSwitchWait, clearPendingTopology, stopDrain, cutDrain, finishDrainIfDone])

  // A poll can beat context_changed on the stream. Only a fresh subscription
  // has a known boundary in that case: queued frames carry no cluster ID.
  const applyPolledContextChange = useCallback((context: string, switchId?: string) => {
    if (applyContextChange(context, switchId)) open(false)
  }, [applyContextChange, open])

  // Reconnect function for manual reconnection
  const reconnect = useCallback(() => {
    open(false)
  }, [open])

  // Connect on mount; close everything on unmount
  useEffect(() => {
    open(false)

    return () => {
      stopDrain()
      pendingSourceRef.current?.close()
      pendingSourceRef.current = null
      if (eventSourceRef.current) {
        eventSourceRef.current.close()
        eventSourceRef.current = null
      }
      if (reconnectTimeoutRef.current) {
        clearTimeout(reconnectTimeoutRef.current)
      }
      if (throttleTimeoutRef.current) {
        clearTimeout(throttleTimeoutRef.current)
      }
    }
  }, [open, stopDrain])

  // New parameters hand the stream over without a gap, unless the namespaces
  // change: the old stream never carried changes outside its own, so the new
  // scope's data needs the full refresh a reconnect brings.
  const openedParamsRef = useRef(streamParams)
  useEffect(() => {
    const previous = openedParamsRef.current
    if (previous === streamParams) return
    openedParamsRef.current = streamParams
    const sameScope = new URLSearchParams(previous).get('namespaces') === new URLSearchParams(streamParams).get('namespaces')
    open(sameScope)
  }, [streamParams, open])

  return {
    topology,
    topologyStatus,
    connected,
    connecting,
    reconnect,
    applyContextChange: applyPolledContextChange,
  }
}
