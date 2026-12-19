import { useEffect, useLayoutEffect, useRef, useCallback, useState, type ReactNode } from 'react'
import { Terminal as XTerm } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import { WebLinksAddon } from '@xterm/addon-web-links'
import '@xterm/xterm/css/xterm.css'
import { RefreshCw } from 'lucide-react'
import { clsx } from 'clsx'
import { setupTerminalClipboard, copyTerminalSelection } from './terminalClipboard'
import { TerminalClipboardToolbar } from './TerminalClipboardToolbar'
import { showApiError, showApiNotice } from '../ui/Toast'
import { useMultilinePasteConfirm } from './useMultilinePasteConfirm'
import { attachTerminalKeys } from './terminalKeys'
import { useTerminalSearch } from './useTerminalSearch'
import { useTerminalCopyOnSelect } from './terminalPreferences'
import { useTerminalFont } from './useTerminalFont'
import { TerminalSearchBar, TerminalSearchButton } from './TerminalSearchBar'
import { toneTextClass } from '../ui/status-tone'

export interface LocalTerminalSessionInfo {
  context: string
  kubeconfigIsolated: boolean
}

export interface LocalTerminalTabProps {
  isActive?: boolean
  /** Returns the WebSocket URL for the local terminal session */
  createSession: () => Promise<{ wsUrl: string }>
  /** Command to send once per mounted terminal after a connection opens */
  initialCommand?: string
  canConnect?: () => boolean
  onConnectionError?: () => void
  onSessionInfo?: (info: LocalTerminalSessionInfo | null) => void
  toolbarExtra?: ReactNode
}

