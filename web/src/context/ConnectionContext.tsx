import { createContext, useContext, useState, useCallback, useEffect, useMemo, useRef, ReactNode } from 'react'
import { useQuery, useMutation, useQueryClient, type QueryClient } from '@tanstack/react-query'
import { automaticRequestHeaders, getApiBase } from '../api/config'
import { readErrorBody } from '../api/httpErrors'
import { apiFetch, type SyncStatusSnapshot, type NodeDrainActivity } from '../api/client'
import { followSwitch, switchInProgress, type ContextSwitchOperation } from '../api/contextSwitch'
import { observeConnectionStatus } from '../api/connectionBinding'
import { showApiNotice } from '../components/ui/Toast'
import { ClusterConnectedContext } from './clusterConnected'

export type ConnectionStateType = 'connected' | 'disconnected' | 'connecting'

export interface ConnectionState {
  state: ConnectionStateType
  context: string
  clusterName?: string
  error?: string
  errorType?: string // config, auth, auth-rejected, auth-plugin-stuck, rbac, network, timeout, tls, unknown
  progressMessage?: string
  // When this context stopped working (RFC 3339). Set by the server while
  // disconnected; older servers never send it.
  disconnectedAt?: string
  // The connection Radar is serving (see connectionBinding.ts). Empty while a
  // switch is between connections; never sent by an in-cluster or older Radar.
  connectionId?: string
  // Set while the serving connection's API server doesn't answer Radar's
  // reachability checks (RFC 3339). The state stays 'connected' and the cache
  // keeps serving its last state. Absent: reachable, or an older Radar.
  apiUnreachableSince?: string
  // The server stopped reconnecting on its own and waits for Retry (desktop).
  autoRetryStopped?: boolean
  // Per-kind readiness while the initial informer sync runs ('connecting'
  // with informers started). Drives the progressive app shell — absent once
  // connected or before informers exist.
  syncStatus?: SyncStatusSnapshot
}

const CONNECTION_STATE_FIELDS = {
  state: true,
  context: true,
  clusterName: true,
  error: true,
  errorType: true,
  progressMessage: true,
  disconnectedAt: true,
  connectionId: true,
  apiUnreachableSince: true,
  autoRetryStopped: true,
  syncStatus: true,
} satisfies Record<keyof ConnectionState, true>

const CONNECTION_STATE_KEYS = Object.keys(CONNECTION_STATE_FIELDS) as (keyof ConnectionState)[]

function isSameConnectionState(a: ConnectionState, b: ConnectionState): boolean {
  return CONNECTION_STATE_KEYS.every((k) => a[k] === b[k])
}

interface ConnectionStatusResponse extends ConnectionState {
  // Server-side auth recovery owns the episode: suppress browser auto-retry
  // even when errorType has flipped to a non-auth value.
  contextSwitch?: ContextSwitchOperation
  authRecoveryOwed?: boolean
}

interface PolledConnectionStatus extends ConnectionStatusResponse {
  sseGenerationAtStart: number
  apiBase: string
}

interface ConnectionContextValue {
  connection: ConnectionState
  contextSwitch?: ContextSwitchOperation
  retry: () => void
  isRetrying: boolean
  updateFromSSE: (status: ConnectionState, opts?: { handover: boolean }) => void
}

class ConnectionRetryError extends Error {
  errorType?: string

  constructor(message: string, readonly status: number, errorType?: string, readonly code?: string) {
    super(message)
    this.name = 'ConnectionRetryError'
    this.errorType = errorType
  }
}

const ConnectionContext = createContext<ConnectionContextValue | null>(null)
const AUTO_RETRY_INITIAL_DELAY_MS = 10000
const AUTO_RETRY_MAX_DELAY_MS = 60000
// Failed attempts in an outage before an unattended window slows to
// AUTO_RETRY_UNATTENDED_DELAY_MS (10s + 20s + 40s + 60s + 60s ≈ 3 minutes).
const AUTO_RETRY_ATTEMPTS_BEFORE_SLOWDOWN = 5
const AUTO_RETRY_UNATTENDED_DELAY_MS = 5 * 60_000
const WAKE_RETRY_DEDUPE_MS = 2000
// Returning to the window retries at once, but no sooner than this after the
// previous attempt started: someone alt-tabbing while they fix a VPN would
// otherwise run a full reconnect on every return.
const WAKE_RETRY_MIN_GAP_MS = AUTO_RETRY_INITIAL_DELAY_MS
const CONNECTION_STATUS_FALLBACK_POLL_MS = 30000

