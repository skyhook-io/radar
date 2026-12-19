import { useState, useEffect, useCallback, useMemo, useRef } from 'react'
import { parseLogLine, parseLogRange } from '../../utils/log-format'
import { triggerDownload } from '../../utils/download'
import { useLogBuffer } from './useLogBuffer'
import { useLogStream } from './useLogStream'
import { ContainerSelect, LogRangeSelect } from './LogToolbarSelects'
import { LogCore } from './LogCore'
import type { LogExportPayload } from '../../utils/log-export'
import type { LogPalette } from './log-palette'
import { Tooltip } from '../ui/Tooltip'
import { useToast } from '../ui/Toast'
import { AlertTriangle } from 'lucide-react'
import { toneTextClass } from '../ui/status-tone'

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

// Kubernetes' answers that there are no logs to show, such as "no earlier run".
// They describe the pod, not a failure in Radar, so they are shown like an
// empty pane rather than as an error.
const CLUSTER_ANSWER_CODES = new Set(['no_previous_run', 'logs_unavailable', 'container_not_started'])

function isClusterAnswerCode(code: unknown): boolean {
  return typeof code === 'string' && CLUSTER_ANSWER_CODES.has(code)
}

function clusterAnswerOf(err: unknown): string | null {
  if (!(err instanceof Error) || !('data' in err)) return null
  const { data } = err
  if (typeof data !== 'object' || data === null || !('error_code' in data)) return null
  return isClusterAnswerCode(data.error_code) ? err.message : null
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
  fetchLogs,
  createStream,
  overrideDownload,
  forceDark,
  defaultDark,
  autoStream = false,
}: LogsViewerProps) {
  const [selectedContainer, setSelectedContainer] = useState(initialContainer || containers[0] || '')
  // When the list arrives after mount (the pod was still loading) or no longer
  // has the selected container, open the preferred one, else the first.
  useEffect(() => {
    if (containers.length === 0 || containers.includes(selectedContainer)) return
    setSelectedContainer(initialContainer && containers.includes(initialContainer) ? initialContainer : containers[0])
  }, [containers, initialContainer, selectedContainer])
  const initContainerSet = useMemo(() => new Set(initContainers), [initContainers])
  const restartedContainerSet = useMemo(() => new Set(restartedContainers), [restartedContainers])
  const [isLoading, setIsLoading] = useState(false)
  const [fetchError, setFetchError] = useState<string | null>(null)
  const [emptyMessage, setEmptyMessage] = useState<string | null>(null)
  const [logRange, setLogRange] = useState('500')
  const [showPrevious, setShowPrevious] = useState(false)
  // True only when Previous was turned on automatically because a restarted
  // container's current run had no output.
  const [autoPrevious, setAutoPrevious] = useState(false)
  // What an open stream says it is waiting for, e.g. a container to start.
  const [streamNotice, setStreamNotice] = useState<string | null>(null)
  const { showError, showSuccess } = useToast()

  const { tailLines, sinceSeconds } = parseLogRange(logRange)
  const { entries, isFollowing, pendingLineCount, retainedLineCount, missingLineCount, getRetainedEntries, setFollowing, append, set, clear } = useLogBuffer()
  const { isStreaming, streamError, streamErrorCode, connecting, startStreaming, stopStreaming } = useLogStream()
  const selectionKey = JSON.stringify([_namespace, podName, selectedContainer, logRange])
  // Identify the selection that supplied the buffered snapshot or stream.
  const bufferSelectionRef = useRef<{ key: string; previous: boolean } | null>(null)

  const willAutoStream = autoStream && !!createStream
  // Tracks the container we've already auto-started for, so re-renders don't
  // re-open the stream, and a container switch arms a fresh auto-start.
  const autoStartedForRef = useRef<string | null>(null)
  // Once the user explicitly Stops, don't auto-resume for this viewer's lifetime.
  const userStoppedRef = useRef(false)
  // Set when starting a stream unticks Previous (or auto-fallback ticks it), so
  // that state flip does not also trigger a redundant snapshot load.
  const skipSnapshotRef = useRef(false)
  // Numbers each snapshot load; a load superseded by a newer one or by a
  // stream start must not write over what replaced it.
  const loadSeqRef = useRef(0)
  // Whether a stream is open or opening, read where its end must not itself
  // trigger anything.
  const streamOpenRef = useRef(false)
  useEffect(() => { streamOpenRef.current = isStreaming || connecting }, [isStreaming, connecting])
  // Containers where automatic fallback to Previous has already been tried or
  // explicitly dismissed by the user (reset automatically on pod change via key).
  const fallbackAttemptedRef = useRef<Set<string>>(new Set())
  // Tracks whether the current live stream emitted at least one log line before
  // ending — checked synchronously on `end` because useLogBuffer batches appends.
  const streamReceivedLinesRef = useRef(false)
  // Snapshot of inputs needed by stream `onEnd` fallback without changing
  // handleStartStreaming's identity (which would re-arm the auto-stream effect).
  const fallbackCtxRef = useRef({
    fetchLogs,
    tailLines,
    sinceSeconds,
    restartedContainerSet,
    selectionKey,
    set,
  })
  useEffect(() => {
    fallbackCtxRef.current = {
      fetchLogs,
      tailLines,
      sinceSeconds,
      restartedContainerSet,
      selectionKey,
      set,
    }
  }, [fetchLogs, tailLines, sinceSeconds, restartedContainerSet, selectionKey, set])

  const loadLogs = useCallback(async () => {
    if (!selectedContainer) return
    const seq = ++loadSeqRef.current
    // The snapshot now owns the pane, so an ended stream's answer or failure
    // must not outlive it. A stream still open or opening is left alone.
    if (!streamOpenRef.current) stopStreaming()
    setIsLoading(true)
    setFetchError(null)
    setEmptyMessage(null)
    setStreamNotice(null)
    try {
      const data = await fetchLogs({ container: selectedContainer, tailLines, sinceSeconds, previous: showPrevious })
      if (seq !== loadSeqRef.current) return
      const parsed = parseContainerLogs(data, selectedContainer)
      if (parsed.length === 0 && !showPrevious && fallbackCtxRef.current.restartedContainerSet.has(selectedContainer) && !fallbackAttemptedRef.current.has(selectedContainer)) {
        fallbackAttemptedRef.current.add(selectedContainer)
        try {
          const prevData = await fetchLogs({ container: selectedContainer, tailLines, sinceSeconds, previous: true })
          if (seq !== loadSeqRef.current) return
          const prevParsed = parseContainerLogs(prevData, selectedContainer)
          if (prevParsed.length > 0) {
            skipSnapshotRef.current = true
            bufferSelectionRef.current = { key: selectionKey, previous: true }
            set(prevParsed)
            setShowPrevious(true)
            setAutoPrevious(true)
            return
          }
        } catch {
          if (seq !== loadSeqRef.current) return
          // Previous run had no retrievable logs; quietly stay on current run.
        }
      }
      bufferSelectionRef.current = { key: selectionKey, previous: showPrevious }
      set(parsed)
    } catch (err) {
      if (seq !== loadSeqRef.current) return
      const answer = clusterAnswerOf(err)
      if (answer) {
        set([])
        setEmptyMessage(answer)
        return
      }
      console.error('Failed to fetch logs:', err)
      if (bufferSelectionRef.current?.key !== selectionKey || bufferSelectionRef.current.previous !== showPrevious) set([])
      setFetchError(err instanceof Error ? err.message : 'Failed to fetch logs')
    } finally {
      if (seq === loadSeqRef.current) setIsLoading(false)
    }
  }, [selectedContainer, tailLines, sinceSeconds, showPrevious, fetchLogs, set, stopStreaming, selectionKey])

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
    if (!willAutoStream || userStoppedRef.current || !streamOpenRef.current) loadLogs()
  }, [loadLogs, willAutoStream])
  useEffect(() => { stopStreaming() }, [selectedContainer, stopStreaming])

  // If auto-stream turns off while a stream is open (e.g. the pod went
  // terminal), stop following so live appends don't race the snapshot.
  const prevWillAutoStreamRef = useRef(willAutoStream)
  useEffect(() => {
    if (prevWillAutoStreamRef.current && !willAutoStream && isStreaming) stopStreaming()
    prevWillAutoStreamRef.current = willAutoStream
  }, [willAutoStream, isStreaming, stopStreaming])

  const handleStartStreaming = useCallback(() => {
    if (!createStream) return
    // The stream always shows the current run, so starting one leaves the
    // Previous view without loading a snapshot over the stream. The updater
    // reads Previous so this callback does not depend on it: a new identity
    // would re-run the auto-start effect and reopen the stream.
    setShowPrevious(previous => {
      if (previous) skipSnapshotRef.current = true
      return false
    })
    setAutoPrevious(false)
    loadSeqRef.current++
    streamReceivedLinesRef.current = false
    setIsLoading(false)
    setFetchError(null)
    setEmptyMessage(null)
    setStreamNotice(null)
    // The stream replays the last N lines (TailLines + Follow); clear first so
    // they don't duplicate lines already in the buffer (the snapshot on the
    // manual path, or an earlier stream on restart).
    clear()
    bufferSelectionRef.current = { key: selectionKey, previous: false }
    startStreaming(
      () => createStream({ container: selectedContainer, tailLines: 100, sinceSeconds }),
      {
        onLog: (data: any) => {
          streamReceivedLinesRef.current = true
          append({
            timestamp: data.timestamp || '',
            content: data.content || '',
            container: data.container || selectedContainer,
          })
        },
        onNotice: (data: unknown) => {
          const notice = typeof data === 'object' && data !== null && 'notice' in data && typeof data.notice === 'string' ? data.notice : ''
          setStreamNotice(notice || null)
        },
        onEnd: (data: unknown) => {
          if (streamReceivedLinesRef.current) return
          const ctx = fallbackCtxRef.current
          const serverHasPrev = typeof data === 'object' && data !== null && 'hasPreviousRun' in data && data.hasPreviousRun === true
          if ((!serverHasPrev && !ctx.restartedContainerSet.has(selectedContainer)) || fallbackAttemptedRef.current.has(selectedContainer)) {
            return
          }
          fallbackAttemptedRef.current.add(selectedContainer)
          const seq = ++loadSeqRef.current
          setIsLoading(true)
          void ctx.fetchLogs({ container: selectedContainer, tailLines: ctx.tailLines, sinceSeconds: ctx.sinceSeconds, previous: true })
            .then((prevData) => {
              if (seq !== loadSeqRef.current) return
              const prevParsed = parseContainerLogs(prevData, selectedContainer)
              if (prevParsed.length > 0) {
                skipSnapshotRef.current = true
                bufferSelectionRef.current = { key: ctx.selectionKey, previous: true }
                ctx.set(prevParsed)
                setShowPrevious(true)
                setAutoPrevious(true)
              }
            })
            .catch(() => {
              // Previous run had no retrievable logs; quietly stay on current run.
            })
            .finally(() => {
              if (seq === loadSeqRef.current) setIsLoading(false)
            })
        },
      },
      'Log stream connection failed',
    )
  }, [createStream, startStreaming, selectedContainer, sinceSeconds, append, clear, selectionKey])

  const handleStopStreaming = useCallback(() => {
    userStoppedRef.current = true
    setStreamNotice(null)
    stopStreaming()
  }, [stopStreaming])

  const handleContainerChange = useCallback((next: string) => {
    setSelectedContainer(next)
    if (autoPrevious) {
      setAutoPrevious(false)
      setShowPrevious(false)
    }
  }, [autoPrevious])

  const handleShowCurrentRun = useCallback(() => {
    fallbackAttemptedRef.current.add(selectedContainer)
    setAutoPrevious(false)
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
      handleStartStreaming()
    }
    // Reset the arm latch on teardown so a re-run re-streams — without this,
    // React Strict Mode's mount→unmount→mount closes the stream but the latch
    // stays set, leaving the viewer static. Only while a stream is open: one
    // that ended by itself stays ended, and a range change loads a snapshot.
    return () => { if (streamOpenRef.current) autoStartedForRef.current = null }
  }, [willAutoStream, selectedContainer, handleStartStreaming])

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

  // Previous and the range describe what a snapshot loads, so they stay
  // locked from the moment a stream starts opening, not only once it is open.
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
              fallbackAttemptedRef.current.add(selectedContainer)
              setAutoPrevious(false)
              setShowPrevious(e.target.checked)
            }}
            disabled={streamBusy}
            className={`w-3 h-3 rounded ${palette.borderLight} ${palette.elevatedBg} text-blue-500 focus:ring-blue-500 focus:ring-offset-0`}
          />
          <span className={`border-b border-dotted ${isDark ? 'border-slate-500' : 'border-slate-400'}`}>Previous</span>
        </label>
      </Tooltip>

      <LogRangeSelect value={logRange} onChange={setLogRange} isDark={isDark} disabled={streamBusy} />
    </>
  )

  // While the auto-stream is opening (before it first settles), show the
  // loading state rather than the empty-logs placeholder.
  const isConnecting = willAutoStream && connecting && entries.length === 0
  const streamAnswer = isClusterAnswerCode(streamErrorCode) ? streamError : null

  return (
    <div className="flex h-full min-h-0 flex-col">
    {(fetchError || streamError) && entries.length > 0 && <div role="alert" className="shrink-0 border-b border-theme-border bg-theme-surface px-3 py-2 text-xs text-theme-text-secondary">{fetchError || streamError} · Previously loaded logs remain below.</div>}
    {autoPrevious && showPrevious && entries.length > 0 && (
      <div role="status" className="flex shrink-0 items-center justify-between gap-2 border-b border-theme-border bg-theme-elevated px-3 py-1.5 text-xs text-theme-text-secondary">
        <span>Showing the previous run because the current run has no output.</span>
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
      onStartStream={createStream ? handleStartStreaming : undefined}
      onStopStream={handleStopStreaming}
      onRefresh={loadLogs}
      onDownload={downloadLogs}
      onClear={clear}
      emptyMessage={emptyMessage ?? streamAnswer ?? streamNotice ?? undefined}
      toolbarExtra={renderToolbarExtra}
      forceDark={forceDark}
      defaultDark={defaultDark}
    />
    </div>
    </div>
  )
}
