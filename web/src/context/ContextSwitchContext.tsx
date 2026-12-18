import { createContext, useContext, useState, useCallback, useMemo, useRef, ReactNode } from 'react'
import { parseContextName } from '../utils/context-name'
import { useConnection } from './ConnectionContext'
import { switchInProgress } from '../api/contextSwitch'
import type { SelectedResource } from '../types'

export interface ParsedContextInfo {
  raw: string
  provider: string | null
  account: string | null
  region: string | null
  clusterName: string
}

// A switch Radar refused before leaving the current cluster, because the new
// one didn't answer. The app shows the connection error screen for it while
// staying connected to the current cluster underneath.
export interface FailedSwitch {
  context: string
  error: string
  errorType: string
}

interface ContextSwitchState {
  isSwitching: boolean
  dismissed: boolean
  setDismissed: (value: boolean) => void
  failedSwitch: FailedSwitch | null
  setFailedSwitch: (failed: FailedSwitch | null) => void
  targetContext: ParsedContextInfo | null
  progressMessage: string | null
  startSwitch: (context: ParsedContextInfo) => void
  updateProgress: (message: string) => void
  endSwitch: () => void
  // A resource to open once a switch to `context` is live. The app's context
  // reset takes it, so the open can't race the reset that clears the old
  // cluster's drawer and URL. A change to any other context discards it.
  setOpenAfterSwitch: (target: { context: string; resource: SelectedResource } | null) => void
  takeOpenAfterSwitch: (context: string) => SelectedResource | null
}

const ContextSwitchContext = createContext<ContextSwitchState | null>(null)

export function ContextSwitchProvider({ children }: { children: ReactNode }) {
  const { contextSwitch } = useConnection()
  const tracking = switchInProgress(contextSwitch) ? contextSwitch : undefined
  const [dismissedId, setDismissedId] = useState<string>()
  const [isSwitching, setIsSwitching] = useState(false)
  const [targetContext, setTargetContext] = useState<ParsedContextInfo | null>(null)
  const [progressMessage, setProgressMessage] = useState<string | null>(null)
  const [failedSwitch, setFailedSwitch] = useState<FailedSwitch | null>(null)

  const startSwitch = useCallback((context: ParsedContextInfo) => {
    setFailedSwitch(null)
    setIsSwitching(true)
    setTargetContext(context)
    setProgressMessage(null)
  }, [])

  const updateProgress = useCallback((message: string) => {
    setProgressMessage(message)
  }, [])

  const endSwitch = useCallback(() => {
    setIsSwitching(false)
    setTargetContext(null)
    setProgressMessage(null)
  }, [])

  const openAfterSwitch = useRef<{ context: string; resource: SelectedResource } | null>(null)
  const setOpenAfterSwitch = useCallback((target: { context: string; resource: SelectedResource } | null) => {
    openAfterSwitch.current = target
  }, [])
  const takeOpenAfterSwitch = useCallback((context: string) => {
    const target = openAfterSwitch.current
    openAfterSwitch.current = null
    return target && target.context === context ? target.resource : null
  }, [])

  const hasTracking = !!tracking
  const trackingId = tracking?.id
  const trackingTarget = tracking?.target
  const trackingProgress = tracking?.progress

  const setDismissed = useCallback((value: boolean) => {
    setDismissedId(value ? trackingId : undefined)
  }, [trackingId])

  const effectiveIsSwitching = isSwitching || hasTracking
  const effectiveDismissed = hasTracking && dismissedId === trackingId
  const effectiveTargetContext = useMemo(
    () => (hasTracking ? parseContextName(trackingTarget ?? '') : targetContext),
    [hasTracking, trackingTarget, targetContext],
  )
  const effectiveProgressMessage = trackingProgress || progressMessage

  const value = useMemo<ContextSwitchState>(() => ({
    isSwitching: effectiveIsSwitching,
    dismissed: effectiveDismissed,
    setDismissed,
    failedSwitch,
    setFailedSwitch,
    targetContext: effectiveTargetContext,
    progressMessage: effectiveProgressMessage,
    startSwitch,
    updateProgress,
    endSwitch,
    setOpenAfterSwitch,
    takeOpenAfterSwitch,
  }), [
    effectiveIsSwitching,
    effectiveDismissed,
    setDismissed,
    failedSwitch,
    effectiveTargetContext,
    effectiveProgressMessage,
    startSwitch,
    updateProgress,
    endSwitch,
    setOpenAfterSwitch,
    takeOpenAfterSwitch,
  ])

  return (
    <ContextSwitchContext.Provider value={value}>
      {children}
    </ContextSwitchContext.Provider>
  )
}

export function useContextSwitch() {
  const context = useContext(ContextSwitchContext)
  if (!context) {
    throw new Error('useContextSwitch must be used within ContextSwitchProvider')
  }
  return context
}
