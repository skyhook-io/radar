import { useState, useEffect, useRef, useId } from 'react'
import { clsx } from 'clsx'
import { Download, X, Copy, Check, RotateCw, ArrowDownToLine, Loader2 } from 'lucide-react'
import { useQueryClient } from '@tanstack/react-query'
import {
  useVersionCheck,
  useCapabilities,
  useStartDesktopUpdate,
  useDesktopUpdateStatus,
  useApplyDesktopUpdate,
} from '../../api/client'
import type { DesktopUpdateState, VersionInfo } from '../../api/client'
import { getApiBase } from '../../api/config'
import { useToast } from './Toast'
import { TRANSITION_MENU, overlayExitMs, overlayTransitionStyle, TRANSITION_BAR } from '../../utils/animation'
import { useAnimatedUnmount } from '../../hooks/useAnimatedUnmount'
import { IN_CLUSTER_UPGRADE_URL } from '../../utils/version'
import { LAUNCH_NOTICE_DISMISSED_EVENT, launchNoticeHoldsCorner, launchPhase, resolveLaunch } from '../product-hunt/launchWindow'
import { USAGE_PROMPT_VISIBILITY_EVENT, usagePromptOnScreen } from '../usage-data/UsageDataPrompt'
import { useNudgeVisible } from '../nudges/activeNudges'

const DISMISSED_KEY = 'radar-update-dismissed'

// Whether the notice for this release was dismissed. The usage-data card
// shares the corner and waits for it.
export function isUpdateDismissed(latestVersion: string): boolean {
  try {
    return localStorage.getItem(DISMISSED_KEY) === latestVersion
  } catch {
    // localStorage unavailable (e.g. Safari private mode)
    return false
  }
}

type ManualCheckToast = { message: string; type: 'info' | 'success' | 'error'; detail?: string }

// The answer to Help → Check for Updates. A found update is announced by the
// update card, which shares the toast's corner, so the toast only says so when
// something else holds that corner and the card waits.
export function manualCheckToast(info: VersionInfo, cardShows: boolean): ManualCheckToast | null {
  if (info.error && info.pendingVersion) return { message: "Couldn't check for desktop updates right now", type: 'info', detail: info.error }
  if (info.error) return { message: 'Could not check for updates', type: 'error', detail: info.error }
  if (info.updateAvailable) return cardShows ? null : { message: `Radar ${info.latestVersion} is available`, type: 'info' }
  if (info.buildChannel === 'development') {
    return { message: `Latest Radar release: ${info.latestVersion}`, type: 'info', detail: 'You are running a development build.' }
  }
  if (info.pendingVersion) return { message: 'No desktop update yet', type: 'info', detail: `Radar ${info.pendingVersion} isn't available for desktop yet` }
  return { message: "You're up to date", type: 'success', detail: `Radar ${info.currentVersion}` }
}

