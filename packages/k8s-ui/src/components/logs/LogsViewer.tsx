import { useState, useEffect, useCallback, useMemo, useRef } from 'react'
import { parseLogLine, parseLogRange } from '../../utils/log-format'
import { triggerDownload } from '../../utils/download'
import { useLogBuffer } from './useLogBuffer'
import { useLogStream } from './useLogStream'
import { ContainerSelect, DEFAULT_LOG_LINE_OPTIONS, LogRangeSelect } from './LogToolbarSelects'
import { useTimeRangeCap } from './useTimeRangeCap'
import { LogCore } from './LogCore'
import type { LogExportPayload } from '../../utils/log-export'
import type { LogPalette } from './log-palette'
import { Tooltip } from '../ui/Tooltip'
import { useToast } from '../ui/Toast'
import { AlertTriangle } from 'lucide-react'
import { toneTextClass } from '../ui/status-tone'
import type { LogsRunRequest } from '../../types'

export interface LogsFetchParams {
  container: string
  tailLines?: number
  sinceSeconds?: number
  previous?: boolean
}

export interface LogsViewerProps {
  namespace: string
  podName: string
  containers: string[]
  initialContainer?: string
  /** Which of `containers` are init containers, labelled in the selector. */
  initContainers?: string[]
  /** Containers known from Pod status to have an earlier run (restartCount > 0 or lastState.terminated). */
  restartedContainers?: string[]
  /** When true, opens on the previous container run snapshot instead of starting a live stream. */
  initialPrevious?: boolean
  /** Targeted container + run switch request (reused dock tabs / repeated clicks). */
  runRequest?: LogsRunRequest
  /** Called to fetch logs. Return value is { [containerName]: rawLogText } */
  fetchLogs: (params: LogsFetchParams) => Promise<{ [container: string]: string }>
  /** If provided, the stream button is enabled. Called to open an SSE connection. */
  createStream?: (params: Omit<LogsFetchParams, 'previous'>) => EventSource
  /** Override the download mechanism (e.g. for desktop apps where blob URLs fail). */
  overrideDownload?: (content: string, mime: string, filename: string) => void
  /** Pin the logs container to dark (true) or light (false) and hide the toggle */
  forceDark?: boolean
  /** Palette used until the user toggles it, e.g. the app theme (default: true) */
  defaultDark?: boolean
  /**
   * Open the stream automatically on mount (and on container switch) instead of
   * loading a static snapshot. The user can still Stop, and a manual Stop is not
   * re-armed. Requires `createStream`. Default: false.
   */
  autoStream?: boolean
}

// How long a live stream on a restarted container may stay connected with zero
// lines before probing the previous run (covers silent-after-restart and
// CrashLoopBackOff backoff waits while avoiding flashes when lines arrive).
export const LIVE_EMPTY_FALLBACK_DELAY_MS = 1500
const POD_MAX_TAIL_LINES = Math.max(...DEFAULT_LOG_LINE_OPTIONS)

// Kubernetes' answers that there are no logs to show, such as "no earlier run".
// They describe the pod, not a failure in Radar, so they are shown like an
// empty pane rather than as an error.
const CLUSTER_ANSWER_CODES = new Set(['no_previous_run', 'logs_unavailable', 'container_not_started'])

function isClusterAnswerCode(code: unknown): boolean {
  return typeof code === 'string' && CLUSTER_ANSWER_CODES.has(code)
}

function errorCodeOf(err: unknown): string | null {
  if (!(err instanceof Error) || !('data' in err)) return null
  const { data } = err
  if (typeof data !== 'object' || data === null || !('error_code' in data)) return null
  return typeof data.error_code === 'string' ? data.error_code : null
}

function isAuthError(err: unknown): boolean {
  const status = (err as { status?: unknown } | null)?.status
  return status === 401 || status === 403
}

function clusterAnswerOf(err: unknown): string | null {
  const code = errorCodeOf(err)
  return code && isClusterAnswerCode(code) && err instanceof Error ? err.message : null
}

function parseContainerLogs(data: { [container: string]: string }, container: string) {
  const logText = data[container] ?? Object.values(data)[0] ?? ''
  return logText.split('\n').filter(Boolean).map(line => {
    const { timestamp, content } = parseLogLine(line)
    return { timestamp, content, container }
  })
}

// Keyed by pod: everything the viewer remembers (the container, Previous, the
// auto-start latch, a manual Stop) belongs to one pod, and a host that swaps
// the pod without remounting would carry it over to the next one.
export function LogsViewer(props: LogsViewerProps) {
  return <PodLogsViewer key={`${props.namespace}/${props.podName}`} {...props} />
}

