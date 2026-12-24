import { useState, useRef, useCallback, useEffect } from 'react'
import { handleSSEError } from '../../utils/log-format'

export interface LogStreamHandlers {
  /** Called when stream connects with parsed event data. setIsStreaming(true) is called automatically. */
  onConnected?: (data: unknown) => void
  /** Called for each log event with parsed event data */
  onLog: (data: unknown) => void
  /** Called when new pods are discovered during streaming (workload logs only) */
  onPodAdded?: (data: unknown) => void
  /** Called when pods are terminated during streaming (workload logs only) */
  onPodRemoved?: (data: unknown) => void
  /** A known Pod's status changed, e.g. an init container finished. Sent by newer Radars only. */
  onPodUpdated?: (data: unknown) => void
  /** Called when the set of sources the stream cannot read changes (workload logs only) */
  onNotice?: (data: unknown) => void
  /** Called when the server ends the stream cleanly */
  onEnd?: (data: unknown) => void
  /** Called when the stream reports an error (not on normal close after `end`) */
  onError?: (errorCode: string | null, data: Record<string, unknown> | null) => void
}

function parseErrorEventData(event: Event): Record<string, unknown> | null {
  if (!(event instanceof MessageEvent) || typeof event.data !== 'string') return null
  try {
    const data: unknown = JSON.parse(event.data)
    if (typeof data === 'object' && data !== null && !Array.isArray(data)) return data as Record<string, unknown>
  } catch {
    // Not JSON.
  }
  return null
}

function errorCodeOf(data: Record<string, unknown> | null): string | null {
  return data && typeof data.error_code === 'string' ? data.error_code : null
}

/**
 * Manages an SSE log stream: EventSource lifecycle, isStreaming state, cleanup.
 * Callers provide a factory function that creates the EventSource with current params.
 */
export function useLogStream(initialConnecting: boolean) {
  const [isStreaming, setIsStreaming] = useState(false)
  // Set when the connection fails (and not on a clean end — see endedRef).
  const [streamError, setStreamError] = useState<string | null>(null)
  // The server's error_code for that failure, when it sent one.
  const [streamErrorCode, setStreamErrorCode] = useState<string | null>(null)
  // True from a start attempt until the stream first settles (connected / end /
  // error / stop). Lets callers show a connecting spinner that won't reappear
  // after a clean end. An auto-stream viewer starts true so it paints the spinner
  // immediately instead of flashing the empty state.
  const [connecting, setConnecting] = useState(initialConnecting)
  const eventSourceRef = useRef<EventSource | null>(null)
  // EventSource fires a generic 'error' on the normal close that follows the
  // server's 'end'; this distinguishes a clean end from a real failure.
  const endedRef = useRef(false)
  const streamOpenRef = useRef(false)

  const stopStreaming = useCallback(() => {
    streamOpenRef.current = false
    eventSourceRef.current?.close()
    eventSourceRef.current = null
    setIsStreaming(false)
    setConnecting(false)
    setStreamError(null)
    setStreamErrorCode(null)
  }, [])

  const startStreaming = useCallback((
    create: () => EventSource,
    handlers: LogStreamHandlers,
    errorContext = 'Log stream error',
  ) => {
    streamOpenRef.current = true
    eventSourceRef.current?.close()
    endedRef.current = false
    setStreamError(null)
    setStreamErrorCode(null)
    setConnecting(true)
    const es = create()
    // Ignore events from a superseded source: closing/replacing an EventSource
    // (Stop, container switch, restart) can fire a late, async 'error' that
    // would otherwise corrupt the new stream's state or show a false failure.
    const isCurrent = () => eventSourceRef.current === es

    es.addEventListener('connected', (event) => {
      if (!isCurrent()) return
      setIsStreaming(true)
      setConnecting(false)
      if (handlers.onConnected) {
        try { handlers.onConnected(JSON.parse((event as MessageEvent).data)) } catch (e) {
          console.error('Failed to parse connected event:', e)
        }
      }
    })

    es.addEventListener('log', (event) => {
      if (!isCurrent()) return
      setConnecting(false)
      try { handlers.onLog(JSON.parse((event as MessageEvent).data)) } catch (e) {
        console.error('Failed to parse log event:', e)
      }
    })

    es.addEventListener('pod_added', (event) => {
      if (!isCurrent()) return
      if (handlers.onPodAdded) {
        try { handlers.onPodAdded(JSON.parse((event as MessageEvent).data)) } catch (e) {
          console.error('Failed to parse pod_added event:', e)
        }
      }
    })

    es.addEventListener('pod_updated', (event) => {
      if (!isCurrent()) return
      if (handlers.onPodUpdated) {
        try { handlers.onPodUpdated(JSON.parse((event as MessageEvent).data)) } catch (e) {
          console.error('Failed to parse pod_updated event:', e)
        }
      }
    })

    es.addEventListener('pod_removed', (event) => {
      if (!isCurrent()) return
      if (handlers.onPodRemoved) {
        try { handlers.onPodRemoved(JSON.parse((event as MessageEvent).data)) } catch (e) {
          console.error('Failed to parse pod_removed event:', e)
        }
      }
    })

    es.addEventListener('notice', (event) => {
      if (!isCurrent()) return
      if (handlers.onNotice) {
        try { handlers.onNotice(JSON.parse((event as MessageEvent).data)) } catch (e) {
          console.error('Failed to parse notice event:', e)
        }
      }
    })

    es.addEventListener('end', (event) => {
      if (!isCurrent()) return
      endedRef.current = true
      streamOpenRef.current = false
      setIsStreaming(false)
      setConnecting(false)
      if (handlers.onEnd) {
        try { handlers.onEnd(JSON.parse((event as MessageEvent).data)) } catch (e) {
          console.error('Failed to parse end event:', e)
        }
      }
    })

    es.addEventListener('error', (event) => {
      if (!isCurrent()) { es.close(); return }
      streamOpenRef.current = false
      setIsStreaming(false)
      setConnecting(false)
      es.close()
      // The browser fires 'error' on the normal close that follows a clean
      // 'end'; that's not a failure, so don't log it or surface it.
      if (endedRef.current) return
      const data = parseErrorEventData(event)
      const code = errorCodeOf(data)
      setStreamError(handleSSEError(event, errorContext, () => {}))
      setStreamErrorCode(code)
      handlers.onError?.(code, data)
    })

    eventSourceRef.current = es
  }, [])

  // Cleanup on unmount
  useEffect(() => () => { streamOpenRef.current = false; eventSourceRef.current?.close() }, [])

  return { isStreaming, streamError, streamErrorCode, connecting, streamOpenRef, startStreaming, stopStreaming }
}
