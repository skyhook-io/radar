import { createContext, useContext, useState, useCallback, ReactNode, useEffect, useRef } from 'react'
import { RawErrorDetails } from './RawErrorDetails'
import { DURATION_TOAST_EXIT } from '../../utils/animation'
import { Check, Terminal, X, AlertTriangle, Info } from 'lucide-react'
import { clsx } from 'clsx'

interface Toast {
  id: string
  message: string
  rawDetail?: string
  detail?: string
  command?: string
  type?: 'success' | 'info' | 'warning' | 'error'
  position?: { x: number; y: number }
  dismissing?: boolean
  action?: { label: string; icon?: ReactNode; onClick: () => void }
  onDetailClick?: () => void
  // Milliseconds before auto-dismiss; 0 keeps the toast until it is replaced
  // or dismissed. Errors default to 10s, everything else to 7s.
  duration?: number
  // Bumped on every show, so a toast replaced by ID restarts its timer.
  shown: number
}

type ToastOptions = Omit<Toast, 'id' | 'message' | 'dismissing' | 'shown'> & {
  id?: string
}

type NoticeOptions = Pick<ToastOptions, 'id' | 'duration' | 'action'>

interface ToastContextType {
  showToast: (message: string, options?: ToastOptions) => void
  showCopied: (command: string, label?: string, event?: React.MouseEvent) => void
  showError: (message: string, detail?: string, rawDetail?: string) => void
  showSuccess: (message: string, detail?: string, action?: Toast['action'], onDetailClick?: () => void) => void
  /** Removes the toast shown with this id, if it is still on screen. */
  dismissToast: (id: string) => void
}

const ToastContext = createContext<ToastContextType | null>(null)

// Singleton pattern for showing toasts outside React components (e.g., in API error handlers)
class ToastManager {
  private static instance: ToastManager
  private showErrorFn: ((message: string, detail?: string, rawDetail?: string) => void) | null = null
  private showSuccessFn: ((message: string, detail?: string, action?: Toast['action'], onDetailClick?: () => void) => void) | null = null
  private showToastFn: ToastContextType['showToast'] | null = null

  static getInstance(): ToastManager {
    if (!ToastManager.instance) {
      ToastManager.instance = new ToastManager()
    }
    return ToastManager.instance
  }

  register(showError: typeof this.showErrorFn, showSuccess: typeof this.showSuccessFn, showToast: ToastContextType['showToast']) {
    this.showErrorFn = showError
    this.showSuccessFn = showSuccess
    this.showToastFn = showToast
  }

  unregister() {
    this.showErrorFn = null
    this.showSuccessFn = null
    this.showToastFn = null
  }

  showError(message: string, detail?: string, rawDetail?: string) {
    this.showErrorFn ? this.showErrorFn(message, detail, rawDetail) : console.error('[Toast]', message, detail)
  }

  showSuccess(message: string, detail?: string, action?: Toast['action'], onDetailClick?: () => void) {
    this.showSuccessFn ? this.showSuccessFn(message, detail, action, onDetailClick) : console.log('[Toast]', message, detail)
  }

  showNotice(message: string, detail: string | undefined, type: 'warning' | 'info', options?: NoticeOptions) {
    this.showToastFn ? this.showToastFn(message, { ...options, detail, type }) : console.warn('[Toast]', message, detail)
  }
}

const toastManager = ToastManager.getInstance()

export function showApiError(message: string, detail?: string, rawDetail?: string) {
  toastManager.showError(message, detail, rawDetail)
}

export function showApiSuccess(message: string, detail?: string, action?: Toast['action'], onDetailClick?: () => void) {
  toastManager.showSuccess(message, detail, action, onDetailClick)
}

export function showApiNotice(message: string, detail: string | undefined, type: 'warning' | 'info', options?: NoticeOptions) {
  toastManager.showNotice(message, detail, type, options)
}

export function useToast() {
  const context = useContext(ToastContext)
  if (!context) {
    throw new Error('useToast must be used within ToastProvider')
  }
  return context
}

