import { Component, ReactNode } from 'react'
import { AlertTriangle, RefreshCw } from 'lucide-react'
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
}

interface State {
  hasError: boolean
  error: Error | null
  resetKey: string | number
}

function isChunkLoadError(error: Error | null): boolean {
  const msg = error?.message ?? ''
  return (
    error?.name === 'ChunkLoadError' ||
    /Failed to fetch dynamically imported module|Importing a module script failed|error loading dynamically imported module/i.test(msg)
  )
}

export class ErrorBoundary extends Component<Props, State> {
  state: State = { hasError: false, error: null, resetKey: this.props.resetKey }

  static getDerivedStateFromError(error: Error): Pick<State, 'hasError' | 'error'> {
    return { hasError: true, error }
  }

  static getDerivedStateFromProps(props: Props, state: State): State | null {
    if (Object.is(props.resetKey, state.resetKey)) return null
    return { hasError: false, error: null, resetKey: props.resetKey }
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
    this.setState({ hasError: false, error: null })
  }

  render() {
    if (!this.state.hasError) return this.props.children

    const isChunkErr = isChunkLoadError(this.state.error)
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
      </div>
    )
  }
}
