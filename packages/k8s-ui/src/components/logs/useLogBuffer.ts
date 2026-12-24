import { useState, useRef, useCallback, useMemo } from 'react'
import { isLogfmt } from '../../utils/log-format'
import { detectLevel, type LevelSource, type LogLevel } from '../../utils/log-level'

export type { LevelSource, LogLevel }
export { detectLogLevel } from '../../utils/log-level'

export interface LogEntry {
  sourceLabel?: string
  id: number
  timestamp: string
  content: string
  container: string
  pod?: string
  /**
   * Index into the current palette's `podColors` array. Stored as an index
   * (not a resolved class) so the pod-label color can re-theme when the
   * viewer's isDark state toggles at runtime.
   */
  podColorIndex?: number
  /** The line's container was an init container or native sidecar of its Pod when it arrived. */
  containerRole?: 'init' | 'sidecar'
  level: LogLevel
  levelSource: LevelSource
  isJson: boolean
  isLogfmt: boolean
}

export const MAX_BUFFER_SIZE = 10_000

type BufferedEntry = LogEntry & { source: string }

/**
 * Trims to the buffer limit. Lines of Pods that are gone go first: those with an
 * id below the Pod name's entry in goneBefore. After that the sources holding
 * the most lose their oldest lines, so a busy container can't push out all of
 * a quiet one's.
 */
function trimToLimit(entries: BufferedEntry[], goneBefore?: ReadonlyMap<string, number>): BufferedEntry[] {
  let excess = entries.length - MAX_BUFFER_SIZE
  if (excess <= 0) return entries
  if (goneBefore?.size) {
    entries = entries.filter(({ id, pod }) => {
      if (excess === 0 || !pod || id >= (goneBefore.get(pod) ?? 0)) return true
      excess--
      return false
    })
    if (excess === 0) return entries
  }
  const counts = new Map<string, number>()
  for (const { source } of entries) counts.set(source, (counts.get(source) ?? 0) + 1)
  let room = MAX_BUFFER_SIZE
  let sourcesLeft = counts.size
  let share = 0
  for (const count of [...counts.values()].sort((a, b) => a - b)) {
    share = Math.floor(room / sourcesLeft)
    if (count > share) break
    room -= count
    sourcesLeft--
  }
  return entries.filter(({ source }) => {
    const count = counts.get(source)!
    if (count <= share) return true
    counts.set(source, count - 1)
    return false
  })
}

function isJsonContent(content: string): boolean {
  const trimmed = content.trimStart()
  return trimmed[0] === '{' && trimmed[trimmed.length - 1] === '}'
}

type RawLogEntry = Omit<LogEntry, 'id' | 'level' | 'levelSource' | 'isJson' | 'isLogfmt'>

interface UseLogBufferReturn {
  entries: LogEntry[]
  isFollowing: boolean
  retainedLineCount: number
  missingLineCount: number
  getRetainedEntries: () => LogEntry[]
  pendingLineCount: number
  setFollowing: (following: boolean) => void
  /** Makes a Pod's lines the first to be dropped, including lines that still arrive after its removal. */
  markPodGone: (pod: string) => void
  /** Ends that for new lines when a Pod with the same name appears. */
  markPodAdded: (pod: string) => void
  append: (entry: RawLogEntry) => void
  appendBatch: (entries: RawLogEntry[]) => void
  set: (entries: RawLogEntry[]) => void
  clear: () => void
}