export function ToastProvider({ children }: { children: ReactNode }) {
  const [toasts, setToasts] = useState<Toast[]>([])
  const timers = useRef(new Map<string, ReturnType<typeof setTimeout>>())

  const activeShows = useRef(new Map<string, number>())

  const animateDismiss = useCallback((id: string, shown = activeShows.current.get(id)) => {
    if (shown === undefined || activeShows.current.get(id) !== shown) return
    clearTimeout(timers.current.get(id))
    setToasts(prev => prev.map(t => t.id === id ? { ...t, dismissing: true } : t))
    timers.current.set(id, setTimeout(() => {
      if (activeShows.current.get(id) !== shown) return
      setToasts(prev => prev.filter(t => t.id !== id))
      timers.current.delete(id)
      activeShows.current.delete(id)
    }, DURATION_TOAST_EXIT))
  }, [])

  const showSeq = useRef(0)
  const showToast = useCallback((message: string, options?: ToastOptions) => {
    const { id = Math.random().toString(36).slice(2), ...toastOptions } = options ?? {}
    const toast: Toast = { id, message, ...toastOptions, shown: ++showSeq.current }

    activeShows.current.set(id, toast.shown)
    clearTimeout(timers.current.get(id))
    timers.current.delete(id)
    setToasts(prev => prev.some(t => t.id === id)
      ? prev.map(t => t.id === id ? toast : t)
      : [...prev, toast])
  }, [])

  useEffect(() => {
    const activeTimers = timers.current
    return () => {
      activeTimers.forEach(clearTimeout)
      activeTimers.clear()
    }
  }, [])

  const showCopied = useCallback((command: string, label?: string, event?: React.MouseEvent) => {
    navigator.clipboard.writeText(command)

    // Get position from click event
    let position: { x: number; y: number } | undefined
    if (event) {
      const rect = (event.currentTarget as HTMLElement).getBoundingClientRect()
      position = { x: rect.left, y: rect.bottom + 8 }
    }

    showToast(label || 'Copied to clipboard', { command, type: 'success', position })
  }, [showToast])

  const showError = useCallback((message: string, detail?: string, rawDetail?: string) => {
    showToast(message, { detail, rawDetail, type: 'error' })
  }, [showToast])

  const showSuccess = useCallback((message: string, detail?: string, action?: Toast['action'], onDetailClick?: () => void) => {
    showToast(message, { detail, type: 'success', action, onDetailClick })
  }, [showToast])

  const dismissToast = useCallback((id: string) => {
    animateDismiss(id)
  }, [animateDismiss])

  // Wire up singleton for use outside React components
  useEffect(() => {
    toastManager.register(showError, showSuccess, showToast)
    return () => toastManager.unregister()
  }, [showError, showSuccess, showToast])

  return (
    <ToastContext.Provider value={{ showToast, showCopied, showError, showSuccess, dismissToast }}>
      {children}

      {/* Render toasts */}
      {toasts.map(toast => (
        <ToastItem key={toast.id} toast={toast} onDismiss={animateDismiss} />
      ))}
    </ToastContext.Provider>
  )
}

// Above every dialog and overlay layer (the highest is z-[130]) so an error
// raised from inside an open dialog stays visible. Tooltips stay above toasts.
const TOAST_Z_INDEX = 200

/** Set on the root element by a bar floating at the bottom edge. */
export const TOAST_BOTTOM_INSET_VAR = '--toast-bottom-inset'

const TOAST_RIGHT_INSET_VAR = '--toast-right-inset'
const TOAST_RIGHT = `var(${TOAST_RIGHT_INSET_VAR}, 16px)`

// Clears React Flow's 15px margin and 28px buttons.
const GRAPH_CONTROLS_WIDTH = 56
const TOAST_MIN_WIDTH = 320

/** Keeps toasts left of the controls in a graph's bottom-right corner, also when a
 *  docked panel moves the graph. A window too narrow for that keeps the default place. */