function PodLogsViewer({
  namespace: _namespace,
  podName,
  containers,
  initialContainer,
  initContainers,
  restartedContainers,
  initialPrevious = false,
  runRequest,
  fetchLogs,
  createStream,
  overrideDownload,
  forceDark,
  defaultDark,
  autoStream = false,
}: LogsViewerProps) {
  const startPrevious = Boolean(runRequest ? runRequest.previous : initialPrevious)
  const [selectedContainer, setSelectedContainer] = useState(
    (runRequest?.container && containers.includes(runRequest.container) ? runRequest.container : undefined) ||
    initialContainer ||
    containers[0] ||
    '',
  )
  // When the list arrives after mount (the pod was still loading) or no longer
  // has the selected container, open the preferred one, else the first.
  useEffect(() => {
    if (containers.length === 0 || containers.includes(selectedContainer)) return
    setSelectedContainer(initialContainer && containers.includes(initialContainer) ? initialContainer : containers[0])
  }, [containers, initialContainer, selectedContainer])
  const initContainerSet = useMemo(() => new Set(initContainers), [initContainers])
  const restartedKey = useMemo(
    () => (restartedContainers ? [...restartedContainers].sort().join('\0') : ''),
    [restartedContainers],
  )
  const restartedContainerSet = useMemo(
    () => new Set(restartedKey ? restartedKey.split('\0') : []),
    [restartedKey],
  )
  const [isLoading, setIsLoading] = useState(false)
  const [fetchError, setFetchError] = useState<string | null>(null)
  const [emptyMessage, setEmptyMessage] = useState<string | null>(null)
  const [logRange, setLogRange] = useState('500')
  const [showPrevious, setShowPrevious] = useState(startPrevious)
  // True only when Previous was turned on automatically because a restarted
  // container's current run had no output.
  const [autoPrevious, setAutoPrevious] = useState(false)
  // True when autoPrevious paused an active live stream (vs an ended stream or snapshot).
  const [autoPreviousPausedStream, setAutoPreviousPausedStream] = useState(false)
  // True when the current stream's `connected` event reported an earlier run
  // (re-arms the live-empty grace timer for callers like Dock that omit restartedContainers).
  const [serverHasPrevRun, setServerHasPrevRun] = useState(false)
  // Containers the server reported as having an earlier run on this pod,
  // retained across Refresh and range changes for callers like Dock.
  const serverHasPrevContainersRef = useRef<Set<string>>(new Set())
  // What an open stream says it is waiting for, e.g. a container to start.
  const [streamNotice, setStreamNotice] = useState<string | null>(null)
  const { showError, showSuccess } = useToast()

  const { tailLines, sinceSeconds } = parseLogRange(logRange, POD_MAX_TAIL_LINES)
  const { entries, isFollowing, pendingLineCount, retainedLineCount, missingLineCount, getRetainedEntries, setFollowing, append, set, clear } = useLogBuffer()
  const willAutoStream = autoStream && !!createStream
  const { isStreaming, streamError, streamErrorCode, connecting, streamOpenRef, startStreaming, stopStreaming } = useLogStream(willAutoStream)
  const { notice: getRangeCapNotice, reset: resetRangeCap, startLive: startLiveRangeCap, recordLiveLine: recordRangeCapLine, checkSnapshot: checkSnapshotRangeCap } = useTimeRangeCap(POD_MAX_TAIL_LINES)
  const rangeCapNotice = getRangeCapNotice()
  const selectionKey = JSON.stringify([_namespace, podName, selectedContainer, logRange])
  // Identify the selection that supplied the buffered snapshot or stream.
  const bufferSelectionRef = useRef<{ key: string; previous: boolean } | null>(null)
  const logRangeRef = useRef(logRange)
  logRangeRef.current = logRange

  // Tracks the container we've already auto-started for, so re-renders don't
  // re-open the stream, and a container switch arms a fresh auto-start.
  const autoStartedForRef = useRef<string | null>(null)
  // Once the user explicitly Stops (or opens directly in Previous mode), don't
  // auto-resume live streaming until they start a stream or request current run.
  const userStoppedRef = useRef(startPrevious)
  const lastRunRequestNonceRef = useRef<number | undefined>(runRequest?.nonce)
  // Set when starting a stream unticks Previous (or auto-fallback ticks it), so
  // that state flip does not also trigger a redundant snapshot load.
  const skipSnapshotRef = useRef(false)
  // Numbers each snapshot load; a load superseded by a newer one or by a
  // stream start must not write over what replaced it.
  const loadSeqRef = useRef(0)
  // Containers where the user explicitly dismissed auto-previous (clicked
  // "Show current run" or toggled Previous manually). Reset on pod change via key.
  const userDismissedRef = useRef<Set<string>>(new Set())
  // Selection keys ([namespace, podName, container, logRange]) where a previous-run
  // probe already completed with empty output or a cluster answer.
  const probeAttemptedKeyRef = useRef<Set<string>>(new Set())
  // Tracks whether the current live stream emitted at least one log line before
  // ending — checked synchronously on `end` because useLogBuffer batches appends.
  const streamReceivedLinesRef = useRef(false)
  // True when a live stream ended cleanly (not connection_closed) with 0 lines
  // before restartedContainers arrived, so late-arriving pod status can trigger fallback.
  const streamEndedEmptyRef = useRef(false)
  // Grace timer armed while a live stream on a restarted container stays empty.
  const liveEmptyTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  // Tracks an in-flight live-empty probe by loadSeqRef value so a concurrent
  // EOF/error on the SAME stream reuses it, while a restarted stream never
  // attaches to a superseded probe.
  const liveProbeSeqRef = useRef<number | null>(null)
  const liveProbePromotedRef = useRef(false)
  const clearLiveEmptyTimer = useCallback(() => {
    if (liveEmptyTimerRef.current !== null) {
      clearTimeout(liveEmptyTimerRef.current)
      liveEmptyTimerRef.current = null
    }
  }, [])
  useEffect(() => () => clearLiveEmptyTimer(), [clearLiveEmptyTimer])

  // Snapshot of inputs read by async stream/timer callbacks.
  const fallbackCtxRef = useRef({
    fetchLogs,
    tailLines,
    sinceSeconds,
    restartedContainerSet,
    selectionKey,
    set,
    stopStreaming,
    checkSnapshotRangeCap,
    resetRangeCap,
  })
  useEffect(() => {
    fallbackCtxRef.current = {
      fetchLogs,
      tailLines,
      sinceSeconds,
      restartedContainerSet,
      selectionKey,
      set,
      stopStreaming,
      checkSnapshotRangeCap,
      resetRangeCap,
    }
  }, [fetchLogs, tailLines, sinceSeconds, restartedContainerSet, selectionKey, set, stopStreaming, checkSnapshotRangeCap, resetRangeCap])

  type ProbeMode = 'snapshot' | 'stream-end' | 'live'
  type ProbeOutcome = 'shown' | 'empty' | 'stale' | 'error'

  const probePreviousRun = useCallback(async ({
    mode,
    container,
    seq: existingSeq,
    tailLines: tailLinesOverride,
    sinceSeconds: sinceSecondsOverride,
    selectionKey: selectionKeyOverride,
  }: {
    mode: ProbeMode
    container: string
    seq?: number
    tailLines?: number
    sinceSeconds?: number
    selectionKey?: string
  }): Promise<ProbeOutcome> => {
    const ctx = fallbackCtxRef.current
    const key = selectionKeyOverride ?? ctx.selectionKey
    const effectiveTail = tailLinesOverride ?? ctx.tailLines
    const effectiveSince = sinceSecondsOverride !== undefined ? sinceSecondsOverride : ctx.sinceSeconds
    const seq = existingSeq ?? ++loadSeqRef.current
    if (mode === 'stream-end') {
      setIsLoading(true)
      setFetchError(null)
    }
    if (mode === 'live') {
      liveProbeSeqRef.current = seq
      liveProbePromotedRef.current = false
    }
    try {
      const prevData = await ctx.fetchLogs({
        container,
        tailLines: effectiveTail,
        sinceSeconds: effectiveSince,
        previous: true,
      })
      if (seq !== loadSeqRef.current) return 'stale'
      if (mode === 'live' && (streamReceivedLinesRef.current || (!streamOpenRef.current && !liveProbePromotedRef.current))) {
        return 'stale'
      }
      const prevParsed = parseContainerLogs(prevData, container)
      if (prevParsed.length > 0) {
        const pausedActiveStream = mode === 'live' && !liveProbePromotedRef.current
        ctx.stopStreaming()
        skipSnapshotRef.current = true
        bufferSelectionRef.current = { key, previous: true }
        ctx.checkSnapshotRangeCap(effectiveSince !== undefined, prevParsed)
        ctx.set(prevParsed)
        setEmptyMessage(null)
        setFetchError(null)
        setStreamNotice(null)
        setShowPrevious(true)
        setAutoPrevious(true)
        setAutoPreviousPausedStream(pausedActiveStream)
        return 'shown'
      }
      probeAttemptedKeyRef.current.add(key)
      return 'empty'
    } catch (err) {
      if (seq !== loadSeqRef.current) return 'stale'
      if (mode === 'live' && (streamReceivedLinesRef.current || (!streamOpenRef.current && !liveProbePromotedRef.current))) {
        return 'stale'
      }
      if (clusterAnswerOf(err)) {
        probeAttemptedKeyRef.current.add(key)
        return 'empty'
      }
      console.error('Failed to fetch previous logs:', err)
      if (isAuthError(err)) {
        ctx.resetRangeCap()
        ctx.set([])
      }
      if (mode !== 'live' || liveProbePromotedRef.current) {
        setFetchError(err instanceof Error ? err.message : 'Failed to fetch logs')
      }
      return 'error'
    } finally {
      const wasPromoted = mode === 'live' && liveProbeSeqRef.current === seq && liveProbePromotedRef.current
      if (mode === 'live' && liveProbeSeqRef.current === seq) {
        liveProbeSeqRef.current = null
        liveProbePromotedRef.current = false
      }
      if ((mode === 'stream-end' || wasPromoted) && seq === loadSeqRef.current) setIsLoading(false)
    }
  }, [])

  const probePreviousRunRef = useRef(probePreviousRun)
  useEffect(() => { probePreviousRunRef.current = probePreviousRun }, [probePreviousRun])

  const loadLogs = useCallback(async (override?: { container?: string; previous?: boolean; range?: string }) => {
    const targetContainer = override?.container ?? selectedContainer
    if (!targetContainer) return
    const targetPrevious = override?.previous ?? showPrevious
    const targetRange = override?.range ?? logRange
    const { tailLines: targetTail, sinceSeconds: targetSince } = parseLogRange(targetRange, POD_MAX_TAIL_LINES)
    const targetSelectionKey = JSON.stringify([_namespace, podName, targetContainer, targetRange])
    clearLiveEmptyTimer()
    streamEndedEmptyRef.current = false
    const seq = ++loadSeqRef.current
    // The snapshot now owns the pane, so an ended stream's answer or failure
    // must not outlive it. A stream still open or opening is left alone.
    if (!streamOpenRef.current) stopStreaming()
    setIsLoading(true)
    setFetchError(null)
    setEmptyMessage(null)
    setStreamNotice(null)
    try {
      const data = await fetchLogs({ container: targetContainer, tailLines: targetTail, sinceSeconds: targetSince, previous: targetPrevious })
      if (seq !== loadSeqRef.current) return
      const parsed = parseContainerLogs(data, targetContainer)
      const containerHasEarlierRun =
        fallbackCtxRef.current.restartedContainerSet.has(targetContainer) ||
        serverHasPrevContainersRef.current.has(targetContainer)
      if (
        parsed.length === 0 &&
        !targetPrevious &&
        targetSince === undefined &&
        containerHasEarlierRun &&
        !userDismissedRef.current.has(targetContainer) &&
        !probeAttemptedKeyRef.current.has(targetSelectionKey)
      ) {
        const outcome = await probePreviousRun({
          mode: 'snapshot',
          container: targetContainer,
          seq,
          tailLines: targetTail,
          sinceSeconds: targetSince,
          selectionKey: targetSelectionKey,
        })
        if (outcome === 'shown' || outcome === 'stale') return
        if (outcome === 'error') {
          // Current-run fetch succeeded empty; replace any prior container's
          // buffered lines so a failed probe never leaves stale logs on screen.
          bufferSelectionRef.current = { key: targetSelectionKey, previous: targetPrevious }
          resetRangeCap()
          set(parsed)
          return
        }
      }
      bufferSelectionRef.current = { key: targetSelectionKey, previous: targetPrevious }
      checkSnapshotRangeCap(targetSince !== undefined, parsed)
      set(parsed)
    } catch (err) {
      if (seq !== loadSeqRef.current) return
      const answer = clusterAnswerOf(err)
      if (answer) {
        const code = errorCodeOf(err)
        const containerHasEarlierRun =
          fallbackCtxRef.current.restartedContainerSet.has(targetContainer) ||
          serverHasPrevContainersRef.current.has(targetContainer)
        if (
          (code === 'logs_unavailable' || code === 'container_not_started') &&
          !targetPrevious &&
          targetSince === undefined &&
          containerHasEarlierRun &&
          !userDismissedRef.current.has(targetContainer) &&
          !probeAttemptedKeyRef.current.has(targetSelectionKey)
        ) {
          const outcome = await probePreviousRun({
          mode: 'snapshot',
          container: targetContainer,
          seq,
          tailLines: targetTail,
          sinceSeconds: targetSince,
          selectionKey: targetSelectionKey,
        })
          if (outcome === 'shown' || outcome === 'stale') return
          if (outcome === 'error') {
            if (bufferSelectionRef.current?.key !== targetSelectionKey || bufferSelectionRef.current.previous !== targetPrevious) {
              resetRangeCap()
              set([])
            }
            return
          }
        }
        resetRangeCap()
        set([])
        setEmptyMessage(answer)
        return
      }
      console.error('Failed to fetch logs:', err)
      if (isAuthError(err) || bufferSelectionRef.current?.key !== targetSelectionKey || bufferSelectionRef.current.previous !== targetPrevious) {
        resetRangeCap()
        set([])
      }
      setFetchError(err instanceof Error ? err.message : 'Failed to fetch logs')
    } finally {
      if (seq === loadSeqRef.current) setIsLoading(false)
    }
  }, [_namespace, podName, selectedContainer, logRange, showPrevious, fetchLogs, set, stopStreaming, clearLiveEmptyTimer, probePreviousRun, checkSnapshotRangeCap, resetRangeCap])

  const handleRefresh = useCallback(async () => {
    if (!selectedContainer) return
    // Any explicit Refresh clears a prior empty-probe marker so a subsequent
    // restart with new previous logs can be discovered on refresh.
    probeAttemptedKeyRef.current.delete(selectionKey)
    if (!autoPrevious || !showPrevious) {
      await loadLogs()
      return
    }
    // While in auto-previous mode, Refresh re-checks the current run first so
    // the user returns to current snapshot output once it appears.
    clearLiveEmptyTimer()
    streamEndedEmptyRef.current = false
    const seq = ++loadSeqRef.current
    if (!streamOpenRef.current) stopStreaming()
    setIsLoading(true)
    setFetchError(null)
    setEmptyMessage(null)
    setStreamNotice(null)
    try {
      let currentParsed: ReturnType<typeof parseContainerLogs> = []
      try {
        const currentData = await fetchLogs({ container: selectedContainer, tailLines, sinceSeconds, previous: false })
        if (seq !== loadSeqRef.current) return
        currentParsed = parseContainerLogs(currentData, selectedContainer)
      } catch (err) {
        if (seq !== loadSeqRef.current) return
        const code = errorCodeOf(err)
        if (code !== 'logs_unavailable' && code !== 'container_not_started') {
          throw err
        }
      }
      if (currentParsed.length > 0) {
        skipSnapshotRef.current = true
        bufferSelectionRef.current = { key: selectionKey, previous: false }
        checkSnapshotRangeCap(sinceSeconds !== undefined, currentParsed)
        set(currentParsed)
        setShowPrevious(false)
        setAutoPrevious(false)
        return
      }
      const prevData = await fetchLogs({ container: selectedContainer, tailLines, sinceSeconds, previous: true })
      if (seq !== loadSeqRef.current) return
      const prevParsed = parseContainerLogs(prevData, selectedContainer)
      bufferSelectionRef.current = { key: selectionKey, previous: true }
      checkSnapshotRangeCap(sinceSeconds !== undefined, prevParsed)
      set(prevParsed)
    } catch (err) {
      if (seq !== loadSeqRef.current) return
      const answer = clusterAnswerOf(err)
      if (answer) {
        resetRangeCap()
        set([])
        setEmptyMessage(answer)
        return
      }
      console.error('Failed to fetch logs:', err)
      if (isAuthError(err)) {
        resetRangeCap()
        set([])
      }
      setFetchError(err instanceof Error ? err.message : 'Failed to fetch logs')
    } finally {
      if (seq === loadSeqRef.current) setIsLoading(false)
    }
  }, [selectedContainer, autoPrevious, showPrevious, loadLogs, clearLiveEmptyTimer, selectionKey, stopStreaming, fetchLogs, tailLines, sinceSeconds, set, checkSnapshotRangeCap, resetRangeCap])

  useEffect(() => { stopStreaming() }, [selectedContainer, createStream, stopStreaming])

  // If auto-stream turns off while a stream is open (e.g. the pod went
  // terminal), stop following so live appends don't race the snapshot.
  const prevWillAutoStreamRef = useRef(willAutoStream)
  useEffect(() => {
    if (prevWillAutoStreamRef.current && !willAutoStream && streamOpenRef.current) stopStreaming()
    prevWillAutoStreamRef.current = willAutoStream
  }, [willAutoStream, stopStreaming])

  // When auto-streaming the stream supplies the initial tail, so the static
  // snapshot fetch is skipped to avoid a redundant request and a flash of
  // snapshot content before the stream takes over. If the user has Stopped we
  // won't auto-start, so fall back to the snapshot — otherwise a container
  // switch would keep showing the previous container's lines. Once the stream
  // has ended by itself, Previous and the range load a snapshot too.
  useEffect(() => {
    if (skipSnapshotRef.current) {
      skipSnapshotRef.current = false
      return
    }
    const willAutoStartCurrent = willAutoStream && !userStoppedRef.current && autoStartedForRef.current !== selectedContainer
    if (!streamOpenRef.current && !willAutoStartCurrent) loadLogs()
  }, [loadLogs, willAutoStream, selectedContainer])

  const openStream = useCallback((range: string) => {
    if (!createStream) return
    const { tailLines: streamTailLines, sinceSeconds: streamSinceSeconds } = parseLogRange(range, POD_MAX_TAIL_LINES)
    const streamSelectionKey = JSON.stringify([_namespace, podName, selectedContainer, range])
    // The stream always shows the current run, so starting one leaves the
    // Previous view without loading a snapshot over the stream.
    setShowPrevious(previous => {
      if (previous) skipSnapshotRef.current = true
      return false
    })
    setAutoPrevious(false)
    setAutoPreviousPausedStream(false)
    setServerHasPrevRun(false)
    clearLiveEmptyTimer()
    loadSeqRef.current++
    streamReceivedLinesRef.current = false
    streamEndedEmptyRef.current = false
    setIsLoading(false)
    setFetchError(null)
    setEmptyMessage(null)
    setStreamNotice(null)
    // The stream replays the last N lines (TailLines + Follow); clear first so
    // they don't duplicate lines already in the buffer (the snapshot on the
    // manual path, or an earlier stream on restart).
    clear()
    startLiveRangeCap(streamSinceSeconds !== undefined)
    bufferSelectionRef.current = { key: streamSelectionKey, previous: false }
    startStreaming(
      () => createStream({ container: selectedContainer, tailLines: streamTailLines, sinceSeconds: streamSinceSeconds }),
      {
        onConnected: (data: unknown) => {
          const hasPrev = typeof data === 'object' && data !== null && 'hasPreviousRun' in data && data.hasPreviousRun === true
          if (hasPrev) serverHasPrevContainersRef.current.add(selectedContainer)
          setServerHasPrevRun(hasPrev)
        },
        onLog: (data: any) => {
          clearLiveEmptyTimer()
          streamReceivedLinesRef.current = true
          streamEndedEmptyRef.current = false
          const container = data.container || selectedContainer
          recordRangeCapLine(podName, container, data.timestamp || '')
          append({
            timestamp: data.timestamp || '',
            content: data.content || '',
            container,
          })
        },
        onNotice: (data: unknown) => {
          const notice = typeof data === 'object' && data !== null && 'notice' in data && typeof data.notice === 'string' ? data.notice : ''
          setStreamNotice(notice || null)
        },
        onError: (code: string | null, data: Record<string, unknown> | null) => {
          clearLiveEmptyTimer()
          if (data?.podReplaced === true) {
            serverHasPrevContainersRef.current.clear()
            setServerHasPrevRun(false)
            loadSeqRef.current++
            return
          }
          if (data?.hasPreviousRun === true) {
            serverHasPrevContainersRef.current.add(selectedContainer)
          }
          if (code !== 'logs_unavailable' || streamReceivedLinesRef.current || streamSinceSeconds !== undefined) return
          const ctx = fallbackCtxRef.current
          if (userDismissedRef.current.has(selectedContainer) || probeAttemptedKeyRef.current.has(streamSelectionKey)) {
            return
          }
          const knownPrev =
            data?.hasPreviousRun === true ||
            serverHasPrevContainersRef.current.has(selectedContainer) ||
            ctx.restartedContainerSet.has(selectedContainer)
          if (!knownPrev) {
            streamEndedEmptyRef.current = true
            return
          }
          streamEndedEmptyRef.current = false
          if (liveProbeSeqRef.current !== null && liveProbeSeqRef.current === loadSeqRef.current) {
            liveProbePromotedRef.current = true
            setIsLoading(true)
            return
          }
          void probePreviousRunRef.current({ mode: 'stream-end', container: selectedContainer })
        },
        onEnd: (data: unknown) => {
          clearLiveEmptyTimer()
          const reason = typeof data === 'object' && data !== null && 'reason' in data && typeof data.reason === 'string' ? data.reason : ''
          const podReplaced = typeof data === 'object' && data !== null && 'podReplaced' in data && data.podReplaced === true
          if (podReplaced) {
            serverHasPrevContainersRef.current.clear()
            setServerHasPrevRun(false)
            loadSeqRef.current++
            return
          }
          const serverHasPrev = typeof data === 'object' && data !== null && 'hasPreviousRun' in data && data.hasPreviousRun === true
          if (serverHasPrev) {
            serverHasPrevContainersRef.current.add(selectedContainer)
          }
          if (streamReceivedLinesRef.current || streamSinceSeconds !== undefined) return
          if (reason === 'connection_closed') {
            loadSeqRef.current++
            return
          }
          const ctx = fallbackCtxRef.current
          if (userDismissedRef.current.has(selectedContainer) || probeAttemptedKeyRef.current.has(streamSelectionKey)) {
            return
          }
          if (!serverHasPrev && !serverHasPrevContainersRef.current.has(selectedContainer) && !ctx.restartedContainerSet.has(selectedContainer)) {
            streamEndedEmptyRef.current = true
            return
          }
          streamEndedEmptyRef.current = false
          if (liveProbeSeqRef.current !== null && liveProbeSeqRef.current === loadSeqRef.current) {
            liveProbePromotedRef.current = true
            setIsLoading(true)
            return
          }
          void probePreviousRunRef.current({ mode: 'stream-end', container: selectedContainer })
        },
      },
      'Log stream connection failed',
    )
  }, [createStream, startStreaming, _namespace, podName, selectedContainer, append, clear, clearLiveEmptyTimer, startLiveRangeCap, recordRangeCapLine])

  const openStreamRef = useRef(openStream)
  openStreamRef.current = openStream

  const handleStartStreaming = useCallback(() => openStream(logRangeRef.current), [openStream])

  const handleManualStartStreaming = useCallback(() => {
    userStoppedRef.current = false
    autoStartedForRef.current = selectedContainer
    if (autoPrevious) {
      userDismissedRef.current.add(selectedContainer)
    }
    handleStartStreaming()
  }, [autoPrevious, selectedContainer, handleStartStreaming])

  const handleRangeChange = useCallback((nextRange: string) => {
    if (nextRange === logRange) return
    setLogRange(nextRange)
    if (streamOpenRef.current) openStream(nextRange)
  }, [logRange, openStream])

  // Arm a short grace timer when a live stream stays open with zero lines on a
  // restarted container (e.g. silent after restart or waiting in CrashLoopBackOff),
  // and handle late-arriving restartedContainers after an empty stream end.
  // Skip for time ranges where empty only means nothing was logged in that window.
  const hasKnownPreviousRun = restartedContainerSet.has(selectedContainer) || serverHasPrevRun
  useEffect(() => {
    clearLiveEmptyTimer()
    if (
      !selectedContainer ||
      showPrevious ||
      sinceSeconds !== undefined ||
      streamReceivedLinesRef.current ||
      !hasKnownPreviousRun ||
      userDismissedRef.current.has(selectedContainer) ||
      probeAttemptedKeyRef.current.has(selectionKey)
    ) {
      return
    }
    if (isStreaming && !connecting) {
      liveEmptyTimerRef.current = setTimeout(() => {
        liveEmptyTimerRef.current = null
        if (streamReceivedLinesRef.current || !streamOpenRef.current) return
        void probePreviousRunRef.current({ mode: 'live', container: selectedContainer })
      }, LIVE_EMPTY_FALLBACK_DELAY_MS)
      return () => clearLiveEmptyTimer()
    }
    if (streamEndedEmptyRef.current && !isStreaming && !connecting && !isLoading && entries.length === 0) {
      streamEndedEmptyRef.current = false
      void probePreviousRunRef.current({ mode: 'stream-end', container: selectedContainer })
    }
  }, [
    selectedContainer,
    showPrevious,
    sinceSeconds,
    hasKnownPreviousRun,
    selectionKey,
    isStreaming,
    connecting,
    isLoading,
    entries.length,
    clearLiveEmptyTimer,
  ])

  const handleStopStreaming = useCallback(() => {
    userStoppedRef.current = true
    clearLiveEmptyTimer()
    setStreamNotice(null)
    stopStreaming()
  }, [stopStreaming, clearLiveEmptyTimer])

  const handleClear = useCallback(() => {
    clear()
    resetRangeCap()
  }, [clear, resetRangeCap])

  const handleContainerChange = useCallback((next: string) => {
    clearLiveEmptyTimer()
    streamEndedEmptyRef.current = false
    setServerHasPrevRun(false)
    setSelectedContainer(next)
    if (autoPrevious) {
      setAutoPrevious(false)
      setAutoPreviousPausedStream(false)
      setShowPrevious(false)
    }
  }, [autoPrevious, clearLiveEmptyTimer])

  const handleShowCurrentRun = useCallback(() => {
    userDismissedRef.current.add(selectedContainer)
    setAutoPrevious(false)
    setAutoPreviousPausedStream(false)
    if (willAutoStream && !userStoppedRef.current) {
      handleStartStreaming()
    } else {
      setShowPrevious(false)
    }
  }, [selectedContainer, willAutoStream, handleStartStreaming])

  useEffect(() => {
    if (!willAutoStream || !selectedContainer) return
    if (userStoppedRef.current) return
    if (autoStartedForRef.current !== selectedContainer) {
      autoStartedForRef.current = selectedContainer
      openStreamRef.current(logRangeRef.current)
    }
    // Reset the arm latch on teardown so a re-run re-streams — without this,
    // React Strict Mode's mount→unmount→mount closes the stream but the latch
    // stays set, leaving the viewer static.
    return () => { autoStartedForRef.current = null }
  }, [willAutoStream, selectedContainer, createStream])

  // Apply explicit external container+run navigation requests (e.g. clicking
  // "View previous logs" when a dock tab for this pod is already open, or
  // clicking again after a new crash).
  const loadLogsRef = useRef(loadLogs)
  loadLogsRef.current = loadLogs
  useEffect(() => {
    if (!runRequest || runRequest.nonce === lastRunRequestNonceRef.current) return
    lastRunRequestNonceRef.current = runRequest.nonce

    // Implicit ordinary-Logs click on an already-open tab: only act when the
    // viewer is currently showing Previous logs so a live/stopped stream or
    // custom time range is never disturbed.
    if (runRequest.onlyIfPrevious && !showPrevious) return

    const targetContainer =
      (runRequest.container && containers.includes(runRequest.container) ? runRequest.container : undefined) ||
      selectedContainer ||
      containers[0] ||
      ''
    if (!targetContainer) return

    const { tailLines: currentTail, sinceSeconds: currentSince } = parseLogRange(logRangeRef.current, POD_MAX_TAIL_LINES)
    // Explicit crash-evidence navigation guarantees at least the 500-line
    // window used to extract crash evidence (and drops restrictive time filters
    // such as "last 5m"). Ordinary Logs clicks preserve the user's range.
    const nextRange = runRequest.onlyIfPrevious
      ? logRangeRef.current
      : (currentSince !== undefined || (currentTail !== undefined && currentTail < 500) ? '500' : logRangeRef.current)
    const containerChanged = targetContainer !== selectedContainer
    const previousChanged = runRequest.previous !== showPrevious
    const rangeChanged = nextRange !== logRangeRef.current

    clearLiveEmptyTimer()
    streamEndedEmptyRef.current = false
    setAutoPrevious(false)
    setAutoPreviousPausedStream(false)
    if (rangeChanged) {
      logRangeRef.current = nextRange
      setLogRange(nextRange)
    }

    if (!runRequest.previous && willAutoStream) {
      userStoppedRef.current = false
      if (containerChanged) {
        // Let the container-switch effect stop the old stream and the auto-start
        // effect open the new stream cleanly for targetContainer.
        clear()
        resetRangeCap()
        autoStartedForRef.current = null
        if (previousChanged) skipSnapshotRef.current = true
        setShowPrevious(false)
        setSelectedContainer(targetContainer)
        return
      }
      autoStartedForRef.current = targetContainer
      openStreamRef.current(nextRange)
      return
    }

    // Snapshot path (previous run, or non-streaming viewer). Always clear prior
    // lines on explicit navigation so an older crash run is never shown or
    // exported while a newer run loads or if the refetch fails.
    userStoppedRef.current = runRequest.previous
    autoStartedForRef.current = null
    stopStreaming()
    clear()
    resetRangeCap()
    if (containerChanged || previousChanged || rangeChanged) {
      skipSnapshotRef.current = true
    }
    if (containerChanged) setSelectedContainer(targetContainer)
    if (previousChanged) setShowPrevious(runRequest.previous)
    void loadLogsRef.current({ container: targetContainer, previous: runRequest.previous, range: nextRange })
  }, [runRequest, containers, selectedContainer, showPrevious, willAutoStream, clearLiveEmptyTimer, stopStreaming, clear, resetRangeCap])

  const downloadLogs = useCallback(({ content, mime, extension }: LogExportPayload) => {
    const filename = `${podName}-${selectedContainer}-logs.${extension}`
    try {
      triggerDownload(content, mime, filename, overrideDownload)
      if (!overrideDownload) {
        showSuccess('Log download started', `Saving ${filename}. Check your browser Downloads.`)
      }
    } catch (err) {
      showError('Failed to download logs', err instanceof Error ? err.message : 'Unknown download error')
    }
  }, [podName, selectedContainer, overrideDownload, showError, showSuccess])

  // Previous only applies to snapshots, so it stays locked from the moment a
  // stream starts opening, not only once it is open.
  const streamBusy = isStreaming || connecting

  const renderToolbarExtra = ({ isDark, palette }: { isDark: boolean; palette: LogPalette }) => (
    <>
      <ContainerSelect containers={containers} value={selectedContainer} onChange={handleContainerChange} isDark={isDark} initContainers={initContainerSet} />

      <Tooltip content={streamBusy ? 'Stop streaming to view the previous instance' : "Show logs from the pod's previous instance (if it was restarted). Useful for troubleshooting crashed containers."} position="bottom">
        <label className={`flex items-center gap-1.5 text-xs ${palette.textSecondary} ${streamBusy ? 'opacity-50 cursor-not-allowed' : ''}`}>
          <input
            type="checkbox"
            checked={showPrevious}
            onChange={(e) => {
              userDismissedRef.current.add(selectedContainer)
              setAutoPrevious(false)
              setShowPrevious(e.target.checked)
            }}
            disabled={streamBusy}
            className={`w-3 h-3 rounded ${palette.borderLight} ${palette.elevatedBg} text-blue-500 focus:ring-blue-500 focus:ring-offset-0`}
          />
          <span className={`border-b border-dotted ${isDark ? 'border-slate-500' : 'border-slate-400'}`}>Previous</span>
        </label>
      </Tooltip>

      <LogRangeSelect value={logRange} onChange={handleRangeChange} lineOptions={DEFAULT_LOG_LINE_OPTIONS} isDark={isDark} />
    </>
  )

  // While the auto-stream is opening (before it first settles), show the
  // loading state rather than the empty-logs placeholder.
  const isConnecting = willAutoStream && connecting && entries.length === 0
  const streamAnswer = isClusterAnswerCode(streamErrorCode) ? streamError : null

  return (
    <div className="flex h-full min-h-0 flex-col">
    {(fetchError || streamError) && entries.length > 0 && <div role="alert" className="shrink-0 border-b border-theme-border bg-theme-surface px-3 py-2 text-xs text-theme-text-secondary">{fetchError || streamError} · Previously loaded logs remain below.</div>}
    {autoPrevious && showPrevious && (
      <div role="status" className="flex shrink-0 items-center justify-between gap-2 border-b border-theme-border bg-theme-elevated px-3 py-1.5 text-xs text-theme-text-secondary">
        <span>
          {autoPreviousPausedStream
            ? 'Showing the previous run — the current run had no output yet (live stream paused).'
            : 'Showing the previous run because the current run has no output.'}
        </span>
        <button
          type="button"
          onClick={handleShowCurrentRun}
          className="shrink-0 font-medium text-accent-text hover:underline"
        >
          Show current run
        </button>
      </div>
    )}
    {/* With lines on screen the empty state can't carry the notice, e.g. why
        the stream ended. */}
    {streamNotice && entries.length > 0 && (
      <div role="status" className="flex shrink-0 items-baseline gap-1.5 border-b border-theme-border bg-theme-elevated px-3 py-1 text-xs text-theme-text-secondary">
        <AlertTriangle className={`h-3 w-3 shrink-0 self-center ${toneTextClass('degraded')}`} aria-hidden />
        <span>{streamNotice}</span>
      </div>
    )}
    {rangeCapNotice && (
      <div role="status" className="flex shrink-0 items-baseline gap-1.5 border-b border-theme-border bg-theme-elevated px-3 py-1 text-xs text-theme-text-secondary">
        <AlertTriangle className={`h-3 w-3 shrink-0 self-center ${toneTextClass('degraded')}`} aria-hidden />
        <span>{rangeCapNotice}</span>
      </div>
    )}
    <div className="min-h-0 flex-1">
    <LogCore
      entries={entries}
      isFollowing={isFollowing}
      onFollowingChange={setFollowing}
      pendingLineCount={pendingLineCount}
      retainedLineCount={retainedLineCount}
      missingLineCount={missingLineCount}
      getRetainedEntries={getRetainedEntries}
      isLoading={isLoading || isConnecting}
      errorMessage={entries.length === 0 ? fetchError || (!emptyMessage && !streamAnswer ? streamError : null) : null}
      isStreaming={streamBusy}
      onStartStream={createStream ? handleManualStartStreaming : undefined}
      onStopStream={handleStopStreaming}
      onRefresh={handleRefresh}
      onDownload={downloadLogs}
      onClear={handleClear}
      emptyMessage={emptyMessage ?? streamAnswer ?? streamNotice ?? undefined}
      toolbarExtra={renderToolbarExtra}
      forceDark={forceDark}
      defaultDark={defaultDark}
    />
    </div>
    </div>
  )
}
