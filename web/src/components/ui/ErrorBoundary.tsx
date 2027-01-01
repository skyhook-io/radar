import { Component, ReactNode } from 'react'
import { AlertTriangle, RefreshCw, X } from 'lucide-react'
import { recordUsageEvent } from '../../api/usage-data'

interface Props {
  children: ReactNode
  /**
   * Clears a caught error whenever this value changes - pass whatever selects
   * the children, typically the route. A boundary latches: nothing resets
   * hasError on its own, so without this a view that throws keeps the fallback
   * on screen and navigating away cannot escape it. Preferred over remounting
   * via `key`, which would also discard the children's state on every change
   * while nothing is wrong.
   */
  resetKey: string | number
  /** Fixed name of the screen inside, counted in usage stats when it crashes. */
  usageLabel?: string
  /** Render a compact floating dismissible card instead of an in-flow full-height panel (for drawers/dialogs/dock). */
  overlay?: boolean
  /** Closes what the boundary sits in: the overlay error card, or the dialog around an inline one. */
  onDismiss?: () => void
  /** For overlays kept mounted during exit animations: reopening (false -> true) clears a prior error/dismissal. */
  active?: boolean
}

interface State {
  hasError: boolean
  error: Error | null
  dismissed: boolean
  resetKey: string | number
  prevActive: boolean | undefined
}

function isChunkLoadError(error: Error | null): boolean {
  const msg = error?.message ?? ''
  return (
    error?.name === 'ChunkLoadError' ||
    /Failed to fetch dynamically imported module|Importing a module script failed|error loading dynamically imported module|Unable to preload CSS for/i.test(msg)
  )
}

export class ErrorBoundary extends Component<Props, State> {
  state: State = { hasError: false, error: null, dismissed: false, resetKey: this.props.resetKey, prevActive: this.props.active }

  static getDerivedStateFromError(error: Error): Pick<State, 'hasError' | 'error' | 'dismissed'> {
    return { hasError: true, error, dismissed: false }
  }

  static getDerivedStateFromProps(props: Props, state: State): State | null {
    if (!Object.is(props.resetKey, state.resetKey)) {
      return { hasError: false, error: null, dismissed: false, resetKey: props.resetKey, prevActive: props.active }
    }
    if (props.active === true && state.prevActive === false && state.hasError) {
      return { hasError: false, error: null, dismissed: false, resetKey: props.resetKey, prevActive: true }
    }
    if (props.active !== state.prevActive) {
      return { ...state, prevActive: props.active }
    }
    return null
  }

  componentDidCatch(error: Error, info: React.ErrorInfo) {
    console.error('[ErrorBoundary]', error, info.componentStack)
    // Only which screen crashed is counted, never the message.
    if (this.props.usageLabel) recordUsageEvent({ type: 'ui', name: `ui_error:${this.props.usageLabel}` })
  }

  handleReset = () => {
    // React.lazy caches rejected dynamic-import promises, so a local state
    // reset alone cannot retry a failed/stale chunk; reload the page instead.
    if (isChunkLoadError(this.state.error)) {
      window.location.reload()
      return
    }
    this.setState({ hasError: false, error: null, dismissed: false })
  }

  handleDismiss = () => {
    // Keep hasError=true so dismissing an overlay never re-renders a rejected
    // React.lazy child (which would synchronously re-throw and re-open the card
    // or flash during drawer close animations).
    this.setState({ dismissed: true })
    this.props.onDismiss?.()
  }

  render() {
    if (!this.state.hasError) return this.props.children
    if (this.state.dismissed) return null

    const isChunkErr = isChunkLoadError(this.state.error)
    if (this.props.overlay) {
      return (
        <div
          role="alert"
          className="fixed bottom-4 right-4 z-50 max-w-sm rounded-lg border border-theme-border bg-theme-surface p-4 shadow-theme-lg"
        >
          <div className="flex items-start gap-3">
            <AlertTriangle className="w-5 h-5 text-red-400 shrink-0 mt-0.5" />
            <div className="min-w-0 flex-1">
              <div className="text-sm font-semibold text-theme-text-primary">
                {isChunkErr ? 'Radar was updated' : 'Something went wrong'}
              </div>
              <p className="text-xs text-theme-text-secondary mt-1">
                {isChunkErr
                  ? 'This panel failed to load. Reload to pick up the latest assets.'
                  : this.state.error?.message || 'An unexpected error occurred'}
              </p>
              <div className="mt-3 flex items-center gap-2">
                <button
                  onClick={this.handleReset}
                  className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium btn-brand rounded-md"
                >
                  <RefreshCw className="w-3.5 h-3.5" />
                  {isChunkErr ? 'Reload' : 'Try Again'}
                </button>
                <button
                  onClick={this.handleDismiss}
                  className="px-2.5 py-1.5 text-xs text-theme-text-secondary hover:text-theme-text-primary rounded-md hover:bg-theme-elevated"
                >
                  Dismiss
                </button>
              </div>
            </div>
            <button
              onClick={this.handleDismiss}
              aria-label="Dismiss error"
              className="text-theme-text-tertiary hover:text-theme-text-primary p-0.5 rounded"
            >
              <X className="w-4 h-4" />
            </button>
          </div>
        </div>
      )
    }

    return (
      <div className="flex flex-col items-center justify-center h-full p-8 text-center">
        <AlertTriangle className="w-12 h-12 text-red-400 mb-4" />
        <h2 className="text-lg font-semibold text-theme-text-primary mb-2">
          {isChunkErr ? 'Radar was updated' : 'Something went wrong'}
        </h2>
        <p className="text-sm text-theme-text-secondary mb-4 max-w-md">
          {isChunkErr
            ? 'A page module failed to load. Reload to pick up the latest assets.'
            : this.state.error?.message || 'An unexpected error occurred'}
        </p>
        <button
          onClick={this.handleReset}
          className="flex items-center gap-2 px-4 py-2 text-sm font-medium btn-brand rounded-lg"
        >
          <RefreshCw className="w-4 h-4" />
          {isChunkErr ? 'Reload' : 'Try Again'}
        </button>
        {this.props.onDismiss && (
          <button onClick={this.props.onDismiss} className="mt-2 px-4 py-2 text-sm text-theme-text-secondary hover:text-theme-text-primary">
            Close
          </button>
        )}
      </div>
    )
  }
}
