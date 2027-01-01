import { useState, useEffect, useCallback, useMemo, useRef, type ReactNode } from 'react'
import { Filter, ChevronDown, AlertTriangle } from 'lucide-react'
import { parseLogRange } from '../../utils/log-format'
import { triggerDownload } from '../../utils/download'
import { useLogBuffer } from './useLogBuffer'
import { useLogStream } from './useLogStream'
import { ContainerSelect, LogRangeSelect } from './LogToolbarSelects'
import { useTimeRangeCap } from './useTimeRangeCap'
import { LogCore } from './LogCore'
import type { LogExportPayload } from '../../utils/log-export'
import type { LogPalette } from './log-palette'
import type { WorkloadPodInfo } from '../../types'
import { useToast } from '../ui/Toast'
import { toneTextClass } from '../ui/status-tone'
import { initContainerNames, initializingPodsNotice, containerRole, podContainerKey, viewMixesContainers, viewMixesPods, containerColumnWidth, unshownBlockingInitContainer } from '../../utils/workload-log-sources'
import { PopoverSurface } from '../ui/PopoverSurface'

export interface WorkloadRawLog {
  pod: string
  sourceLabel?: string
  container: string
  timestamp: string
  content: string
}

export interface WorkloadLogsFetchParams {
  signal?: AbortSignal
  container?: string
  tailLines?: number
  sinceSeconds?: number
}

export interface WorkloadLogsResult {
  capturedAt?: string
  notice?: string
  sourceLabels?: Record<string, string>
  pods: WorkloadPodInfo[]
  logs: WorkloadRawLog[]
  emptyReason?: string
  emptyMessage?: string
  command?: string
  /**
   * Set when the answer covers a span the line count and time range can't
   * change, such as a finished run read whole from a log store: the range
   * control is disabled, with this as the reason.
   */
  fixedRangeReason?: string
  /**
   * The answer has no lines for the chosen container and says nothing about
   * the pods: keep the pod and container list already shown.
   */
  keepPreviousSources?: boolean
}

export interface WorkloadLogsViewerProps {
  /**
   * When the stream ends because the run's pods are gone, read a snapshot
   * through `fetchAll`, e.g. a host that can serve a finished run from a log
   * store. Off by default: the stream's own message stays.
   */
  readSnapshotWhenPodsGone?: boolean
  /** Disable streaming and the source filters while no log source exists. Off by default: streams can wait for Pods to appear. */
  disableSourceControlsWithoutSource?: boolean
  /** Disable the log range selector when the host fixes the time window itself (e.g. an interval view). */
  disableRangeSelect?: boolean
  /** Workload name — used for the download filename */
  name: string
  /**
   * Called to fetch workload logs. Returns the pod list and merged log lines.
   * The component owns the log range / container filter controls and passes
   * the current params on every fetch.
   */
  fetchAll: (params: WorkloadLogsFetchParams) => Promise<WorkloadLogsResult>
  /**
   * If provided, the stream button is enabled.
   * Called to open an SSE connection for the whole workload.
   */
  createStream?: (params: WorkloadLogsFetchParams) => EventSource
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
  /** Pods selected when the pod list first loads; all pods when empty or none match. */
  initialPods?: string[]
  /** Container selected on mount; all containers when unset. */
  initialContainer?: string
  /** Whether the backend supports reading all containers. Defaults to true; set initialContainer when false. */
  allowAllContainers?: boolean
  /** Rendered only when the loaded source list is empty. */
  emptySourceState?: ReactNode
  /** Shown under the message when there are no Pods. */
  emptySourceAction?: ReactNode
}

const WORKLOAD_LINE_OPTIONS = [50, 100, 500, 1000]
const WORKLOAD_MAX_TAIL_LINES = Math.max(...WORKLOAD_LINE_OPTIONS)