// The context each client's capabilities answer belongs to. Callers can't tell a
// switch from a reconnect: connection.context may already name the new cluster.
const capabilitiesContext = new WeakMap<QueryClient, string>()

export function refreshQueriesAfterReconnect(queryClient: QueryClient, previousContext: string, nextContext: string) {
  queryClient.removeQueries({
    predicate: query => {
      // A context_changed frame can arrive before the operation's terminal poll.
      // Connection status is process-wide and keeps that poll alive.
      if (query.queryKey[0] === 'connection-status') return false
      if (query.queryKey[0] === 'capabilities') return false
      if (query.queryKey[0] !== 'node-drain-activity') return true
      const activity = queryClient.getQueryData<NodeDrainActivity | null>(query.queryKey)
      return activity?.contextName ? activity.contextName !== nextContext : previousContext !== nextContext
    },
  })
  // Never remove capabilities: that doesn't notify CapabilitiesProvider, which
  // would keep its permissive loading defaults. A reconnect keeps the current
  // answer until the new one arrives; another cluster's answer is dropped.
  if (capabilitiesContext.get(queryClient) === nextContext) {
    refetchCapabilities(queryClient)
  } else {
    void queryClient.resetQueries({ queryKey: ['capabilities'] })
  }
  capabilitiesContext.set(queryClient, nextContext)
  queryClient.invalidateQueries({ predicate: (q) => q.queryKey[0] !== 'capabilities' })
}

// Cancel first: invalidating a query that has no data yet joins its in-flight
// request, which would cache an answer from before the connection as fresh.
function refetchCapabilities(queryClient: QueryClient) {
  void queryClient.cancelQueries({ queryKey: ['capabilities'] })
    .then(() => queryClient.invalidateQueries({ queryKey: ['capabilities'] }))
}

export function shouldAutoRetryConnection(errorType?: string): boolean {
  // Auth-shaped failures are excluded: the server runs its own backoff
  // reconnect loop for those, and each browser retry would invoke the exec
  // credential plugin again. Manual "Retry Connection" stays available for
  // an immediate check. A settings error can't clear until Radar restarts.
  return errorType !== 'switch-stopped' && errorType !== 'config' && errorType !== 'settings' && errorType !== 'rbac' && !errorType?.startsWith('auth')
}

export function shouldApplyPolledConnection(
  currentState: ConnectionStateType,
  polledState: ConnectionStateType,
  pollSSEGeneration: number,
  currentSSEGeneration: number,
  switchingToAnotherContext = false,
): boolean {
  return pollSSEGeneration === currentSSEGeneration
    && (switchingToAnotherContext || currentState !== 'connected' || polledState !== 'connecting')
}

async function fetchConnectionStatus(sseGenerationAtStart: number): Promise<PolledConnectionStatus> {
  // apiFetch handles a 401 globally (re-auth redirect). These endpoints are
  // no longer auth-exempt, so a session that expires while the connection-
  // error screen is parked open must route through that path rather than
  // surfacing as a misleading "cannot connect to cluster" error.
  //
  // ?contexts=0: context enumeration re-reads kubeconfig files under the
  // client write lock on the server — too costly for a perpetual poll, and
  // nothing here consumes the list (ContextSwitcher has its own query).
  const base = getApiBase()
  const response = await apiFetch(`${base}/connection?contexts=0`)
  if (!response.ok) {
    throw new Error('Failed to fetch connection status')
  }
  const status = await response.json() as ConnectionStatusResponse
  return { ...status, sseGenerationAtStart, apiBase: base }
}

async function retryConnection(automatic = false): Promise<ConnectionState> {
  const base = getApiBase()
  const response = await apiFetch(`${base}/connection/retry`, {
    method: 'POST',
    headers: automatic ? automaticRequestHeaders() : undefined,
  })
  if (!response.ok) {
    const error = await readErrorBody(response) as { error?: string; errorType?: string; error_code?: string }
    throw new ConnectionRetryError(error.error || `HTTP ${response.status}`, response.status, error.errorType, error.error_code)
  }
  const result = await response.json() as ConnectionState
  observeConnectionStatus(result, base)
  return result
}