export function LocalTerminalTab({
  isActive = true,
  createSession,
  initialCommand,
  canConnect,
  onConnectionError,
  onSessionInfo,
  toolbarExtra,
}: LocalTerminalTabProps) {
  const terminalRef = useRef<HTMLDivElement>(null)
  const xtermRef = useRef<XTerm | null>(null)
  const fitAddonRef = useRef<FitAddon | null>(null)
  const wsRef = useRef<WebSocket | null>(null)
  const cleanupRef = useRef<(() => void) | undefined>(undefined)
  const connectionAttemptRef = useRef(0)
  const initialCommandSentRef = useRef(false)
  const createSessionRef = useRef(createSession)
  const onSessionInfoRef = useRef(onSessionInfo)
  const canConnectRef = useRef(canConnect)
  const onConnectionErrorRef = useRef(onConnectionError)
  useLayoutEffect(() => { createSessionRef.current = createSession }, [createSession])
  useLayoutEffect(() => { onSessionInfoRef.current = onSessionInfo }, [onSessionInfo])
  useLayoutEffect(() => { canConnectRef.current = canConnect }, [canConnect])
  useLayoutEffect(() => { onConnectionErrorRef.current = onConnectionError }, [onConnectionError])
  const [isConnected, setIsConnected] = useState(false)
  const [isConnecting, setIsConnecting] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [hasSelection, setHasSelection] = useState(false)
  const connectAllowed = canConnect?.() !== false
  const { confirmPaste, pasteDialog } = useMultilinePasteConfirm()
  const search = useTerminalSearch(isActive)
  const { getState: copyOnSelect } = useTerminalCopyOnSelect()
  const terminalFont = useTerminalFont()
  const terminalFontRef = useRef(terminalFont)
  useLayoutEffect(() => { terminalFontRef.current = terminalFont }, [terminalFont])
  const { attach: attachSearch, open: openSearch, restoreFocus } = search

  const handleCopy = useCallback(() => {
    if (xtermRef.current) copyTerminalSelection(xtermRef.current)
  }, [])

  useEffect(() => {
    const xterm = xtermRef.current
    if (!xterm) return
    xterm.options.fontFamily = terminalFont.fontFamily
    xterm.options.fontSize = terminalFont.fontSize
    const dimensions = fitAddonRef.current?.proposeDimensions()
    if (dimensions) xterm.resize(dimensions.cols, dimensions.rows)
  }, [terminalFont.fontFamily, terminalFont.fontSize])

  const connect = useCallback(() => {
    if (!terminalRef.current) return

    if (canConnectRef.current && !canConnectRef.current()) {
      setIsConnecting(false)
      return
    }

    const attempt = ++connectionAttemptRef.current
    onSessionInfoRef.current?.(null)
    setIsConnecting(true)
    setError(null)

    // Clean up existing terminal and connection
    cleanupRef.current?.()
    xtermRef.current?.dispose()
    wsRef.current?.close()

    const xterm = new XTerm({
      cursorBlink: true,
      fontFamily: terminalFontRef.current.fontFamily,
      fontSize: terminalFontRef.current.fontSize,
      lineHeight: 1.2,
      // Search highlights use xterm's decoration API, which is still marked proposed.
      allowProposedApi: true,
      theme: {
        background: '#0f172a',
        foreground: '#e2e8f0',
        cursor: '#60a5fa',
        cursorAccent: '#0f172a',
        selectionBackground: '#3b82f680',
        black: '#1e293b',
        red: '#f87171',
        green: '#4ade80',
        yellow: '#facc15',
        blue: '#60a5fa',
        magenta: '#c084fc',
        cyan: '#22d3ee',
        white: '#f1f5f9',
        brightBlack: '#475569',
        brightRed: '#fca5a5',
        brightGreen: '#86efac',
        brightYellow: '#fde047',
        brightBlue: '#93c5fd',
        brightMagenta: '#d8b4fe',
        brightCyan: '#67e8f9',
        brightWhite: '#f8fafc',
      },
    })

    const fitAddon = new FitAddon()
    const webLinksAddon = new WebLinksAddon()
    xterm.loadAddon(fitAddon)
    xterm.loadAddon(webLinksAddon)
    xterm.open(terminalRef.current)

    xtermRef.current = xterm
    fitAddonRef.current = fitAddon

    setHasSelection(false)
    const disposeClipboard = setupTerminalClipboard(xterm, terminalRef.current, {
      confirmPaste,
      onSelectionChange: setHasSelection,
      copyOnSelect,
      onCopyError: () => showApiError('Could not copy the selection. Check clipboard access before pasting.'),
      onCopyPending: () => showApiNotice('Selection not copied. Account information is unavailable.', 'Wait for it to load, or switch to another tab or window and back to retry.', 'warning'),
    })
    const detachSearch = attachSearch(xterm)
    attachTerminalKeys(xterm, { onFind: openSearch })

    const doFit = (ws?: WebSocket) => {
      const dims = fitAddon.proposeDimensions()
      if (dims) xterm.resize(dims.cols, dims.rows)
      const conn = ws ?? wsRef.current
      if (conn?.readyState === WebSocket.OPEN) {
        conn.send(JSON.stringify({ type: 'resize', rows: xterm.rows, cols: xterm.cols }))
      }
    }

    requestAnimationFrame(() => {
      doFit()
      setTimeout(doFit, 100)
    })

    // Attach ResizeObserver synchronously — before createSession() resolves.
    // The dock's expand animation runs concurrently with session creation, so
    // a late-attached observer would miss its size changes and leave the
    // terminal stuck at whatever dimensions it had when the dock was still
    // collapsing. Debounced to coalesce animation frames.
    let resizeTimeout: ReturnType<typeof setTimeout> | null = null
    let lastWidth = 0
    let lastHeight = 0
    const resizeObserver = new ResizeObserver((entries) => {
      const entry = entries[0]
      if (!entry) return
      const { width, height } = entry.contentRect
      if (Math.abs(width - lastWidth) < 5 && Math.abs(height - lastHeight) < 5) return
      lastWidth = width
      lastHeight = height
      if (resizeTimeout) clearTimeout(resizeTimeout)
      resizeTimeout = setTimeout(() => {
        if (!fitAddonRef.current || !xtermRef.current) return
        const dims = fitAddonRef.current.proposeDimensions()
        if (dims) xtermRef.current.resize(dims.cols, dims.rows)
        const conn = wsRef.current
        if (conn?.readyState === WebSocket.OPEN) {
          conn.send(JSON.stringify({ type: 'resize', rows: xtermRef.current.rows, cols: xtermRef.current.cols }))
        }
      }, 100)
    })
    resizeObserver.observe(terminalRef.current)
    cleanupRef.current = () => {
      resizeObserver.disconnect()
      disposeClipboard()
      detachSearch()
    }

    createSessionRef.current()
      .then(({ wsUrl }) => {
        if (attempt !== connectionAttemptRef.current) return
        const ws = new WebSocket(wsUrl)
        wsRef.current = ws

        ws.onopen = () => {
          if (attempt !== connectionAttemptRef.current) return
          setIsConnected(true)
          setIsConnecting(false)
          doFit(ws)
          restoreFocus()
          if (initialCommand && !initialCommandSentRef.current) {
            // Small delay to let the shell prompt initialize
            setTimeout(() => {
              if (attempt === connectionAttemptRef.current && !initialCommandSentRef.current && ws.readyState === WebSocket.OPEN) {
                ws.send(JSON.stringify({ type: 'input', data: initialCommand + '\n' }))
                initialCommandSentRef.current = true
              }
            }, 300)
          }
        }

        ws.onmessage = (event) => {
          if (attempt !== connectionAttemptRef.current) return
          let msg: { type: 'output' | 'error' | 'exit'; data?: string } | ({ type: 'session' } & LocalTerminalSessionInfo)
          try {
            msg = JSON.parse(event.data as string)
          } catch {
            xterm.write(event.data as string)
            return
          }
          if (msg.type === 'session') {
            onSessionInfoRef.current?.({ context: msg.context, kubeconfigIsolated: msg.kubeconfigIsolated })
          } else if (msg.type === 'output' && msg.data) {
            xterm.write(msg.data)
          } else if (msg.type === 'exit') {
            xterm.write('\r\n\x1b[2m[Process exited]\x1b[0m\r\n')
          } else if (msg.type === 'error' && msg.data) {
            setError(msg.data)
            setIsConnected(false)
          }
        }

        ws.onerror = () => {
          if (attempt !== connectionAttemptRef.current) return
          onConnectionErrorRef.current?.()
          setError((prev) => prev || 'Connection error')
          setIsConnected(false)
          setIsConnecting(false)
        }

        ws.onclose = () => {
          if (attempt !== connectionAttemptRef.current) return
          setIsConnected(false)
          setIsConnecting(false)
          xterm.write('\r\n\x1b[31mConnection closed\x1b[0m\r\n')
        }

        xterm.onData((data: string) => {
          if (ws.readyState === WebSocket.OPEN) {
            ws.send(JSON.stringify({ type: 'input', data }))
          }
        })
      })
      .catch((err) => {
        if (attempt !== connectionAttemptRef.current) return
        setError(err instanceof Error ? err.message : 'Failed to connect')
        setIsConnecting(false)
      })
  }, [attachSearch, openSearch, restoreFocus])

  useEffect(() => {
    connect()
    return () => {
      connectionAttemptRef.current++
      cleanupRef.current?.()
      wsRef.current?.close()
      xtermRef.current?.dispose()
    }
  }, [connect])

  // Refit when tab becomes active
  useEffect(() => {
    if (isActive && fitAddonRef.current && xtermRef.current) {
      const dims = fitAddonRef.current.proposeDimensions()
      if (dims) xtermRef.current.resize(dims.cols, dims.rows)
      restoreFocus()
    }
  }, [isActive, restoreFocus])

  return (
    <div className="relative h-full w-full bg-theme-base overflow-hidden">
      {/* Mini toolbar */}
      <div className="h-8 flex items-center gap-2 px-2 bg-theme-surface/50 border-b border-theme-border/50">
        <span
          title={isConnected ? 'Connected' : isConnecting ? 'Connecting...' : 'Disconnected'}
          className={clsx(
            'w-2 h-2 shrink-0 rounded-full',
            isConnected ? 'bg-green-500' : isConnecting ? 'bg-yellow-500 animate-pulse' : 'bg-red-500'
          )}
        />
        <span className="shrink-0 text-xs text-theme-text-tertiary">Local Terminal</span>
        {toolbarExtra}

        {!isConnected && !isConnecting && (
          <button
            onClick={connect}
            disabled={!connectAllowed}
            className="shrink-0 whitespace-nowrap flex items-center gap-1 px-2 py-0.5 text-xs text-theme-text-tertiary enabled:hover:text-theme-text-primary enabled:hover:bg-theme-elevated disabled:opacity-50 disabled:cursor-not-allowed rounded"
          >
            <RefreshCw className="w-3 h-3" />
            Reconnect
          </button>
        )}

        {!error && (
          <TerminalClipboardToolbar
            hasSelection={hasSelection}
            onCopy={handleCopy}
            leading={<TerminalSearchButton onClick={openSearch} />}
          />
        )}
      </div>

      {/* Terminal or error */}
      <div ref={terminalRef} className="absolute top-8 left-0 right-0 bottom-0 bg-[#0f172a] [&_.xterm-viewport]:!bg-[#0f172a]" />
      {error && (
        <div key="error" className="absolute top-8 left-0 right-0 bottom-0 flex flex-col items-center justify-center p-4 text-center bg-theme-base">
          <div className={clsx(toneTextClass('unhealthy'), 'mb-2 text-sm')}>Failed to connect</div>
          <div className="text-xs text-theme-text-secondary mb-3">{error}</div>
          <button
            onClick={connect}
            disabled={!connectAllowed}
            className="flex items-center gap-2 px-3 py-1.5 btn-brand text-xs rounded disabled:opacity-50 disabled:cursor-not-allowed"
          >
            <RefreshCw className="w-3 h-3" />
            Retry
          </button>
        </div>
      )}
      {!error && <TerminalSearchBar search={search} />}
      {pasteDialog}
    </div>
  )
}