export function WorkloadLogsViewer({ name, fetchAll, createStream, overrideDownload, forceDark, defaultDark, autoStream = false, initialPods, initialContainer, allowAllContainers = true, emptySourceState, emptySourceAction, disableSourceControlsWithoutSource = false, disableRangeSelect = false, readSnapshotWhenPodsGone = false }: WorkloadLogsViewerProps) {
  const initialPodsRef = useRef(initialPods)
  initialPodsRef.current = initialPods
  const [selectedContainer, setSelectedContainer] = useState<string>(initialContainer ?? '')
  const [pods, setPods] = useState<WorkloadPodInfo[]>([])
  const [selectedPods, setSelectedPods] = useState<Set<string>>(new Set())
  const [isLoading, setIsLoading] = useState(false)
  const [notice, setNotice] = useState('')
  const [fixedRangeReason, setFixedRangeReason] = useState('')
  const [capturedAt, setCapturedAt] = useState('')
  const [sourceLabels, setSourceLabels] = useState<Record<string, string>>({})
  // Containers that produced a line since their Pod's status was last read,
  // keyed by Pod and container. Reset when the source reloads or a Pod is added
  // again or reports new status.
  const [outputKeys, setOutputKeys] = useState<ReadonlySet<string>>(() => new Set())
  // Follows each Pod event as it arrives, ahead of the batched pods state.
  const podsRef = useRef<WorkloadPodInfo[]>([])
  const recordOutput = useCallback((pod: string, container: string) => {
    const key = podContainerKey(pod, container)
    setOutputKeys(prev => (prev.has(key) ? prev : new Set(prev).add(key)))
  }, [])
  const fetchController = useRef<AbortController | null>(null)
  const [fetchError, setFetchError] = useState<string | null>(null)
  const [emptyMessage, setEmptyMessage] = useState<string | null>(null)
  const [emptyCommand, setEmptyCommand] = useState<string | null>(null)
  const [showPodFilter, setShowPodFilter] = useState(false)
  const [logRange, setLogRange] = useState('100')
  const { showError, showSuccess } = useToast()

  const { tailLines, sinceSeconds } = parseLogRange(logRange, WORKLOAD_MAX_TAIL_LINES)
  const { entries, isFollowing, pendingLineCount, retainedLineCount, missingLineCount, getRetainedEntries, setFollowing, markPodGone, markPodAdded, append, set, clear } = useLogBuffer()
  const willAutoStream = autoStream && !!createStream
  const { isStreaming, streamError, connecting, streamOpenRef, startStreaming, stopStreaming } = useLogStream(willAutoStream)
  const { cappedPods, notice: getRangeCapNotice, reset: resetRangeCap, startLive: startLiveRangeCap, recordLiveLine: recordRangeCapLine, forgetPod: forgetRangeCapPod, checkSnapshot: checkSnapshotRangeCap } = useTimeRangeCap(WORKLOAD_MAX_TAIL_LINES, true)
  const rangeCapNotice = getRangeCapNotice([...cappedPods].some(pod => selectedPods.has(pod)))

  const sourceUnavailable = disableSourceControlsWithoutSource && pods.length === 0
  // null sentinel so the initial selectedContainer ('' = all) still arms once.
  const autoStartedForRef = useRef<string | null>(null)
  const userStoppedRef = useRef(false)
  const logRangeRef = useRef(logRange)
  logRangeRef.current = logRange

  // Map pod.name → index. Color classes are resolved at render time from the
  // current palette (see LogCore / pod-filter dropdown below) so toggling
  // isDark re-themes pod labels without re-fetching.
  const podColorIndex = useMemo(() => {
    const m = new Map<string, number>()
    pods.forEach((pod, i) => m.set(pod.name, i))
    return m
  }, [pods])
  const podColorIndexRef = useRef<Map<string, number>>(new Map())

  useEffect(() => {
    podColorIndexRef.current = podColorIndex
  }, [podColorIndex])

  // Whether the selection means every Pod, including ones that appear later, or
  // only the Pods picked by the host or the user. null until a Pod is listed.
  const followAllPodsRef = useRef<boolean | null>(null)
  const syncPodSelection = useCallback((nextPods: string[]) => {
    if (followAllPodsRef.current === null && nextPods.length > 0) {
      const wanted = nextPods.filter(n => initialPodsRef.current?.includes(n))
      followAllPodsRef.current = wanted.length === 0
      setSelectedPods(new Set(wanted))
    }
    if (followAllPodsRef.current) setSelectedPods(new Set(nextPods))
  }, [])

  const loadLogs = useCallback(async () => {
    fetchController.current?.abort()
    const controller = new AbortController()
    fetchController.current = controller
    if (!streamOpenRef.current) stopStreaming()
    setIsLoading(true)
    setFetchError(null)
    try {
      const result = await fetchAll({ container: selectedContainer || undefined, tailLines, sinceSeconds, signal: controller.signal })
      if (controller.signal.aborted) return
      setNotice(result.notice || '')
      setFixedRangeReason(result.fixedRangeReason || '')
      setCapturedAt(result.capturedAt || '')
      setSourceLabels(result.sourceLabels ?? {})
      const resultPods = result.pods ?? []
      const resultLogs = result.logs ?? []
      setEmptyMessage(result.emptyMessage || null)
      setEmptyCommand(result.command || null)

      if (!result.keepPreviousSources) {
        podColorIndexRef.current = new Map(resultPods.map((pod, i) => [pod.name, i]))
        podsRef.current = resultPods
        setPods(resultPods)
        syncPodSelection(resultPods.map(p => p.name))
      }

      const indexByPod = new Map<string, number>()
      resultPods.forEach((pod, i) => indexByPod.set(pod.name, i))

      setOutputKeys(new Set(resultLogs.map(log => podContainerKey(log.pod, log.container))))
      checkSnapshotRangeCap(!disableRangeSelect && sinceSeconds !== undefined, resultLogs)
      set(resultLogs.map(log => ({
        containerRole: containerRole(resultPods, log.pod, log.container),
        timestamp: log.timestamp,
        content: log.content,
        container: log.container,
        pod: log.pod,
        sourceLabel: log.sourceLabel,
        podColorIndex: indexByPod.get(log.pod),
      })))
    } catch (err) {
      if (controller.signal.aborted) return
      console.error('Failed to fetch workload logs:', err)
      setFetchError(err instanceof Error ? err.message : 'Failed to fetch logs')
    } finally {
      if (!controller.signal.aborted) setIsLoading(false)
    }
  }, [fetchAll, selectedContainer, tailLines, sinceSeconds, set, stopStreaming, disableRangeSelect, checkSnapshotRangeCap, syncPodSelection])
  // The stream's end handler reads these without restarting the stream.
  const loadLogsRef = useRef(loadLogs)
  const readSnapshotWhenPodsGoneRef = useRef(readSnapshotWhenPodsGone)
  const streamShowedLinesRef = useRef(false)
  // Set while the run's pods are gone and the host serves it as a snapshot: a
  // container change then reads the snapshot again, since a new stream would
  // only report no pods and wipe the run's pods and containers.
  const readingSnapshotRef = useRef(false)
  // A stream that ended with its pods gone and nothing shown, before the host
  // could read the snapshot: read it once the host can.
  const [endedPodsGone, setEndedPodsGone] = useState(false)
  useEffect(() => {
    if (endedPodsGone && readSnapshotWhenPodsGone) {
      setEndedPodsGone(false)
      readingSnapshotRef.current = true
      void loadLogs()
    }
  }, [endedPodsGone, readSnapshotWhenPodsGone, loadLogs])
  useEffect(() => {
    loadLogsRef.current = loadLogs
    readSnapshotWhenPodsGoneRef.current = readSnapshotWhenPodsGone
  }, [loadLogs, readSnapshotWhenPodsGone])

  useEffect(() => { stopStreaming(); resetRangeCap() }, [selectedContainer, createStream, stopStreaming, resetRangeCap])
  useEffect(() => () => { fetchController.current?.abort() }, [])

  // If auto-stream turns off while a stream is open, stop following so live
  // appends don't race the snapshot.
  const prevWillAutoStreamRef = useRef(willAutoStream)
  useEffect(() => {
    if (prevWillAutoStreamRef.current && !willAutoStream && streamOpenRef.current) stopStreaming()
    prevWillAutoStreamRef.current = willAutoStream
  }, [willAutoStream, stopStreaming])

  // When auto-streaming the stream supplies the initial tail, so the static
  // snapshot fetch is skipped to avoid a redundant request and a flash of
  // snapshot content before the stream takes over. If the user has Stopped or
  // the stream ended by itself, fall back to a snapshot.
  useEffect(() => {
    const willAutoStartCurrent = willAutoStream && !userStoppedRef.current && !readingSnapshotRef.current && autoStartedForRef.current !== selectedContainer
    if (!streamOpenRef.current && !willAutoStartCurrent) loadLogs()
  }, [loadLogs, willAutoStream, selectedContainer])

  const openStream = useCallback((range: string) => {
    if (!createStream) return
    const { tailLines: streamTailLines, sinceSeconds: streamSinceSeconds } = parseLogRange(range, WORKLOAD_MAX_TAIL_LINES)
    // The stream replays the last N lines per pod (TailLines + Follow); clear
    // first so they don't duplicate lines already in the buffer (the snapshot on
    // the manual path, or an earlier stream on restart).
    fetchController.current?.abort()
    setIsLoading(false)
    setNotice('')
    setFixedRangeReason('')
    setCapturedAt('')
    setFetchError(null)
    clear()
    streamShowedLinesRef.current = false
    readingSnapshotRef.current = false
    setEndedPodsGone(false)
    startLiveRangeCap(!disableRangeSelect && streamSinceSeconds !== undefined)
    startStreaming(
      () => createStream({ container: selectedContainer || undefined, tailLines: streamTailLines, sinceSeconds: streamSinceSeconds }),
      {
        onConnected: (data: any) => {
          if (data?.pods) {
            const nextPods = data.pods as WorkloadPodInfo[]
            podColorIndexRef.current = new Map(nextPods.map((pod, i) => [pod.name, i]))
            podsRef.current = nextPods
            setPods(nextPods)
            setOutputKeys(new Set())
            setEmptyMessage(data.emptyMessage || null)
            setEmptyCommand(data.command || null)
            syncPodSelection(nextPods.map(p => p.name))
          }
        },
        onLog: (data: any) => {
          if (data?.pod && data.content !== undefined) {
            streamShowedLinesRef.current = true
            const container = data.container || ''
            recordOutput(data.pod, container)
            recordRangeCapLine(data.pod, container, data.timestamp || '')
            append({
              containerRole: containerRole(podsRef.current, data.pod, container),
              timestamp: data.timestamp || '',
              content: data.content || '',
              container,
              pod: data.pod || '',
              sourceLabel: data.sourceLabel,
              podColorIndex: podColorIndexRef.current.get(data.pod || ''),
            })
          }
        },
        onPodAdded: (data: any) => {
          if (data?.pods) {
            const newPods = data.pods as WorkloadPodInfo[]
            const added = new Set(newPods.map(p => p.name))
            added.forEach(markPodAdded)
            setOutputKeys(prev => withoutPods(prev, added))
            const known = new Set(podsRef.current.map(p => p.name))
            podsRef.current = [...podsRef.current, ...newPods.filter(p => !known.has(p.name))]
            setPods(prev => {
              const existing = new Set(prev.map(p => p.name))
              const toAdd = newPods.filter(p => !existing.has(p.name))
              if (toAdd.length === 0) return prev
              const next = [...prev, ...toAdd]
              podColorIndexRef.current = new Map(next.map((pod, i) => [pod.name, i]))
              return next
            })
            setEmptyMessage(null)
            setEmptyCommand(null)
            setSelectedPods(prev => {
              const next = new Set(prev)
              newPods.forEach(p => next.add(p.name))
              return next
            })
          }
        },
        onPodUpdated: (data: any) => {
          if (data?.pods) {
            const updated = new Map((data.pods as WorkloadPodInfo[]).map(p => [p.name, p]))
            podsRef.current = podsRef.current.map(p => updated.get(p.name) ?? p)
            // Fresh status supersedes output seen before it: a Pod can re-run
            // initialization after a sandbox restart.
            setOutputKeys(prev => withoutPods(prev, new Set(updated.keys())))
            setPods(prev => {
              if (!prev.some(p => updated.has(p.name))) return prev
              return prev.map(p => updated.get(p.name) ?? p)
            })
          }
        },
        onPodRemoved: (data: any) => {
          if (data?.pod) {
            const removedName = data.pod as string
            podsRef.current = podsRef.current.filter(p => p.name !== removedName)
            forgetRangeCapPod(removedName)
            markPodGone(removedName)
            setOutputKeys(prev => withoutPods(prev, new Set([removedName])))
            setPods(prev => prev.filter(p => p.name !== removedName))
            // Don't remove from selectedPods — keep old log entries visible
            // while new pod logs start flowing in
          }
        },
        onNotice: (data: unknown) => {
          const notice = typeof data === 'object' && data !== null && 'notice' in data ? data.notice : ''
          setNotice(typeof notice === 'string' ? notice : '')
        },
        onEnd: (data: any) => {
          // The connection closed: keep the lines, the Pods and the notice that
          // says why the stream stopped.
          if (data?.reason === 'connection_closed') return
          // Only a stream that showed nothing: a snapshot would replace lines
          // the user just watched, possibly with fewer.
          if (data?.emptyReason === 'pods-gone' && !streamShowedLinesRef.current) {
            if (readSnapshotWhenPodsGoneRef.current) {
              readingSnapshotRef.current = true
              void loadLogsRef.current()
              return
            }
            setEndedPodsGone(true)
          }
          setNotice('')
          // The stream ends when the workload has no Pods left.
          podsRef.current = []
          setPods([])
          if (data?.emptyMessage) setEmptyMessage(data.emptyMessage)
          if (data?.command) setEmptyCommand(data.command)
        },
      },
      'Workload log stream connection failed',
    )
  }, [createStream, startStreaming, selectedContainer, append, clear, markPodGone, markPodAdded, recordOutput, disableRangeSelect, startLiveRangeCap, recordRangeCapLine, forgetRangeCapPod, syncPodSelection])

  const openStreamRef = useRef(openStream)
  openStreamRef.current = openStream

  const handleStartStreaming = useCallback(() => openStream(logRangeRef.current), [openStream])

  const handleRangeChange = useCallback((nextRange: string) => {
    if (nextRange === logRange) return
    setLogRange(nextRange)
    if (streamOpenRef.current) openStream(nextRange)
    else resetRangeCap()
  }, [logRange, openStream, resetRangeCap])

  const handleStopStreaming = useCallback(() => {
    userStoppedRef.current = true
    stopStreaming()
  }, [stopStreaming])

  const handleClear = useCallback(() => {
    clear()
    resetRangeCap()
  }, [clear, resetRangeCap])

  useEffect(() => {
    if (!willAutoStream) return
    if (userStoppedRef.current) return
    if (autoStartedForRef.current === selectedContainer) return
    autoStartedForRef.current = selectedContainer
    if (readingSnapshotRef.current) return
    openStreamRef.current(logRangeRef.current)
    // Reset the arm latch on teardown so a re-run re-streams — without this,
    // React Strict Mode's mount→unmount→mount closes the stream but the latch
    // stays set, leaving the viewer static.
    return () => { autoStartedForRef.current = null }
  }, [willAutoStream, selectedContainer, createStream])

  const allContainers = useMemo(() => {
    const s = new Set<string>()
    pods.forEach(pod => pod.containers.forEach(c => s.add(c)))
    // The picker must offer what it shows, or it would display another option.
    if (selectedContainer) s.add(selectedContainer)
    return Array.from(s)
  }, [pods, selectedContainer])

  const togglePod = useCallback((podName: string) => {
    followAllPodsRef.current = pods.every(p => selectedPods.has(p.name) !== (p.name === podName))
    setSelectedPods(prev => {
      const next = new Set(prev)
      if (next.has(podName)) next.delete(podName)
      else next.add(podName)
      return next
    })
  }, [selectedPods, pods])

  const toggleAllPods = useCallback(() => {
    const allSelected = pods.every(p => selectedPods.has(p.name))
    followAllPodsRef.current = !allSelected
    setSelectedPods(allSelected ? new Set() : new Set(podsRef.current.map(p => p.name)))
  }, [selectedPods, pods])

  const shownPods = useMemo(() => pods.filter(pod => selectedPods.has(pod.name)), [pods, selectedPods])
  const initContainers = useMemo(() => initContainerNames(shownPods), [shownPods])

  const filteredEntries = useMemo(
    () => entries.filter(e => !e.pod || selectedPods.has(e.pod)),
    [entries, selectedPods],
  )
  const showPodName = useMemo(() => viewMixesPods(shownPods, filteredEntries), [shownPods, filteredEntries])
  const showContainerName = useMemo(
    () => selectedContainer === '' && viewMixesContainers(shownPods, filteredEntries),
    [selectedContainer, shownPods, filteredEntries],
  )
  const containerWidth = useMemo(
    () => showContainerName ? containerColumnWidth(shownPods, filteredEntries) : 0,
    [showContainerName, shownPods, filteredEntries],
  )
  // Pods from a stream that is still connecting, or failed, may belong to the
  // previous stream, so their status isn't current.
  const initNotice = useMemo(() => (connecting || streamError) ? '' : initializingPodsNotice(shownPods, {
    selectedContainer,
    containersWithOutput: outputKeys,
    podLabel: pod => sourceLabels[pod.name] || pod.stepName || pod.name.split('-').slice(-2).join('-'),
  }), [connecting, streamError, shownPods, selectedContainer, outputKeys, sourceLabels])
  const unshownBlocker = useMemo(() => initNotice ? unshownBlockingInitContainer(shownPods, { selectedContainer, containersWithOutput: outputKeys }) : undefined,
    [initNotice, shownPods, selectedContainer, outputKeys])

  const downloadLogs = useCallback(({ content, mime, extension }: LogExportPayload) => {
    const filename = `${name}-logs.${extension}`
    try {
      triggerDownload(content, mime, filename, overrideDownload)
      if (!overrideDownload) {
        showSuccess('Log download started', `Saving ${filename}. Check your browser Downloads.`)
      }
    } catch (err) {
      showError('Failed to download logs', err instanceof Error ? err.message : 'Unknown download error')
    }
  }, [name, overrideDownload, showError, showSuccess])

  const renderToolbarExtra = ({ isDark, palette }: { isDark: boolean; palette: LogPalette }) => (
    <>
      {/* Pod filter */}
      <fieldset disabled={sourceUnavailable} className="flex items-center gap-2 disabled:opacity-50 phone:flex-wrap">
      <div className="relative">
        <button
          onClick={() => setShowPodFilter(v => !v)}
          className={`flex items-center gap-1.5 px-2 py-1.5 text-xs rounded whitespace-nowrap transition-colors ${
            showPodFilter ? palette.toolbarActive : `${palette.elevatedBg} ${palette.textSecondary} ${palette.hoverBg}`
          }`}
        >
          <Filter className="w-3 h-3" />
          <span>{pods.filter(p => selectedPods.has(p.name)).length}/{pods.length} pods</span>
          <ChevronDown className="w-3 h-3" />
        </button>

        <PopoverSurface open={showPodFilter} origin="top-left" className={`absolute top-full left-0 mt-1 w-64 ${palette.menuBg} border ${palette.border} rounded-lg shadow-lg z-50 max-h-64 overflow-y-auto`}>
          <div className={`p-2 border-b ${palette.border}`}>
            <button onClick={toggleAllPods} className={`text-xs ${palette.textAccent} hover:underline`}>
              {pods.every(p => selectedPods.has(p.name)) ? 'Deselect all' : 'Select all'}
            </button>
          </div>
          {/* The viewer renders with every log line; the list is built only while it shows. */}
          {showPodFilter && pods.map(pod => {
            const dotBg = palette.podColors[(podColorIndex.get(pod.name) ?? 0) % palette.podColors.length].bg
            const primaryLabel = sourceLabels[pod.name] || pod.stepName || pod.name
            const secondaryLabel = pod.stepName ? pod.name : ''
            const stateLabel = pod.stepPhase || pod.phase || (pod.ready ? 'Ready' : 'Not Ready')
            let readyColor: string
            if (stateLabel === 'Failed' || stateLabel === 'Error') {
              readyColor = isDark ? 'text-red-400' : 'text-red-700'
            } else if (pod.ready || stateLabel === 'Succeeded') {
              readyColor = isDark ? 'text-emerald-400' : 'text-emerald-700'
            } else {
              readyColor = isDark ? 'text-amber-400' : 'text-amber-700'
            }
            return (
              <label key={pod.name} className={`flex items-center gap-2 px-3 py-2 ${palette.hoverBg}`}>
                <input
                  type="checkbox"
                  checked={selectedPods.has(pod.name)}
                  onChange={() => togglePod(pod.name)}
                  className={`w-3 h-3 rounded ${palette.borderLight} ${palette.elevatedBg} text-blue-500 focus:ring-blue-500 focus:ring-offset-0`}
                />
                <span className={`w-2 h-2 rounded-full ${dotBg}`} />
                <span className="min-w-0 flex-1">
                  <span className={`block truncate text-xs ${palette.textPrimary}`}>{primaryLabel}</span>
                  {secondaryLabel && <span className={`block truncate text-[10px] ${palette.textTertiary}`}>{secondaryLabel}</span>}
                </span>
                <span className={`text-xs ${readyColor}`}>
                  {stateLabel}
                </span>
              </label>
            )
          })}
        </PopoverSurface>
      </div>

      <ContainerSelect
        containers={allContainers}
        value={selectedContainer}
        onChange={setSelectedContainer}
        includeAll={allowAllContainers}
        isDark={isDark}
        initContainers={initContainers}
      />

      <LogRangeSelect
        value={logRange}
        onChange={handleRangeChange}
        lineOptions={WORKLOAD_LINE_OPTIONS}
        tooltip="How many logs to load per container — by line count or time range"
        isDark={isDark}
        disabled={sourceUnavailable || disableRangeSelect || !!fixedRangeReason}
        disabledReason={sourceUnavailable ? 'No log source is available yet' : disableRangeSelect ? 'The log range selector does not apply to this view' : fixedRangeReason || undefined}
      />
      </fieldset>
    </>
  )

  const streamBusy = isStreaming || connecting
  // While the auto-stream is opening (before it first settles), show the
  // loading state rather than the empty-logs placeholder.
  const isConnecting = willAutoStream && connecting && entries.length === 0

  return (
    <div className="flex h-full min-h-0 flex-col">
    {/* One status line. A notice says what the snapshot could not show, so it
        stays marked; the capture time alone is quiet. */}
    {(notice || initNotice || rangeCapNotice || capturedAt) && (
      <div
        role="status"
        className={`flex shrink-0 flex-wrap items-baseline gap-x-2 border-b border-theme-border px-3 py-1 text-xs ${notice || initNotice || rangeCapNotice ? 'bg-theme-elevated text-theme-text-secondary' : 'text-theme-text-tertiary'}`}
      >
        {capturedAt && <span className="whitespace-nowrap">Snapshot {new Date(capturedAt).toLocaleTimeString()}</span>}
        {[initNotice, notice, rangeCapNotice].filter((text): text is string => Boolean(text)).map((text, index) => (
          <span key={text} className="inline-flex min-w-0 items-baseline gap-2">
            {(capturedAt || index > 0) && <span aria-hidden>·</span>}
            <span className="inline-flex min-w-0 items-baseline gap-1.5">
              <AlertTriangle className={`h-3 w-3 shrink-0 self-center ${toneTextClass('degraded')}`} aria-hidden />
              <span>{text}</span>
              {text === initNotice && unshownBlocker && (
                <button type="button" onClick={() => setSelectedContainer(unshownBlocker)} className="whitespace-nowrap text-accent-text hover:underline">
                  Show its logs
                </button>
              )}
            </span>
          </span>
        ))}
      </div>
    )}
    {(fetchError || streamError) && entries.length > 0 && <div role="alert" className="shrink-0 border-b border-theme-border bg-theme-surface px-3 py-2 text-xs text-theme-text-secondary">{fetchError || streamError} · Previously loaded logs remain below.</div>}
    <div className="min-h-0 flex-1"><LogCore
      entries={filteredEntries}
      isFollowing={isFollowing}
      onFollowingChange={setFollowing}
      pendingLineCount={pendingLineCount}
      retainedLineCount={retainedLineCount}
      missingLineCount={missingLineCount}
      getRetainedEntries={getRetainedEntries}
      allEntries={entries}
      isLoading={isLoading || isConnecting}
      isStreaming={streamBusy}
      onStartStream={createStream ? handleStartStreaming : undefined}
      sourceUnavailable={sourceUnavailable}
      onStopStream={handleStopStreaming}
      onRefresh={loadLogs}
      onDownload={downloadLogs}
      onClear={handleClear}
      toolbarExtra={renderToolbarExtra}
      showPodName={showPodName}
      showContainerName={showContainerName}
      containerLabelWidth={containerWidth}
      emptyMessage={pods.length === 0 ? <>{emptySourceState || emptyMessage || 'No pods found'}{emptySourceAction}</> : emptyMessage || 'No logs available'}
      emptyCommand={emptyCommand}
      errorMessage={entries.length === 0 ? fetchError || streamError : null}
      forceDark={forceDark}
      defaultDark={defaultDark}
    /></div></div>
  )
}

function withoutPods(keys: ReadonlySet<string>, pods: ReadonlySet<string>): ReadonlySet<string> {
  const kept = [...keys].filter(key => !pods.has(key.slice(0, key.lastIndexOf('/'))))
  return kept.length === keys.size ? keys : new Set(kept)
}