export function ConnectionProvider({ children }: { children: ReactNode }) {
  const queryClient = useQueryClient()
  const [connection, setConnection] = useState<ConnectionState>({
    state: 'connecting',
    context: '',
  })
  const [isAutoRetrying, setIsAutoRetrying] = useState(false)
  // Track whether SSE has delivered connection state so retry races prefer its
  // immediate recovery signal over an older failed request.
  const sseActiveRef = useRef(false)
  const sseGenerationRef = useRef(0)
  // Track whether we've reached 'connected' at least once. Distinguishes the
  // initial connect (bootstrap queries already fetched while 'connecting') from
  // a reconnect after a drop (cache may be stale across the gap).
  const hasConnectedRef = useRef(false)
  const autoRetryInFlightRef = useRef(false)
  const autoRetryDelayRef = useRef(AUTO_RETRY_INITIAL_DELAY_MS)
  // Attempts in the current outage; only a successful connect resets it, so a
  // manual retry's brief 'connecting' doesn't restart the count.
  const autoRetryAttemptsRef = useRef(0)
  const autoRetryContextRef = useRef('')
  const lastWakeRetryAtRef = useRef(0)
  const lastAutoRetryAtRef = useRef(0)
  const manualRetryPendingRef = useRef(false)
  // Fed by the status poll only (SSE frames don't carry the field, and must
  // not clear it): while the server's recovery loop owns the episode, browser
  // auto-retry stands down even if errorType flips to a non-auth value.
  const serverOwnsRecoveryRef = useRef(false)
  // Whether the QueryClient already held data when this provider mounted. A host
  // can share one client across cluster-scoped RadarApp mounts (see RadarApp's
  // `queryClient` prop); that client may carry another cluster's data under
  // identical keys, so a warm-at-mount cache must be fully refreshed on first
  // connect. A cold cache (standalone, or a per-cluster remount) takes the cheap
  // error-only path. Snapshot synchronously before this provider's own query
  // registers — ConnectionProvider is the outermost provider, so a fresh client
  // is genuinely empty here.
  const cacheWarmAtMountRef = useRef<boolean | null>(null)
  if (cacheWarmAtMountRef.current === null) {
    cacheWarmAtMountRef.current = queryClient.getQueryCache().getAll().length > 0
  }

  // Mirror for the poll-apply effect: it needs the current state to detect a
  // disconnected→connected transition, which a functional updater can't
  // surface without side effects inside the updater. Deliberately written
  // during render (not in an effect): when an SSE frame and a poll land in the
  // same commit, the poll effect must already see the SSE-updated state or it
  // would double-run the connected cache refresh.
  const connectionRef = useRef(connection)
  connectionRef.current = connection

  useEffect(() => {
    if (connection.context && !capabilitiesContext.has(queryClient)) {
      capabilitiesContext.set(queryClient, connection.context)
    }
  }, [connection.context, queryClient])

  // Cache refresh shared by every path that lands on 'connected'.
  const lastCacheRefreshAtRef = useRef(0)
  const refreshCachesOnConnect = useCallback(() => {
    // RBAC queries don't refetch an errored answer on mount; a fresh
    // connection is when that answer may have changed.
    queryClient.removeQueries({ queryKey: ['rbac'], predicate: query => query.state.status === 'error' })
    const firstConnect = !hasConnectedRef.current
    hasConnectedRef.current = true
    // Poll and SSE can both observe the same reconnect within moments of each
    // other (SSE always writes a connected frame on stream open); refreshing
    // twice cancels and refires every in-flight bootstrap fetch.
    if (Date.now() - lastCacheRefreshAtRef.current < 1500) {
      return
    }
    lastCacheRefreshAtRef.current = Date.now()
    // A reconnect after a drop (cache stale across the gap), or a first connect
    // onto a client that already carried data at mount (shared across clusters),
    // refreshes the whole cache. A clean first connect only needs to recover the
    // bootstrap queries that 503'd while the cluster was still 'connecting'
    // (status === 'error'); the rest already fetched fresh during 'connecting',
    // so re-fetching the whole cache there would double-load every endpoint.
    if (!firstConnect || cacheWarmAtMountRef.current) {
      queryClient.invalidateQueries({ predicate: (q) => q.queryKey[0] !== 'capabilities' })
    } else {
      // Detail responses served during the progressive shell are partial —
      // the server skips relationship computation while the topology cache
      // is unavailable — and they resolve as successes, so the error-only
      // sweep would leave an open drawer without its Related Resources
      // forever (focus refetch is globally off). Refetching the resource
      // detail keys is at most the open drawer, so it stays cheap.
      queryClient.invalidateQueries({
        predicate: (q) => q.state.status === 'error' || q.queryKey[0] === 'resource',
      })
    }
    // Capabilities answered while connecting are a restricted placeholder
    // (the server skips RBAC checks until connected), so fetch them again on
    // every connect.
    refetchCapabilities(queryClient)
  }, [queryClient])

  // Poll quickly while connecting and slowly otherwise so a dropped SSE state
  // frame cannot leave the UI stuck on stale connection state. Runs in hidden
  // tabs and catches up on focus — a parked tab is exactly where a dropped SSE
  // frame otherwise strands stale state.
  const { data, dataUpdatedAt, error: pollError } = useQuery<PolledConnectionStatus>({
    queryKey: ['connection-status'],
    queryFn: () => fetchConnectionStatus(sseGenerationRef.current),
    staleTime: 500, // Allow frequent refetches while connecting
    refetchInterval: query => switchInProgress(query.state.data?.contextSwitch) ? 1000
      : connection.state === 'connecting' ? 500 : CONNECTION_STATUS_FALLBACK_POLL_MS,
    refetchIntervalInBackground: true,
    refetchOnWindowFocus: true,
  })

  // The poll is the safety net for dropped SSE frames — if it starts failing
  // the UI may freeze on stale state, so leave a trace.
  useEffect(() => {
    if (pollError) {
      console.warn('[connection] status poll failed:', pollError)
    }
  }, [pollError])

  // Update state from query result. dataUpdatedAt is a deliberate dep:
  // structural sharing keeps `data`'s identity stable across byte-identical
  // polls, so without it a result dropped by the retry-in-flight guard below
  // would never be re-applied — a stuck error screen when SSE is down.
  useEffect(() => {
    if (!data) return
    if (data.authRecoveryOwed !== undefined) {
      serverOwnsRecoveryRef.current = data.authRecoveryOwed
    }
    // A poll resolving mid-retry would flip the UI back to the error screen
    // while the retry is still running; the retry's own result supersedes it.
    if (manualRetryPendingRef.current || autoRetryInFlightRef.current) return
    const current = connectionRef.current
    // The progressive shell renders real resource lists while still
    // 'connecting'. A query client shared across cluster mounts may hold
    // another cluster's data under identical keys — drop it before the
    // shell can show it (the 'connected' path repeats this for the
    // full-refresh case). Deliberately ahead of the SSE-generation guard:
    // live connection_state frames bump the generation and drop the poll,
    // and the shell must not spend the whole sync on another cluster's rows.
    if (current.state === 'connecting' && data.state === 'connecting' &&
        data.syncStatus && cacheWarmAtMountRef.current) {
      cacheWarmAtMountRef.current = false
      // Drop only cluster-scoped data. App chrome (auth identity, kubeconfig
      // contexts) is not another cluster's data, and purging it flips
      // authMePending back on — which holds the whole shell on the splash
      // until /auth/me refetches, delaying the first progressive paint.
      const keep = new Set(['connection-status', 'auth-me', 'contexts'])
      queryClient.removeQueries({ predicate: (q) => !keep.has(String(q.queryKey[0])) })
    }
    if (!shouldApplyPolledConnection(
      current.state,
      data.state,
      data.sseGenerationAtStart,
      sseGenerationRef.current,
      Boolean(data.context && current.context && data.context !== current.context),
    )) {
      // SSE owns the state fields, but connection_state frames don't carry
      // per-kind sync progress — merge it from the poll so the progressive
      // shell keeps ticking while still connecting.
      if (data.state === 'connecting' && data.syncStatus) {
        setConnection(prev => prev.state === 'connecting' ? { ...prev, syncStatus: data.syncStatus } : prev)
      }
      return
    }
    // Only a poll that wins over newer SSE state names the connection, or a
    // stale reply would leave the tab sending the previous cluster's ID.
    observeConnectionStatus(data, data.apiBase)
    // A background tab can miss both the SSE event and the whole operation
    // between polls. Apply the same cache and URL transition as the initiating tab.
    if (current.state === 'connected' && current.context && current.context !== data.context &&
        data.state === 'connected' && data.contextSwitch?.phase === 'succeeded' && data.contextSwitch.target === data.context) {
      followSwitch(data.contextSwitch.id)
    }
    // The API server answering again is a reconnect for the data too: what the
    // views fetched during the outage may have failed or gone stale.
    const becameConnected = data.state === 'connected' &&
      (current.state !== 'connected' || (Boolean(current.apiUnreachableSince) && !data.apiUnreachableSince))
    const nextConnection: ConnectionState = {
      state: data.state,
      context: data.context,
      clusterName: data.clusterName,
      error: data.error,
      errorType: data.errorType,
      progressMessage: data.progressMessage,
      disconnectedAt: data.disconnectedAt,
      connectionId: data.connectionId,
      apiUnreachableSince: data.apiUnreachableSince,
      autoRetryStopped: data.autoRetryStopped,
      syncStatus: data.syncStatus,
    }
    setConnection(prev => (isSameConnectionState(prev, nextConnection) ? prev : nextConnection))
    if (becameConnected) {
      refreshCachesOnConnect()
    }
  }, [data, dataUpdatedAt, refreshCachesOnConnect, queryClient])

  // Retry mutation
  const retryMutation = useMutation({
    mutationFn: () => retryConnection(),
    onMutate: () => {
      const previousConnection = connectionRef.current
      manualRetryPendingRef.current = true
      // Until SSE re-delivers state, a failed retry may report its own error
      // rather than deferring to a stale "connected"
      sseActiveRef.current = false
      // Set connecting state while retrying
      const pendingConnection: ConnectionState = {
        ...previousConnection,
        state: 'connecting',
        error: undefined,
        progressMessage: 'Connecting to cluster...',
        // A retry is a fresh attempt — per-kind progress from the previous
        // attempt would mislabel readiness until the next poll.
        syncStatus: undefined,
      }
      setConnection(prev => prev === previousConnection ? pendingConnection : prev)
      return { previousConnection, pendingConnection }
    },
    onSuccess: (result) => {
      const previousContext = connectionRef.current.context
      setConnection(result)
      if (result.state === 'connected') {
        // Keep the first-connect bookkeeping and the double-refresh window
        // honest — the SSE frame that follows must not re-invalidate.
        hasConnectedRef.current = true
        lastCacheRefreshAtRef.current = Date.now()
      }
      refreshQueriesAfterReconnect(queryClient, previousContext, result.context)
    },
    onError: (error: Error, _variables, attempt) => {
      const retryError = error as ConnectionRetryError
      if (retryError.status === 409) {
        if (attempt) setConnection(prev => prev === attempt.pendingConnection ? attempt.previousConnection : prev)
        if (retryError.code !== 'reconnect_superseded' && retryError.code !== 'switch_stopped') showApiNotice('Cluster retry unavailable', error.message, 'info')
        return
      }
      setConnection(prev => {
        if (sseActiveRef.current && prev.state === 'connected') return prev
        return {
          ...prev,
          state: 'disconnected',
          error: error.message,
          errorType: retryError.errorType || prev.errorType,
          progressMessage: undefined,
        }
      })
    },
    onSettled: () => {
      manualRetryPendingRef.current = false
      // A poll that resolved mid-retry was deliberately dropped; refetch now
      // rather than leaving the UI on the retry's outcome until the next
      // 30s tick (a failed retry against a healthy server would otherwise
      // park the error screen).
      queryClient.invalidateQueries({ queryKey: ['connection-status'] })
    },
  })
  useEffect(() => {
    manualRetryPendingRef.current = retryMutation.isPending
  }, [retryMutation.isPending])

  useEffect(() => {
    // An outage belongs to one context: switching to another starts its own
    // count and backoff, and so does connecting.
    if (connection.state === 'connected' || autoRetryContextRef.current !== connection.context) {
      autoRetryAttemptsRef.current = 0
      autoRetryDelayRef.current = AUTO_RETRY_INITIAL_DELAY_MS
      autoRetryContextRef.current = connection.context
    }
    if (connection.state !== 'disconnected' || !shouldAutoRetryConnection(connection.errorType)) {
      autoRetryDelayRef.current = AUTO_RETRY_INITIAL_DELAY_MS
      return
    }
    let stopped = false
    let retryTimeout: number | undefined

    // Nobody is looking at a hidden or unfocused window (a desktop window
    // behind others still reports visible), so after a few failures it
    // checks only every few minutes. Coming back retries at once.
    const nextDelay = () => {
      const unattended = document.visibilityState === 'hidden' || !document.hasFocus()
      return unattended && autoRetryAttemptsRef.current >= AUTO_RETRY_ATTEMPTS_BEFORE_SLOWDOWN
        ? AUTO_RETRY_UNATTENDED_DELAY_MS
        : autoRetryDelayRef.current
    }

    const attempt = () => {
      if (stopped) return
      if (manualRetryPendingRef.current || autoRetryInFlightRef.current) {
        scheduleRetry()
        return
      }
      // Checked at fire time (not arm time): the poll may have learned
      // mid-wait that the server's recovery loop owns this episode.
      if (serverOwnsRecoveryRef.current) {
        scheduleRetry()
        return
      }

      autoRetryInFlightRef.current = true
      autoRetryAttemptsRef.current += 1
      lastAutoRetryAtRef.current = Date.now()
      setIsAutoRetrying(true)
      let recovered = false
      retryConnection(true)
        .then((result) => {
          if (stopped) return
          recovered = true
          autoRetryDelayRef.current = AUTO_RETRY_INITIAL_DELAY_MS
          sseActiveRef.current = false
          const previousContext = connectionRef.current.context
          setConnection(result)
          if (result.state === 'connected') {
            hasConnectedRef.current = true
            lastCacheRefreshAtRef.current = Date.now()
          }
          refreshQueriesAfterReconnect(queryClient, previousContext, result.context)
        })
        .catch((error: Error) => {
          if (stopped) return
          const retryError = error as ConnectionRetryError
          if (retryError.status === 409) return
          setConnection(prev => {
            if (sseActiveRef.current && prev.state === 'connected') return prev
            return {
              ...prev,
              state: 'disconnected',
              error: error.message || prev.error,
              errorType: retryError.errorType || prev.errorType,
              progressMessage: undefined,
            }
          })
          autoRetryDelayRef.current = Math.min(autoRetryDelayRef.current * 2, AUTO_RETRY_MAX_DELAY_MS)
          // Keep the visible disconnected state until a retry succeeds.
        })
        .finally(() => {
          autoRetryInFlightRef.current = false
          setIsAutoRetrying(false)
          // Mirror the manual-retry onSettled: re-poll so a status update
          // dropped by the mid-retry guard isn't stranded until next tick.
          queryClient.invalidateQueries({ queryKey: ['connection-status'] })
          if (!stopped && !recovered) {
            scheduleRetry()
          }
        })
    }

    const scheduleRetry = () => {
      retryTimeout = window.setTimeout(attempt, nextDelay())
    }

    // Returning to the window or regaining the network retries now, silently.
    // focus and visibilitychange often fire together, so one wake per moment.
    // The network coming back counts even in a background window.
    const wake = (event: Event) => {
      if (stopped) return
      if (event.type !== 'online' && document.visibilityState === 'hidden') return
      const now = Date.now()
      if (now - lastWakeRetryAtRef.current < WAKE_RETRY_DEDUPE_MS) return
      // The network coming back is worth an attempt right away; a focus or
      // visibility change only once the previous attempt is old enough.
      if (event.type !== 'online' && now - lastAutoRetryAtRef.current < WAKE_RETRY_MIN_GAP_MS) return
      lastWakeRetryAtRef.current = now
      if (manualRetryPendingRef.current || autoRetryInFlightRef.current || serverOwnsRecoveryRef.current) return
      if (retryTimeout !== undefined) {
        window.clearTimeout(retryTimeout)
      }
      autoRetryDelayRef.current = AUTO_RETRY_INITIAL_DELAY_MS
      attempt()
    }
    window.addEventListener('focus', wake)
    window.addEventListener('online', wake)
    document.addEventListener('visibilitychange', wake)

    scheduleRetry()

    return () => {
      stopped = true
      if (retryTimeout !== undefined) {
        window.clearTimeout(retryTimeout)
      }
      window.removeEventListener('focus', wake)
      window.removeEventListener('online', wake)
      document.removeEventListener('visibilitychange', wake)
    }
  }, [connection.context, connection.errorType, connection.state, queryClient])

  const { isPending: retryPending, mutate: mutateRetry } = retryMutation
  const retry = useCallback(() => {
    if (retryPending || autoRetryInFlightRef.current) return
    manualRetryPendingRef.current = true
    mutateRetry()
  }, [retryPending, mutateRetry])

  // Handler for SSE connection_state events
  const updateFromSSE = useCallback((status: ConnectionState, opts?: { handover: boolean }) => {
    // Feed the retry-race guards: a live SSE stream means retry failures must
    // not clobber a recovery it already delivered. The generation bump lets
    // in-flight polls detect they raced this frame.
    sseActiveRef.current = true
    sseGenerationRef.current += 1
    observeConnectionStatus(status)
    const previous = connectionRef.current
    const previousState = previous.state
    setConnection(prev => {
      // Don't transition back to 'connecting' from 'connected'. This happens when the
      // pod restarts and the SSE reconnects while the new pod's K8s cache is still
      // syncing. Hiding the main content here causes a flash — keep the 'connected'
      // state and wait for either 'connected' (sync done) or 'disconnected' (failure).
      // (shouldApplyPolledConnection encodes the same suppression for the poll path.)
      if (prev.state === 'connected' && status.state === 'connecting' && (!status.context || status.context === prev.context)) {
        return prev
      }
      // connection_state frames don't carry per-kind sync progress — keep the
      // last polled snapshot while still connecting, or each SSE progress
      // frame would flicker the progressive shell back to the splash.
      if (status.state === 'connecting' && !status.syncStatus && prev.state === 'connecting') {
        const merged = { ...status, syncStatus: prev.syncStatus }
        return isSameConnectionState(prev, merged) ? prev : merged
      }
      return isSameConnectionState(prev, status) ? prev : status
    })

    // A frame that only says the API server stopped answering is not a
    // reconnect: refetching now would just fail against the dead endpoint.
    const onlyLostReachability = status.state === 'connected' && Boolean(status.apiUnreachableSince) && previousState === 'connected'
    // Neither is a stream replaced for new parameters while connected to the
    // same, reachable connection: the old stream delivered until the new one
    // started, so nothing was missed.
    const handedOver = Boolean(opts?.handover) && status.state === 'connected' && previousState === 'connected'
      && status.context === previous.context && status.connectionId === previous.connectionId && !previous.apiUnreachableSince
    if (status.state === 'connected' && !onlyLostReachability && !handedOver) {
      refreshCachesOnConnect()
    }
  }, [refreshCachesOnConnect])

  // Connection state may come from a newer SSE frame or still be applying this
  // poll. Consume the terminal switch result alongside the matching connection.
  const polledSwitch = data?.contextSwitch
  const switchMatchesConnection = data?.state === connection.state && data?.context === connection.context
  const contextSwitch = switchInProgress(polledSwitch) || switchMatchesConnection ? polledSwitch : undefined
  const isRetrying = retryPending || isAutoRetrying
  const value = useMemo<ConnectionContextValue>(
    () => ({
      connection,
      contextSwitch,
      retry,
      isRetrying,
      updateFromSSE,
    }),
    [connection, contextSwitch, retry, isRetrying, updateFromSSE],
  )

  return (
    <ConnectionContext.Provider value={value}>
      <ClusterConnectedContext.Provider value={connection.state === 'connected'}>
        {children}
      </ClusterConnectedContext.Provider>
    </ConnectionContext.Provider>
  )
}

export function useOptionalConnection() {
  return useContext(ConnectionContext)
}

export function useConnection() {
  const context = useContext(ConnectionContext)
  if (!context) {
    throw new Error('useConnection must be used within ConnectionProvider')
  }
  return context
}
