import { useLayoutEffect, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { AlertTriangle } from 'lucide-react'
import { pluralize } from '@skyhook-io/k8s-ui'
import { useSwitchContext, fetchSessionCounts, SwitchContextError, type SessionCounts } from '../api/client'
import { finishSwitch, followSwitch, followingSwitch, switchInProgress, useTrackedContextSwitch } from '../api/contextSwitch'
import { useConnection } from '../context/ConnectionContext'
import { useContextSwitch } from '../context/ContextSwitchContext'
import { useToast } from './ui/Toast'
import { Tooltip } from './ui/Tooltip'
import { useDock } from './dock'
import type { ContextInfo, SelectedResource } from '../types'
import { parseContextForSwitcher } from '../utils/context-name'

function shouldSuppressSwitchErrorToast(error: unknown): boolean {
  const message = error instanceof Error ? error.message : ''
  return message.includes('cluster connection failed:')
}

// A switch the server refused before leaving the current cluster, because the
// new one didn't answer. Those show the full connection error screen.
function refusedBeforeLeaving(error: unknown): error is SwitchContextError & { errorType: string } {
  return error instanceof SwitchContextError && !!error.errorType
}

interface PendingSwitch {
  context: ContextInfo
  openAfter?: SelectedResource
}

// The one way to switch contexts from the UI: the switching overlay, a
// confirmation when port-forwards or terminals would be killed, and an error
// toast when the switch fails. `openAfter` is opened once the new context is
// live. Callers render `confirmDialog`.
export function useContextSwitchFlow() {
  const { connection } = useConnection()
  const switchContext = useSwitchContext()
  const { isSwitching, startSwitch, endSwitch, setOpenAfterSwitch, setFailedSwitch } = useContextSwitch()
  const { showError } = useToast()
  const { tabs } = useDock()
  const [pending, setPending] = useState<PendingSwitch | null>(null)
  const [sessionCounts, setSessionCounts] = useState<SessionCounts | null>(null)

  const performSwitch = async ({ context, openAfter }: PendingSwitch) => {
    const parsed = parseContextForSwitcher(context)
    startSwitch({
      raw: parsed.raw,
      provider: parsed.provider,
      account: parsed.account,
      region: parsed.region,
      clusterName: parsed.clusterName,
    })
    setOpenAfterSwitch(openAfter ? { context: context.name, resource: openAfter } : null)
    try {
      await switchContext.mutateAsync({ name: context.name })
    } catch (error) {
      console.error('Failed to switch context:', error)
      setOpenAfterSwitch(null)
      endSwitch()
      // Backend may not transition to StateDisconnected on client-side errors
      // (network, timeout) — without this toast the user gets no feedback.
      if (refusedBeforeLeaving(error)) {
        setFailedSwitch({ context: context.name, error: error.message, errorType: error.errorType })
      } else if (!shouldSuppressSwitchErrorToast(error)) {
        const message = error instanceof Error ? error.message : 'Unknown error'
        showError('Failed to switch context', message)
      }
    }
  }

  const requestSwitch = async (context: ContextInfo, openAfter?: SelectedResource) => {
    if (isSwitching || switchContext.isPending) return
    // Picking the cluster you're still on dismisses a refused switch's screen.
    if (context.isCurrent && connection.errorType !== 'switch-stopped') {
      setFailedSwitch(null)
      return
    }
    // Active sessions (port forwards from API + terminal tabs from dock) get
    // a confirmation prompt — switching contexts kills both.
    try {
      const counts = await fetchSessionCounts()
      const terminalTabs = tabs.filter(t => t.type === 'terminal').length
      const total = counts.portForwards + terminalTabs
      if (total > 0) {
        setSessionCounts({ ...counts, execSessions: terminalTabs, total })
        setPending({ context, openAfter })
        return
      }
    } catch (error) {
      // Session-counts is best-effort; failing it shouldn't block the user.
      // But warn — if there ARE active sessions we couldn't see, the switch
      // will silently kill them.
      console.error('Failed to check sessions:', error)
      showError(
        'Could not check active sessions',
        'Switching anyway. Any open port-forwards or terminals will be terminated.',
      )
    }
    performSwitch({ context, openAfter })
  }

  const confirm = () => {
    if (pending) performSwitch(pending)
    setPending(null)
  }

  const cancel = () => {
    setPending(null)
    setSessionCounts(null)
  }

  // Rendered into the body: the switcher sits in the header, whose backdrop blur
  // makes it the containing block for fixed children.
  const confirmDialog: ReactNode = pending && sessionCounts ? createPortal(
    <div className="fixed inset-0 z-[100] flex items-center justify-center bg-black/50">
      <div className="bg-theme-surface border border-theme-border rounded-lg shadow-xl max-w-md mx-4 overflow-hidden">
        <div className="px-4 py-3 border-b border-theme-border flex items-center gap-2">
          <AlertTriangle className="w-5 h-5 text-amber-400" />
          <span className="font-medium text-theme-text-primary">Active Sessions</span>
        </div>
        <div className="px-4 py-4">
          <p className="text-sm text-theme-text-secondary mb-3">
            Switching contexts will terminate active sessions:
          </p>
          <ul className="text-sm text-theme-text-primary space-y-1 mb-4">
            {sessionCounts.portForwards > 0 && (
              <li className="flex items-center gap-2">
                <span className="w-1.5 h-1.5 rounded-full bg-blue-400" />
                {pluralize(sessionCounts.portForwards, 'port forward')}
              </li>
            )}
            {sessionCounts.execSessions > 0 && (
              <li className="flex items-center gap-2">
                <span className="w-1.5 h-1.5 rounded-full bg-green-400" />
                {pluralize(sessionCounts.execSessions, 'terminal session')}
              </li>
            )}
          </ul>
          <p className="text-xs text-theme-text-tertiary">
            Switch to:{' '}
            <Tooltip content={shortNameHides(pending.context) ? pending.context.name : ''}>
              <span className="text-theme-text-secondary">{parseContextForSwitcher(pending.context).clusterName}</span>
            </Tooltip>
          </p>
        </div>
        <div className="px-4 py-3 border-t border-theme-border flex justify-end gap-2">
          <button
            onClick={cancel}
            className="px-3 py-1.5 text-sm rounded-md bg-theme-elevated hover:bg-theme-hover text-theme-text-secondary transition-colors"
          >
            Cancel
          </button>
          <button
            onClick={confirm}
            className="px-3 py-1.5 text-sm rounded-md bg-amber-500 hover:bg-amber-600 text-white transition-colors"
          >
            Switch Anyway
          </button>
        </div>
      </div>
    </div>,
    document.body,
  ) : null

  return {
    requestSwitch,
    isPending: !!isSwitching || switchContext.isPending,
    error: switchContext.isError ? switchContext.error : null,
    // The picker's inline line is for failures that don't get the full screen.
    errorText: switchContext.isError && switchContext.error && !refusedBeforeLeaving(switchContext.error)
      ? switchContext.error.message
      : null,
    confirmDialog,
  }
}

function shortNameHides(context: ContextInfo) {
  return parseContextForSwitcher(context).clusterName !== context.name
}

export function useContextSwitchOutcome(applyContextChange: (context: string, id: string) => void) {
  const { contextSwitch: polledSwitch, connection } = useConnection()
  const contextSwitch = useTrackedContextSwitch(polledSwitch)
  const { endSwitch, setOpenAfterSwitch, setFailedSwitch } = useContextSwitch()
  const { showError } = useToast()

  useLayoutEffect(() => {
    if (!contextSwitch) return
    if (switchInProgress(contextSwitch)) {
      if (followingSwitch() !== contextSwitch.id) followSwitch(contextSwitch.id)
      // The accepted POST can arrive before the first connection poll. Keep
      // local progress until an observed operation takes over the overlay.
      endSwitch()
      return
    }
    if (followingSwitch() !== contextSwitch.id) return
    if (contextSwitch.phase === 'failed' && connection.state === 'connecting') return
    finishSwitch(contextSwitch.id)
    endSwitch()
    if (contextSwitch.phase === 'succeeded' && connection.context === contextSwitch.target) {
      applyContextChange(contextSwitch.target, contextSwitch.id)
    } else {
      setOpenAfterSwitch(null)
      if (contextSwitch.phase === 'failed' && (connection.state === 'connected' || connection.context !== contextSwitch.target)) {
        const reason = contextSwitch.error || 'Cluster switch failed'
        if (contextSwitch.errorType) {
          setFailedSwitch({ context: contextSwitch.target, error: reason, errorType: contextSwitch.errorType })
        } else {
          showError('Failed to switch context', reason)
        }
      }
    }
  }, [contextSwitch, connection.state, connection.context, applyContextChange, endSwitch, setOpenAfterSwitch, setFailedSwitch, showError])
}