export function useLogBuffer(): UseLogBufferReturn {
  const [buffer, setBuffer] = useState<{ latest: BufferedEntry[]; reading: BufferedEntry[] | null }>({ latest: [], reading: null })
  const idCounter = useRef(0)
  const pendingRef = useRef<RawLogEntry[]>([])
  const rafRef = useRef<number | null>(null)
  const goneBeforeRef = useRef<ReadonlyMap<string, number>>(new Map())

  const enrichEntry = useCallback((raw: RawLogEntry): BufferedEntry => {
    const isJ = isJsonContent(raw.content)
    const detected = detectLevel(raw.content)
    return {
      ...raw,
      id: idCounter.current++,
      source: `${raw.pod ?? ''}/${raw.container}`,
      level: detected.level,
      levelSource: detected.source,
      isJson: isJ,
      isLogfmt: !isJ && isLogfmt(raw.content),
    }
  }, [])

  const flushPending = useCallback(() => {
    rafRef.current = null
    const batch = pendingRef.current
    if (batch.length === 0) return
    pendingRef.current = []
    const enriched = batch.map(enrichEntry)
    const goneBefore = goneBeforeRef.current

    setBuffer(prev => {
      const combined = [...prev.latest, ...enriched]
      const latest = trimToLimit(combined, goneBefore)
      // Keep appending while the reader's window fits. Once eviction begins,
      // retain that window rather than replacing the lines being read.
      const reading = prev.reading === null ? null
        : prev.reading === prev.latest && combined.length <= MAX_BUFFER_SIZE ? latest : prev.reading
      return { latest, reading }
    })
  }, [enrichEntry])

  const append = useCallback((entry: RawLogEntry) => {
    pendingRef.current.push(entry)
    // Hidden tabs can stop delivering animation frames while logs still arrive.
    if (pendingRef.current.length >= MAX_BUFFER_SIZE) {
      if (rafRef.current !== null) cancelAnimationFrame(rafRef.current)
      flushPending()
      return
    }
    if (rafRef.current === null) {
      rafRef.current = requestAnimationFrame(flushPending)
    }
  }, [flushPending])

  const appendBatch = useCallback((batch: RawLogEntry[]) => {
    for (const entry of batch) append(entry)
  }, [append])

  const set = useCallback((rawEntries: RawLogEntry[]) => {
    // Cancel any pending RAF
    if (rafRef.current !== null) {
      cancelAnimationFrame(rafRef.current)
      rafRef.current = null
    }
    pendingRef.current = []
    goneBeforeRef.current = new Map()
    setBuffer({ latest: trimToLimit(rawEntries.map(enrichEntry)), reading: null })
  }, [enrichEntry])

  const clear = useCallback(() => {
    if (rafRef.current !== null) {
      cancelAnimationFrame(rafRef.current)
      rafRef.current = null
    }
    pendingRef.current = []
    goneBeforeRef.current = new Map()
    setBuffer({ latest: [], reading: null })
  }, [])

  const markPodGone = useCallback((pod: string) => {
    goneBeforeRef.current = new Map(goneBeforeRef.current).set(pod, Infinity)
  }, [])

  const markPodAdded = useCallback((pod: string) => {
    if (goneBeforeRef.current.get(pod) !== Infinity) return
    goneBeforeRef.current = new Map(goneBeforeRef.current).set(pod, idCounter.current + pendingRef.current.length)
  }, [])

  const setFollowing = useCallback((following: boolean) => {
    setBuffer(prev => {
      if (following) return prev.reading === null ? prev : { ...prev, reading: null }
      return prev.reading === null ? { ...prev, reading: prev.latest } : prev
    })
  }, [])

  const entries = buffer.reading ?? buffer.latest
  const readingLastId = entries.at(-1)?.id ?? -1
  const pendingLineCount = (buffer.latest.at(-1)?.id ?? -1) - readingLastId
  const newerEntries = useMemo(
    () => entries === buffer.latest ? [] : buffer.latest.filter(entry => entry.id > readingLastId),
    [entries, buffer.latest, readingLastId],
  )
  const retainedLineCount = entries.length + newerEntries.length
  const missingLineCount = pendingLineCount - newerEntries.length
  const getRetainedEntries = useCallback(() => newerEntries.length === 0 ? entries : [...entries, ...newerEntries], [entries, newerEntries])
  return { entries, retainedLineCount, missingLineCount, getRetainedEntries, isFollowing: buffer.reading === null, pendingLineCount, setFollowing, markPodGone, markPodAdded, append, appendBatch, set, clear }
}