export function UpdateNotification({ placement = 'floating' }: { placement?: 'floating' | 'settings' }) {
  const inSettings = placement === 'settings'
  const [expanded, setExpanded] = useState(false)
  const containerRef = useRef<HTMLDivElement>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const titleRef = useRef<HTMLHeadingElement>(null)
  const panelId = useId()
  const queryClient = useQueryClient()
  const { showToast, dismissToast } = useToast()
  const { data: capabilities } = useCapabilities()
  const deploymentMode = capabilities ? (capabilities.deployment?.mode ?? 'local') : undefined
  const { data: versionInfo } = useVersionCheck()
  const [dismissed, setDismissed] = useState(false)

  // Desktop update state
  const startUpdate = useStartDesktopUpdate()
  const applyUpdate = useApplyDesktopUpdate()
  const isDesktop = versionInfo?.installMethod === 'desktop'
  const desktopSelfUpdate = isDesktop && !versionInfo?.manualUpdate
  // Reloading a Desktop window keeps the native updater and its staged file alive.
  // A fresh page has no record of a withdrawal. Wait for an offer before recovering it.
  const checkStatus = desktopSelfUpdate && deploymentMode === 'local' && (!inSettings || expanded)
    && (versionInfo.updateAvailable || versionInfo.lastOffered === true)
  const status = useDesktopUpdateStatus(checkStatus)
  const updateStatus = status.data

  useEffect(() => {
    if (!expanded) return
    const closeOutside = (event: PointerEvent) => {
      if (!containerRef.current?.contains(event.target as Node)) setExpanded(false)
    }
    document.addEventListener('pointerdown', closeOutside)
    return () => document.removeEventListener('pointerdown', closeOutside)
  }, [expanded])

  useEffect(() => {
    if (inSettings) return
    const id = 'radar-manual-update-check'
    const handler = () => {
      showToast('Checking for updates…', { id, type: 'info', duration: 0 })
    }
    const resultHandler = (event: Event) => {
      const info = (event as CustomEvent<VersionInfo>).detail
      if (!info.error) {
        void queryClient.cancelQueries({ queryKey: ['version-check', getApiBase()], exact: true })
        setDismissed(false)
        try { localStorage.removeItem(DISMISSED_KEY) } catch { /* ignore */ }
        queryClient.setQueryData(['version-check', getApiBase()], info)
      }
      const toast = manualCheckToast(info, cardCanShowRef.current)
      if (toast) showToast(toast.message, { id, type: toast.type, detail: toast.detail })
      else dismissToast(id)
    }

    window.addEventListener('radar:check-for-updates', handler)
    window.addEventListener('radar:update-check-result', resultHandler)
    return () => {
      window.removeEventListener('radar:check-for-updates', handler)
      window.removeEventListener('radar:update-check-result', resultHandler)
    }
  }, [queryClient, inSettings, showToast, dismissToast])

  // Runs until the launch window is over, so a notice already on screen when
  // the launch day starts steps aside too.
  const launch = resolveLaunch(versionInfo?.productHuntLaunch)
  const [launchNow, setLaunchNow] = useState(() => Date.now())
  const launchWindowOpen = launchPhase(launch, launchNow) !== null
  const launchHoldsCorner = launchNoticeHoldsCorner(launch, launchNow)
  useEffect(() => {
    if (inSettings || !launchWindowOpen) return
    const recheck = () => setLaunchNow(Date.now())
    window.addEventListener(LAUNCH_NOTICE_DISMISSED_EVENT, recheck)
    const poll = window.setInterval(recheck, 60_000)
    return () => {
      window.removeEventListener(LAUNCH_NOTICE_DISMISSED_EVENT, recheck)
      window.clearInterval(poll)
    }
  }, [inSettings, launchWindowOpen])

  // Log version check errors for debugging
  useEffect(() => {
    if (versionInfo?.error) {
      console.debug('[radar] Version check failed:', versionInfo.error)
    }
  }, [versionInfo?.error])

  // Dismissal is per release: a newer one found while the page is open shows again.
  useEffect(() => {
    if (versionInfo?.latestVersion) setDismissed(isUpdateDismissed(versionInfo.latestVersion))
  }, [versionInfo?.latestVersion])

  // The first-run usage card shares the corner; an update found while it is
  // open waits for it.
  const [usagePromptShowing, setUsagePromptShowing] = useState(usagePromptOnScreen)
  useEffect(() => {
    if (inSettings) return
    const onUsagePrompt = () => setUsagePromptShowing(usagePromptOnScreen())
    window.addEventListener(USAGE_PROMPT_VISIBILITY_EVENT, onUsagePrompt)
    return () => window.removeEventListener(USAGE_PROMPT_VISIBILITY_EVENT, onUsagePrompt)
  }, [inSettings])

  // Whether a found update would show the card now; read by the manual
  // check's result, which clears the card's dismissal first.
  const cardCanShow = deploymentMode !== undefined && deploymentMode !== 'cloud' && deploymentMode !== 'in-cluster' && !launchHoldsCorner && !usagePromptShowing
  const cardCanShowRef = useRef(cardCanShow)
  useEffect(() => { cardCanShowRef.current = cardCanShow }, [cardCanShow])

  const handleDismiss = () => {
    try {
      if (versionInfo?.latestVersion) {
        localStorage.setItem(DISMISSED_KEY, versionInfo.latestVersion)
      }
    } catch {
      // localStorage unavailable — dismiss in-memory only
    }
    setDismissed(true)
  }

  const retryStatus = () => {
    titleRef.current?.focus()
    void status.refetch()
  }

  const handleStartDesktopUpdate = () => {
    startUpdate.mutate()
  }

  // Determine what the current effective state is
  // The updater is idle again once the new version is in place, before Radar
  // restarts; the card keeps showing the restart rather than offering the
  // update again.
  const effectiveState: DesktopUpdateState = applyUpdate.isPending || applyUpdate.isSuccess ? 'applying' : updateStatus?.state ?? 'idle'

  // Shared in-cluster viewers get a persistent Home notice instead of a
  // floating action prompt they may not be able to act on.
  // A download in hand, or its error, stays on screen when a later check fails.
  // A check that succeeds and offers nothing means the release was withdrawn,
  // and a failed check after that must not bring it back.
  const updating = effectiveState !== 'idle'
  const available = (!!versionInfo?.updateAvailable || (updating && !!versionInfo?.error && versionInfo.lastOffered !== false)) && deploymentMode !== undefined && deploymentMode !== 'cloud'
  const show = available && deploymentMode !== 'in-cluster' && (inSettings ? expanded : !dismissed && !launchHoldsCorner && !usagePromptShowing)
  // Presence outlives `show` by the menu exit so a dismiss fades the chip out
  // instead of snapping it away; the enter runs the same transition in reverse.
  useNudgeVisible('update-notice', show)
  const { shouldRender, isOpen } = useAnimatedUnmount(show, overlayExitMs('menu'))
  if ((!inSettings && !shouldRender) || (inSettings && !available) || !versionInfo) {
    return null
  }

  // A newer release can become installable between the offer and the click, so
  // once the download has picked one, name that. After an error, Retry picks
  // again, so name the current offer, if there is one.
  const targetVersion = (effectiveState !== 'error' && updating && updateStatus?.version) || versionInfo.latestVersion
  const failedWithoutOffer = effectiveState === 'error' && !versionInfo.updateAvailable

  const panel = shouldRender && (
    <div
      id={panelId}
      inert={!show || undefined}
      className={clsx(
        'bg-theme-raised border border-accent/50 rounded-lg shadow-theme-lg p-4',
        inSettings ? 'absolute top-full left-0 mt-2 z-10 w-[28rem] max-sm:left-4 max-sm:right-4 max-sm:w-auto origin-top-left' : 'fixed bottom-4 right-4 z-50 max-w-[min(24rem,calc(100%-2rem))] origin-bottom-right',
        TRANSITION_MENU,
        isOpen ? 'opacity-100 translate-y-0 scale-100' : 'opacity-0 translate-y-1 scale-[0.97]',
        !show && 'pointer-events-none',
      )}
      style={overlayTransitionStyle(isOpen, 'menu')}
    >
      <div className="flex items-start gap-3">
        <div className="flex items-center justify-center w-8 h-8 bg-accent-muted rounded-full shrink-0">
          <UpdateIcon state={effectiveState} />
        </div>
        <div className="flex-1 min-w-0">
          <h4 ref={titleRef} tabIndex={-1} className="text-sm font-medium text-theme-text-primary pr-6">
            {failedWithoutOffer ? 'Update Failed' : <UpdateTitle state={effectiveState} />}
          </h4>
          <p className="text-xs text-theme-text-secondary mt-1">
            {targetVersion && <>Radar {targetVersion} {effectiveState === 'ready' ? 'is ready to install.' : 'is available.'}{' '}</>}
            {!inSettings && <>You're on {versionInfo.currentVersion}.</>}
          </p>

          {/* Desktop that cannot replace itself: how to update, and the download */}
          {isDesktop && versionInfo.manualUpdate && versionInfo.releaseUrl && (
            <>
              <p className="text-xs text-theme-text-secondary mt-1">
                {MANUAL_UPDATE_TEXT[versionInfo.manualUpdate]}
              </p>
              <a
                href={versionInfo.releaseUrl}
                target="_blank"
                rel="noopener noreferrer"
                className="inline-flex items-center gap-1 mt-2 text-xs font-medium text-accent-text hover:underline"
              >
                Download from GitHub →
              </a>
            </>
          )}

          {/* Desktop: in-app update flow */}
          {desktopSelfUpdate && status.isLoading && <p role="status" className="mt-2 text-xs text-theme-text-secondary">Checking download status…</p>}
          {desktopSelfUpdate && status.isError && (
            <div role="alert" className="mt-2 text-xs text-theme-text-secondary">
              Couldn’t read download status.{' '}
              <button type="button" className="text-accent-text hover:underline" onClick={retryStatus}>Check again</button>
            </div>
          )}
          {desktopSelfUpdate && !status.isLoading && !status.isError && (
            <DesktopUpdateControls
              state={effectiveState}
              progress={updateStatus?.progress}
              error={updateStatus?.error}
              starting={startUpdate.isPending}
              onStart={handleStartDesktopUpdate}
              onApply={() => applyUpdate.mutate()}
              onRetry={handleStartDesktopUpdate}
            />
          )}

          {/* CLI: show update command with copy button for package managers */}
          {!isDesktop && versionInfo.updateCommand ? (
            <>
              <UpdateCommand key={versionInfo.updateCommand} command={versionInfo.updateCommand} direct={versionInfo.installMethod === 'direct'} />
              {/* Direct installs may have placed the binary somewhere the install
                  script won't touch — surface a download link as a fallback. */}
              {versionInfo.installMethod === 'direct' && versionInfo.releaseUrl && (
                <a
                  href={versionInfo.releaseUrl}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="inline-flex items-center gap-1 mt-1.5 text-xs text-theme-text-tertiary hover:text-theme-text-secondary hover:underline"
                >
                  or download from GitHub →
                </a>
              )}
            </>
          ) : (
            !isDesktop && versionInfo.releaseUrl && (
              <a
                href={versionInfo.releaseUrl}
                target="_blank"
                rel="noopener noreferrer"
                className="inline-flex items-center gap-1 mt-2 text-xs font-medium text-accent-text hover:underline"
              >
                Download from GitHub →
              </a>
            )
          )}
        </div>
      </div>
      {/* Dismiss is absolute so it doesn't compress the chip's width.
          fixed on the parent already establishes the positioning context. */}
      {effectiveState !== 'downloading' && effectiveState !== 'applying' && (
        <button
          onClick={inSettings ? () => { setExpanded(false); triggerRef.current?.focus() } : handleDismiss}
          className="absolute top-2 right-2 p-1 text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated rounded"
          aria-label={inSettings ? 'Close update details' : 'Dismiss'}
        >
          <X className="w-4 h-4" />
        </button>
      )}
    </div>
  )

  if (!inSettings) return panel

  const triggerClass = 'inline-flex items-center gap-1.5 rounded-lg border border-accent/40 bg-accent-muted px-2.5 py-1.5 text-xs font-semibold text-accent-text hover:bg-theme-hover'
  if (deploymentMode === 'in-cluster') return (
    <a href={IN_CLUSTER_UPGRADE_URL} target="_blank" rel="noreferrer" className={triggerClass}>
      <Download aria-hidden="true" className="h-4 w-4" />
      Update available
    </a>
  )

  return (
    <div ref={containerRef} className="sm:relative" onBlur={event => {
      if (!event.currentTarget.contains(event.relatedTarget)) setExpanded(false)
    }} onKeyDown={event => {
      if (event.key !== 'Escape' || !expanded) return
      event.preventDefault()
      event.stopPropagation()
      setExpanded(false)
      triggerRef.current?.focus()
    }}>
      <button ref={triggerRef} type="button" className={triggerClass} aria-expanded={expanded} aria-controls={panelId} onClick={() => setExpanded(value => !value)}>
        <Download aria-hidden="true" className="h-4 w-4" />
        {failedWithoutOffer ? 'Update failed' : effectiveState === 'ready' ? 'Update ready' : 'Update available'}
      </button>
      {panel}
    </div>
  )
}

const MANUAL_UPDATE_TEXT: Record<NonNullable<VersionInfo['manualUpdate']>, string> = {
  appimage: "This AppImage can't update itself. Download the new one and use it in place of this file.",
  package: 'Download the new .deb or .rpm and install it with your package manager, such as apt or dnf.',
  download: "Radar can't replace itself in this folder. Download the new version and copy it over this one, as an administrator if the folder needs it.",
}

function UpdateCommand({ command, direct }: { command: string; direct: boolean }) {
  const commandRef = useRef<HTMLElement>(null)
  const [result, setResult] = useState<'copied' | 'failed'>()

  useEffect(() => {
    if (result !== 'copied') return
    const timer = window.setTimeout(() => setResult(undefined), 2000)
    return () => window.clearTimeout(timer)
  }, [result])

  const copy = async () => {
    const focus = document.activeElement
    try {
      await navigator.clipboard.writeText(command)
      setResult('copied')
    } catch {
      if (commandRef.current && document.activeElement === focus) {
        window.getSelection()?.selectAllChildren(commandRef.current)
      }
      setResult('failed')
    }
  }

  return (
    <div className="mt-2 text-xs text-theme-text-secondary">
      <p>{direct ? 'This downloads and runs the installer. Restart Radar afterward.' : 'Run in a terminal, then restart Radar.'}</p>
      <div className="mt-1 flex items-center gap-2 rounded bg-theme-well px-2 py-1.5">
        <code ref={commandRef} tabIndex={-1} className="min-w-0 flex-1 select-text whitespace-pre-wrap [overflow-wrap:anywhere] text-theme-text-primary">{command}</code>
        <button type="button" onClick={copy} aria-label="Copy update command" className="inline-flex shrink-0 items-center gap-1 rounded p-1 text-accent-text hover:bg-theme-hover">
          {result === 'copied' ? <Check className="size-3.5" /> : <Copy className="size-3.5" />}
          <span>{result === 'copied' ? 'Copied' : 'Copy'}</span>
        </button>
      </div>
      <span role="status" className="sr-only">{result === 'copied' && 'Update command copied'}</span>
      {result === 'failed' && <p role="alert" className="mt-1 text-warning-text">Clipboard unavailable. Copy the command manually.</p>}
    </div>
  )
}

function UpdateIcon({ state }: { state: DesktopUpdateState }) {
  switch (state) {
    case 'downloading':
    case 'applying':
      return <Loader2 className="w-4 h-4 text-accent animate-spin" />
    case 'ready':
      return <ArrowDownToLine className="w-4 h-4 text-green-400" />
    default:
      return <Download className="w-4 h-4 text-accent" />
  }
}

function UpdateTitle({ state }: { state: DesktopUpdateState }) {
  switch (state) {
    case 'ready':
      return <>Update Ready</>
    case 'applying':
      return <>Applying Update...</>
    default:
      return <>Update Available</>
  }
}

// DesktopUpdateControls renders the update action area for desktop installs.
function DesktopUpdateControls({
  state,
  progress,
  error,
  starting,
  onStart,
  onApply,
  onRetry,
}: {
  state: DesktopUpdateState
  progress?: number
  error?: string
  starting?: boolean
  onStart: () => void
  onApply: () => void
  onRetry: () => void
}) {
  switch (state) {
    case 'idle':
      return (
        <button
          type="button"
          onClick={onStart}
          disabled={starting}
          className="mt-2 px-3 py-1.5 btn-brand text-xs font-medium rounded"
        >
          {starting ? (
            <span className="inline-flex items-center gap-1.5">
              <Loader2 className="w-3 h-3 animate-spin" />
              Starting...
            </span>
          ) : (
            'Download update'
          )}
        </button>
      )

    case 'downloading':
      return (
        <div className="mt-2 space-y-1">
          <div className="w-full bg-theme-elevated rounded-full h-1.5 overflow-hidden">
            <div
              className={`bg-accent h-full rounded-full ${TRANSITION_BAR}`}
              style={{ width: `${Math.round((progress ?? 0) * 100)}%` }}
            />
          </div>
          <p className="text-xs text-theme-text-tertiary">
            Downloading... {Math.round((progress ?? 0) * 100)}%
          </p>
        </div>
      )

    case 'ready':
      return (
        <div className="mt-2 flex gap-2">
          <button
            type="button"
            onClick={onApply}
            className="px-3 py-1.5 btn-brand text-xs font-medium rounded"
          >
            Install and restart
          </button>
        </div>
      )

    case 'applying':
      return (
        <div className="mt-2 flex items-center gap-2">
          <Loader2 className="w-3.5 h-3.5 text-accent animate-spin" />
          <p className="text-xs text-theme-text-secondary">Applying update...</p>
        </div>
      )

    case 'error':
      return (
        <div className="mt-2 space-y-1.5">
          {!starting && <p className="text-xs text-red-400">{error || 'Update failed'}</p>}
          <button
            onClick={onRetry}
            disabled={starting}
            className="inline-flex items-center gap-1 px-3 py-1.5 bg-theme-elevated hover:bg-theme-surface-hover text-xs font-medium text-theme-text-primary rounded transition-colors disabled:opacity-50"
          >
            {starting ? (
              <Loader2 className="w-3 h-3 animate-spin" />
            ) : (
              <RotateCw className="w-3 h-3" />
            )}
            {starting ? 'Starting...' : 'Retry'}
          </button>
        </div>
      )
  }
}