export function useToastRightInset(graph: HTMLElement | null) {
  useEffect(() => {
    if (!graph) return
    const { style } = document.documentElement
    const place = () => {
      const { right } = graph.getBoundingClientRect()
      const inset = Math.max(0, Math.round(window.innerWidth - right)) + GRAPH_CONTROLS_WIDTH
      if (window.innerWidth - inset - 16 < TOAST_MIN_WIDTH) style.removeProperty(TOAST_RIGHT_INSET_VAR)
      else style.setProperty(TOAST_RIGHT_INSET_VAR, `${inset}px`)
    }
    place()
    const observer = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(place)
    observer?.observe(graph)
    window.addEventListener('resize', place)
    return () => {
      observer?.disconnect()
      window.removeEventListener('resize', place)
      style.removeProperty(TOAST_RIGHT_INSET_VAR)
    }
  }, [graph])
}

function ToastItem({ toast, onDismiss }: { toast: Toast; onDismiss: (id: string, shown: number) => void }) {
  const [detailsOpen, setDetailsOpen] = useState(false)
  const [hovered, setHovered] = useState(false)
  const [focused, setFocused] = useState(false)
  const toastRef = useRef<HTMLDivElement>(null)
  const duration = toast.duration ?? (toast.type === 'error' ? 10000 : 7000)
  const remaining = useRef(duration)
  // A replacement starts over: full duration, details collapsed (it may have
  // none, which would leave the pause with no control to end it).
  useEffect(() => {
    remaining.current = duration
    setDetailsOpen(false)
    setFocused(toastRef.current?.contains(document.activeElement) ?? false)
  }, [toast.shown, duration])
  useEffect(() => {
    if (duration <= 0 || hovered || focused || detailsOpen || toast.dismissing) return
    const started = Date.now()
    const timer = setTimeout(() => onDismiss(toast.id, toast.shown), remaining.current)
    return () => {
      clearTimeout(timer)
      remaining.current = Math.max(0, remaining.current - (Date.now() - started))
    }
  }, [hovered, focused, detailsOpen, toast.dismissing, onDismiss, toast.id, toast.shown, duration])
  // Calculate position - either near button or default to bottom-right
  const style: React.CSSProperties = toast.position
    ? {
        position: 'fixed',
        left: Math.min(toast.position.x, window.innerWidth - 520),
        top: toast.position.y,
        zIndex: TOAST_Z_INDEX,
      }
    : {
        position: 'fixed',
        bottom: `var(${TOAST_BOTTOM_INSET_VAR}, 16px)`,
        right: TOAST_RIGHT,
        maxWidth: `calc(100vw - 16px - ${TOAST_RIGHT})`,
        zIndex: TOAST_Z_INDEX,
      }

  const isError = toast.type === 'error'
  const isSuccess = toast.type === 'success'
  const isNotice = toast.type === 'info' || toast.type === 'warning'
  // Error and success toasts keep a dark surface in both themes, so nested
  // panels tint from the toast's text tone; theme surfaces turn near-white in
  // light mode.
  const textTone = isError ? 'text-red-200' : isSuccess ? 'text-emerald-50' : 'text-theme-text-primary'

  return (
    <div
      ref={toastRef}
      role="status"
      className={clsx(
        'flex items-start gap-3 p-4 rounded-lg shadow-2xl border backdrop-blur-sm',
        'w-[480px] max-w-[calc(100vw-32px)]',
        toast.rawDetail && 'max-h-[calc(100dvh-32px)] overflow-y-auto',
        toast.dismissing ? 'animate-out' : 'animate-in',
        isError
          ? 'bg-red-950 border-red-800/60'
          : isSuccess
            ? 'bg-emerald-950 border-emerald-800/50'
            : 'bg-theme-surface border-theme-border'
      )}
      style={style}
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => setHovered(false)}
      onFocusCapture={() => setFocused(true)}
      onBlurCapture={(event) => { if (!event.currentTarget.contains(event.relatedTarget)) setFocused(false) }}
    >
      {/* Icon */}
      <div className={clsx(
        'w-8 h-8 rounded-full flex items-center justify-center shrink-0',
        isError ? 'bg-red-500/20' :
        isSuccess ? 'bg-emerald-500/20' :
        toast.type === 'warning' ? 'bg-amber-500/20' : 'bg-blue-500/20'
      )}>
        {isError ? (
          <AlertTriangle className="w-4 h-4 text-red-400" />
        ) : toast.type === 'warning' ? (
          <AlertTriangle className="w-4 h-4 text-amber-400" />
        ) : toast.type === 'info' ? (
          <Info className="w-4 h-4 text-blue-400" />
        ) : toast.command ? (
          <Terminal className={clsx('w-4 h-4', isSuccess ? 'text-emerald-400' : 'text-blue-400')} />
        ) : (
          <Check className="w-4 h-4 text-emerald-400" />
        )}
      </div>

      {/* Content */}
      <div className="flex-1 min-w-0">
        <div className="flex items-center gap-2">
          <span className={clsx('min-w-0 text-sm font-medium [overflow-wrap:anywhere]', textTone)}>
            {toast.message}
          </span>
          {!isError && !isNotice && !toast.action && <Check className={clsx('w-3.5 h-3.5 shrink-0', isSuccess ? 'text-emerald-400' : 'text-green-400')} />}
        </div>
        {toast.detail && (
          toast.onDetailClick ? (
            <button
              onClick={toast.onDetailClick}
              className={clsx(
                'mt-1.5 block text-xs font-mono break-words text-left rounded px-1.5 py-1 -ml-1.5 transition-colors',
                isError
                  ? 'text-red-300 hover:bg-red-900/50'
                  : isSuccess
                    ? 'text-emerald-300/90 hover:text-emerald-200 hover:bg-emerald-900/50'
                    : 'text-theme-text-secondary hover:bg-theme-elevated'
              )}
              title="Click to open file"
            >
              {toast.detail}
            </button>
          ) : (
            <p
              tabIndex={toast.rawDetail ? 0 : undefined}
              className={clsx(
                'mt-1 whitespace-pre-line text-xs [overflow-wrap:anywhere]',
                'overflow-y-auto', toast.rawDetail ? 'max-h-[min(8rem,25dvh)]' : 'max-h-[40dvh]',
                isError ? 'text-red-300/80' : isSuccess ? 'text-emerald-300/80' : 'text-theme-text-secondary',
              )}
            >
              {toast.detail}
            </p>
          )
        )}
        {toast.rawDetail && (
          <div className={clsx('mt-2 rounded bg-current/10 p-2', textTone)}>
            <RawErrorDetails key={toast.shown} detail={toast.rawDetail} onOpenChange={setDetailsOpen} />
          </div>
        )}
        {toast.command && (
          <code className="block mt-1.5 text-xs text-theme-text-secondary font-mono bg-theme-well rounded px-2 py-1.5 whitespace-pre-wrap break-all">
            {toast.command}
          </code>
        )}
        {toast.action && (
          <button
            onClick={toast.action.onClick}
            className={clsx(
              'mt-2.5 inline-flex items-center gap-1.5 text-xs font-medium px-3 py-1.5 rounded transition-colors',
              isSuccess
                ? 'text-emerald-100 bg-emerald-800/50 hover:bg-emerald-700/50 border border-emerald-700/40'
                : 'text-theme-text-secondary bg-theme-elevated hover:bg-theme-surface border border-theme-border'
            )}
          >
            {toast.action.icon}
            {toast.action.label}
          </button>
        )}
      </div>

      {/* Dismiss button */}
      <button
        aria-label="Dismiss notification"
        onClick={() => onDismiss(toast.id, toast.shown)}
        className={clsx(
          'p-1 rounded shrink-0 transition-colors',
          isError
            ? 'text-red-400 hover:text-red-300 hover:bg-red-900/50'
            : isSuccess
              ? 'text-emerald-500 hover:text-emerald-300 hover:bg-emerald-900/50'
              : 'text-theme-text-tertiary hover:text-theme-text-primary hover:bg-theme-elevated'
        )}
      >
        <X className="w-4 h-4" />
      </button>
    </div>
  )
}
