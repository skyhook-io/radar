import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent as ReactKeyboardEvent, type ReactNode } from 'react'
import { useCloudConnectSelf, useDashboard, useIssues, useVersionCheck, type IssuesResponse } from '../../api/client'
import { useConnection } from '../../context/ConnectionContext'
import type { ClusterLoadState } from '../../types/clusterLoadState'
import type { ExtendedMainView, SelectedResource } from '../../types'
import { useVulnerabilitiesRow } from './useVulnerabilitiesRow'
import { useAPIResources } from '../../api/apiResources'
import { hasVulnerabilityReports } from '../../api/vulnerabilities'
import { useCapabilitiesContext } from '../../contexts/CapabilitiesContext'
import { useIsFeatureDisabled } from '../../context/NavCustomization'
import { Tooltip } from '../ui/Tooltip'
import {
  FreshnessControl,
  MiddleEllipsis,
  PaneLoader,
  StatusDot,
  issueTitle,
  issueFirstSeenTitle,
  issueTimingForDisplay,
  subjectRef,
  type Issue,
} from '@skyhook-io/k8s-ui'
import { formatCompactAge } from '@skyhook-io/k8s-ui/utils/format'
import { AlertTriangle, CheckCircle, Loader2, Shield } from 'lucide-react'
import { uncheckedSourceNotice, type UncheckedNotice } from '../issues/uncheckedSources'
import { UncheckedLoadingLine, UncheckedSourceHelp } from '../issues/UncheckedSourceHelp'
import { clsx } from 'clsx'
import { getVersionUpdateStatus } from '../../utils/version'
import { RadarVersionLine } from './RadarVersionLine'
import { IssueDiagnoseButton, useIssueDiagnoseShown } from '../diagnose/LocalDiagnoseAction'
import { recordUsageEvent } from '../../api/usage-data'
import { HOVER_REVEAL_ACTION, HOVER_REVEAL_HIT, HOVER_REVEAL_REST } from '../../utils/animation'
import { HomeTop } from './HomeTop'
import { formatCount } from './HomeCard'
import { HomeSections } from './HomeSections'
import {
  ISSUE_ROW_ESTIMATED_HEIGHT,
  ISSUE_WINDOW_INITIAL_END,
  ISSUE_WINDOW_THRESHOLD,
  computeIssueWindow,
  measureIssueRowStride,
  readElementZoomScale,
} from './issueWindow'

interface HomeViewProps {
  namespaces: string[]
  onNavigateToView: (view: ExtendedMainView, params?: Record<string, string>) => void
  onNavigateToIssue?: (issue: Issue) => void
  onNavigateToResourceKind: (kind: string, group?: string, filters?: Record<string, string[]>) => void
  onNavigateToResource: (resource: SelectedResource) => void
  fallbackClusterLoadState?: ClusterLoadState
  /**
   * Optional override for the Certificate Health card's click. When an embedded
   * host (Radar Cloud) takes Certs over with its own fleet page, it passes this
   * to route there instead of Radar's TLS-secrets resource list. Omitted in
   * standalone OSS → the card drills into secrets as before.
   */
  onNavigateToCerts?: () => void
  // Omitted when an embedded host owns /checks, leaving the version as plain text.
  onNavigateToUpgradeImpact?: () => void
  onNavigateToHelmRelease?: (namespace: string, release: string) => void
  onNavigateToManagerPath?: (path: string) => void
}

export function HomeView({ namespaces, fallbackClusterLoadState, onNavigateToView, onNavigateToIssue, onNavigateToResourceKind, onNavigateToResource, onNavigateToCerts, onNavigateToUpgradeImpact, onNavigateToHelmRelease, onNavigateToManagerPath }: HomeViewProps) {
  const capabilities = useCapabilitiesContext()
  const capacityDisabled = useIsFeatureDisabled('capacity')
  const checksDisabled = useIsFeatureDisabled('checks')
  // Only these Karpenter states have a Capacity view to open and an overview to read.
  const karpenterState = capabilities.karpenter?.state
  const capacityEnabled = !capacityDisabled && (
    karpenterState === 'available' || karpenterState === 'denied' || karpenterState === 'not_detected'
  )
  const capacitySyncing = !capacityDisabled && karpenterState === 'syncing'
  const { data, isLoading, error, dataUpdatedAt, refetch, isRefetchError } = useDashboard(namespaces)
  const vulnerabilitiesRow = useVulnerabilitiesRow(namespaces)
  const { data: apiResources } = useAPIResources()
  const { connection } = useConnection()
  const { data: issuesData, isLoading: issuesLoading, isFetching: issuesFetching, error: issuesError, refetch: refetchIssues } = useIssues(namespaces)
  const issues = issuesData?.issues ?? []
  const issueCount = issuesData?.total_matched ?? issuesData?.total ?? issues.length
  const deploymentMode = capabilities.deployment?.mode ?? 'local'
  const { data: versionInfo } = useVersionCheck()
  const showHomeUpgrade = deploymentMode === 'in-cluster'
    && !!versionInfo?.updateAvailable
    && getVersionUpdateStatus(versionInfo.currentVersion, versionInfo.latestVersion).tier !== 'none'
  const { data: installationManager, isLoading: installationManagerLoading } = useCloudConnectSelf(showHomeUpgrade)
  const upgradeImpact = checksDisabled ? undefined : onNavigateToUpgradeImpact

  if (isLoading) {
    return <PaneLoader label="Loading dashboard…" className="flex-1 min-h-0" />
  }

  // A failed refresh keeps the last figures, marked stale by the freshness
  // control; only a first load that failed has nothing to show.
  if (!data) {
    return (
      <div className="flex-1 flex flex-col items-center justify-center gap-3 text-theme-text-secondary">
        <p>Failed to load dashboard data{error instanceof Error && error.message ? `: ${error.message}` : ''}</p>
        <button type="button" onClick={() => { void refetch() }} className="btn-brand px-3 py-1.5 text-xs">Retry</button>
      </div>
    )
  }

  if (data.accessRestricted) {
    return (
      <div className="flex-1 flex items-center justify-center bg-theme-base">
        <div className="flex flex-col items-center gap-3 max-w-md text-center">
          <div className="w-12 h-12 rounded-full bg-amber-500/10 flex items-center justify-center">
            <Shield className="w-6 h-6 text-amber-500" />
          </div>
          <p className="text-lg font-medium text-theme-text-primary">No Namespace Access</p>
          <p className="text-sm text-theme-text-secondary">
            Your account does not have access to any namespaces in this cluster. Contact your administrator to add a Kubernetes RoleBinding or ClusterRoleBinding for your user.
          </p>
        </div>
      </div>
    )
  }

  return (
    // A size container, so the stuck Issues column can be as tall as this
    // scrolling area at any zoom and under any host's chrome.
    <div className="flex-1 overflow-y-auto [container-type:size]">
      <div className="mx-auto max-w-[2560px] space-y-4 px-4 py-4 2xl:space-y-6 2xl:px-6 2xl:py-6">
        {fallbackClusterLoadState?.loading && (
          <div className="flex items-center gap-2 text-sm text-theme-text-tertiary">
            <Loader2 className="h-4 w-4 animate-spin" />
            <span>{fallbackClusterLoadState.message}</span>
          </div>
        )}
        <HomeTop
          data={checksDisabled ? { ...data, cluster: { ...data.cluster, upgradeReviewedThrough: undefined } } : data}
          namespaces={namespaces}
          freshness={<FreshnessControl compact mode="auto" dataUpdatedAt={dataUpdatedAt} onRefresh={() => refetch()} connectionState={connection.state} refreshFailed={isRefetchError} />}
          onNavigateToKind={onNavigateToResourceKind}
          onNavigateToView={onNavigateToView}
          onNavigateToUpgradeImpact={upgradeImpact}
          capacityEnabled={capacityEnabled}
          capacitySyncing={capacitySyncing}
          vulnerabilityTools={!checksDisabled && hasVulnerabilityReports(apiResources)}
          // A local install shows its version in Settings and upgrades through
          // the update notification; an in-cluster one is upgraded by whoever
          // manages it, and this line is where they confirm the new version.
          radarVersion={versionInfo && deploymentMode === 'in-cluster' ? (
            <RadarVersionLine
              version={versionInfo}
              manager={installationManager}
              managerLoading={installationManagerLoading}
              onNavigateToHelmRelease={onNavigateToHelmRelease}
              onNavigateToGitOps={onNavigateToManagerPath}
            />
          ) : undefined}
        />

        {/* Issues on the left, the cards beside them. The columns follow Home's
            own width, so a collapsed rail or an embedding host counts, and they
            hold down to Radar's minimum width. In one column, issues come first. */}
        <div className="@container/home">
          <div className="grid grid-cols-1 gap-6 @[760px]/home:grid-cols-[360px_1fr] @[1100px]/home:grid-cols-[420px_1fr]">
            {/* In two columns the issues take no height of their own: they end
                where the cards end, and stay in view up to the window's height. */}
            <div className="flex flex-col @[760px]/home:h-0 @[760px]/home:min-h-full">
              <ProblemsPanel
                issues={issues}
                issueCount={issueCount}
                visibility={issuesData?.visibility}
                uncheckedNotice={uncheckedSourceNotice(issuesData?.unchecked_sources)}
                onRetryIssues={() => { void refetchIssues({ cancelRefetch: false }) }}
                hasData={!!issuesData}
                isLoading={issuesLoading && !issuesData}
                isRefreshing={issuesFetching && !!issuesData}
                error={issuesError}
                totalReturned={issues.length}
                onNavigateToIssues={() => onNavigateToView('issues')}
                onNavigateToIssue={onNavigateToIssue}
                onResourceClick={onNavigateToResource}
                warningEvents={data.health.warningEvents}
                onNavigateToWarningEvents={() => onNavigateToView('timeline', { view: 'list', filter: 'warnings', time: 'all' })}
              />
            </div>
            <HomeSections
              data={data}
              namespaces={namespaces}
              apiResources={apiResources}
              vulnerabilities={vulnerabilitiesRow}
              onNavigateToView={onNavigateToView}
              onNavigateToResourceKind={onNavigateToResourceKind}
              onNavigateToCerts={onNavigateToCerts}
              onNavigateToUpgradeImpact={upgradeImpact}
            />
          </div>
        </div>
      </div>
    </div>
  )
}

// ============================================================================
// Problems Panel (Home's issues column, scrollable)
// ============================================================================

// The row's Investigate action is a sibling of the row button (a button can't
// nest in a button), laid over the right end of line 1. With a pointer, hover
// or keyboard focus swaps the age and timing chip there for the action; its
// left edge fades into the hover tint so a long name it overlays isn't
// hard-clipped. On touch there is no hover, so it sits in the row's flow below
// the text, always shown.
const ISSUE_ROW_ACTION_CLASS = clsx(
  'absolute right-3 top-1.5 flex items-center pl-4',
  'bg-[linear-gradient(to_right,transparent,var(--color-theme-hover)_1rem)]',
  HOVER_REVEAL_ACTION,
  '[@media(hover:none)]:static [@media(hover:none)]:justify-end [@media(hover:none)]:bg-none [@media(hover:none)]:px-3 [@media(hover:none)]:pb-1.5 [@media(hover:none)]:opacity-100 [@media(hover:none)]:translate-y-0',
)
const ISSUE_ROW_ACTION_HIT_CLASS = clsx(HOVER_REVEAL_HIT, 'flex [@media(hover:none)]:pointer-events-auto')
// Without hover the action isn't in line 1, so nothing there swaps out (the
// keyboard-focus half of the reveal would otherwise still hide it).
const ISSUE_ROW_META_TOUCH_CLASS = '[@media(hover:none)]:opacity-100! [@media(hover:none)]:translate-none!'
// An invisible zero-width strut as tall as line 1 gives the overlaid action
// the same height, so it centers on line 1.
const ISSUE_ROW_STRUT = 'invisible w-0 overflow-hidden px-0 border-x-0 [@media(hover:none)]:hidden'

interface ProblemsPanelProps {
  issues: Issue[]
  issueCount: number
  visibility?: IssuesResponse['visibility']
  /** The issue sources Radar couldn't check. Any line means an empty list
   *  isn't an all-clear. */
  uncheckedNotice?: UncheckedNotice
  onRetryIssues: () => void
  hasData: boolean
  isLoading: boolean
  isRefreshing: boolean
  error: unknown
  totalReturned: number
  onNavigateToIssues: () => void
  onNavigateToIssue?: (issue: Issue) => void
  onResourceClick: (resource: SelectedResource) => void
  /** Warning Events the cluster still holds, in Home's scope. */
  warningEvents?: number
  onNavigateToWarningEvents?: () => void
}

// Only the abbreviations operators already say aloud; any other kind stays whole
// and gives way in the middle, since initials like "BSL" mean nothing to most.
const KIND_ABBREVIATIONS: Record<string, string> = {
  HorizontalPodAutoscaler: 'HPA',
  VerticalPodAutoscaler: 'VPA',
  PodDisruptionBudget: 'PDB',
  PersistentVolumeClaim: 'PVC',
  PersistentVolume: 'PV',
  CustomResourceDefinition: 'CRD',
}


export function ProblemsPanel({
  issues: returned,
  issueCount,
  visibility,
  uncheckedNotice = NO_UNCHECKED,
  onRetryIssues,
  hasData,
  isLoading,
  isRefreshing,
  error,
  totalReturned,
  onNavigateToIssues,
  onNavigateToIssue,
  onResourceClick,
  warningEvents = 0,
  onNavigateToWarningEvents,
}: ProblemsPanelProps) {
  const overdue = returned.filter(issue => issue.category === 'secret_refresh_overdue').length
  const issues = useMemo(() => overdue > 1 ? returned.filter(issue => issue.category !== 'secret_refresh_overdue') : returned, [returned, overdue])
  const { lines: uncheckedLines, loadingKinds, onlyLoading, protection } = uncheckedNotice
  const unchecked = uncheckedLines.length > 0
  const uncheckedHelp = (
    <UncheckedSourceHelp onRetry={onRetryIssues} isRefreshing={isRefreshing} loadingKinds={loadingKinds} />
  )
  // While rows swap their age and chip for Investigate, those two lose their
  // tooltips: hovering them is what swaps them out, and the tooltip would open
  // over the action under a pointer that hasn't moved since.
  const canInvestigate = useIssueDiagnoseShown()
  const hasCriticalIssues = issues.some((issue) => issue.severity === 'critical')
  const hasIssues = issueCount > 0
  const hasHardError = !!error && !hasData
  const hasLimitedVisibility = !!visibility?.impact
  const isTruncated = issueCount > totalReturned
  // A first load clears on its own, so it doesn't color the panel.
  const uncheckedGap = unchecked && !onlyLoading
  const titleClass = hasCriticalIssues
    ? 'text-red-500'
    : hasIssues || hasHardError || hasLimitedVisibility || uncheckedGap
      ? 'text-amber-500'
      : 'text-theme-text-secondary'
  const countClass = hasHardError
    ? 'status-unknown'
    : hasCriticalIssues
      ? 'status-unhealthy'
      : hasIssues || hasLimitedVisibility || uncheckedGap
        ? 'status-degraded'
        : unchecked
          ? 'status-unknown'
          : 'status-healthy'
  const countLabel = isLoading ? '...' : hasHardError ? 'error' : String(issueCount)

  const scrollRef = useRef<HTMLDivElement>(null)
  const noticesRef = useRef<HTMLDivElement>(null)
  const listWrapRef = useRef<HTMLDivElement>(null)
  const rowsRef = useRef<HTMLDivElement>(null)
  const shouldWindow = issues.length > ISSUE_WINDOW_THRESHOLD
  const [rowHeight, setRowHeight] = useState(ISSUE_ROW_ESTIMATED_HEIGHT)
  const rowHeightRef = useRef(rowHeight)
  const [windowRange, setWindowRange] = useState({ start: 0, end: ISSUE_WINDOW_INITIAL_END })
  const windowRangeRef = useRef(windowRange)
  const [focusedIssueId, setFocusedIssueId] = useState<string | null>(null)
  const issuesRef = useRef(issues)
  const anchorRef = useRef<{ id: string; idx: number; fracOffset: number } | null>(null)
  const pendingScrollTopRef = useRef<number | null>(null)
  const pendingFocusRef = useRef<{ id: string; edge: 'first' | 'last' } | null>(null)
  const lastClientHeightRef = useRef<number>(0)
  const lastListOffsetTopRef = useRef<number>(0)
  const lastTotalCountRef = useRef<number>(issues.length)
  const noticeLayoutKey = `${Boolean(error)}:${visibility?.impact ?? ''}:${Boolean(unchecked)}:${protection?.scope}:${onlyLoading}:${uncheckedLines.join('|')}:${isTruncated}:${totalReturned}:${issueCount}`

  const focusIssueAt = useCallback((targetIdx: number, edge: 'first' | 'last') => {
    const curIssues = issuesRef.current
    const el = scrollRef.current
    if (!el || targetIdx < 0 || targetIdx >= curIssues.length) return
    const zoomScale = readElementZoomScale(el)
    const stride = rowHeightRef.current
    const listOffsetTop = readListOffsetTop(el, listWrapRef.current, zoomScale)
    const viewHeight = el.clientHeight || 600
    const maxScroll = Math.max(0, el.scrollHeight > 0 ? el.scrollHeight - viewHeight : listOffsetTop + curIssues.length * stride - 1 - viewHeight)
    const desiredScroll = edge === 'last'
      ? Math.max(0, listOffsetTop + (targetIdx + 1) * stride - viewHeight)
      : Math.max(0, listOffsetTop + targetIdx * stride)
    const clampedScroll = Math.min(maxScroll, desiredScroll)
    const listScrollTop = clampedScroll - listOffsetTop
    if (listScrollTop > 0.5) {
      const anchorIdx = Math.min(curIssues.length - 1, Math.floor(listScrollTop / stride))
      anchorRef.current = { id: curIssues[anchorIdx].id, idx: anchorIdx, fracOffset: Math.max(0, (listScrollTop - anchorIdx * stride) / stride) }
    } else {
      anchorRef.current = null
    }
    const targetIssue = curIssues[targetIdx]
    pendingScrollTopRef.current = clampedScroll
    pendingFocusRef.current = { id: targetIssue.id, edge }
    setFocusedIssueId(targetIssue.id)
    const next = computeIssueWindow({
      scrollTop: clampedScroll,
      listOffsetTop,
      viewHeight,
      rowHeight: stride,
      totalCount: curIssues.length,
    })
    windowRangeRef.current = next
    setWindowRange(next)
  }, [])

  const syncWindow = useCallback((preserveAnchor: boolean) => {
    const el = scrollRef.current
    const curIssues = issuesRef.current
    if (!el || curIssues.length <= ISSUE_WINDOW_THRESHOLD) return
    const zoomScale = readElementZoomScale(el)
    const measured = measureIssueRowStride(rowsRef.current, rowHeightRef.current, zoomScale)
    const heightChanged = Math.abs(measured - rowHeightRef.current) > 0.01
    const stride = heightChanged ? measured : rowHeightRef.current
    const listOffsetTop = readListOffsetTop(el, listWrapRef.current, zoomScale)
    const listOffsetChanged = Math.abs(listOffsetTop - lastListOffsetTopRef.current) > 0.5
    lastListOffsetTopRef.current = listOffsetTop
    const viewHeight = el.clientHeight || 600
    const maxScroll = !heightChanged && curIssues.length === lastTotalCountRef.current && el.scrollHeight > 0
      ? Math.max(0, el.scrollHeight - viewHeight)
      : Math.max(0, listOffsetTop + curIssues.length * stride - 1 - viewHeight)
    lastTotalCountRef.current = curIssues.length

    let effectiveScrollTop = el.scrollTop
    if (preserveAnchor && anchorRef.current) {
      const anchorIdx = curIssues.findIndex((item) => item.id === anchorRef.current!.id)
      if (anchorIdx >= 0) {
        const positionShifted = anchorIdx !== anchorRef.current.idx || heightChanged || listOffsetChanged
        if (positionShifted) {
          anchorRef.current = { ...anchorRef.current, idx: anchorIdx }
          const desired = Math.min(maxScroll, Math.max(0, listOffsetTop + (anchorIdx + anchorRef.current.fracOffset) * stride))
          if (Math.abs(desired - el.scrollTop) > 1) {
            effectiveScrollTop = desired
            pendingScrollTopRef.current = desired
          }
        }
      } else {
        // Anchored issue disappeared (resolved or filtered out); immediately
        // re-anchor to the surviving visible row so future refreshes stay put.
        const clampedScroll = Math.min(maxScroll, Math.max(0, el.scrollTop))
        const listScrollTop = clampedScroll - listOffsetTop
        if (listScrollTop > 0.5) {
          const idx = Math.min(curIssues.length - 1, Math.floor(listScrollTop / stride))
          const fracOffset = Math.max(0, (listScrollTop - idx * stride) / stride)
          anchorRef.current = { id: curIssues[idx].id, idx, fracOffset }
        } else {
          anchorRef.current = null
        }
      }
    } else if (!preserveAnchor && pendingScrollTopRef.current === null) {
      const listScrollTop = el.scrollTop - listOffsetTop
      if (listScrollTop > 0.5) {
        const idx = Math.min(curIssues.length - 1, Math.floor(listScrollTop / stride))
        const fracOffset = Math.max(0, (listScrollTop - idx * stride) / stride)
        anchorRef.current = { id: curIssues[idx].id, idx, fracOffset }
      } else {
        anchorRef.current = null
      }
    }

    const next = computeIssueWindow({
      scrollTop: effectiveScrollTop,
      listOffsetTop,
      viewHeight,
      rowHeight: stride,
      totalCount: curIssues.length,
    })
    const rangeChanged = next.start !== windowRangeRef.current.start || next.end !== windowRangeRef.current.end
    if (heightChanged) {
      rowHeightRef.current = measured
      setRowHeight(measured)
    }
    if (rangeChanged) {
      windowRangeRef.current = next
      setWindowRange(next)
    }
    // If no React commit will follow this sync (e.g. ResizeObserver adjusted
    // scrollTop within the same window), apply and clear immediately so a stale
    // pendingScrollTop can never linger and yank the user on a later scroll.
    if (pendingScrollTopRef.current !== null && !heightChanged && !rangeChanged) {
      const pending = pendingScrollTopRef.current
      pendingScrollTopRef.current = null
      if (Math.abs(el.scrollTop - pending) > 1) {
        el.scrollTop = pending
      }
    }
  }, [])

  const handleScroll = useCallback(() => {
    syncWindow(false)
  }, [syncWindow])

  const handleWindowedRowKeyDown = useCallback((e: ReactKeyboardEvent<HTMLDivElement>, idx: number, visStart: number, visEnd: number) => {
    if (e.key !== 'Tab' || e.ctrlKey || e.altKey || e.metaKey) return
    const focusables = Array.from(
      e.currentTarget.querySelectorAll<HTMLElement>('button:not([disabled]), a[href], [tabindex]:not([tabindex="-1"])'),
    )
    if (focusables.length === 0) return
    const leavingForward = !e.shiftKey && document.activeElement === focusables[focusables.length - 1]
    const leavingBackward = e.shiftKey && document.activeElement === focusables[0]
    if (!leavingForward && !leavingBackward) return

    const curIssues = issuesRef.current
    const targetIdx = leavingBackward ? idx - 1 : idx + 1
    if (targetIdx < 0 || targetIdx >= curIssues.length) return
    // Only intercept when the logical neighbor isn't mounted in the active slice
    // (either from a pinned-focus row or from the first/last rendered row).
    if (targetIdx >= visStart && targetIdx < visEnd) return

    e.preventDefault()
    focusIssueAt(targetIdx, leavingBackward ? 'last' : 'first')
  }, [focusIssueAt])

  useIsomorphicLayoutEffect(() => {
    issuesRef.current = issues
    rowHeightRef.current = rowHeight
    windowRangeRef.current = windowRange
    if (focusedIssueId && !issues.some((item) => item.id === focusedIssueId)) {
      setFocusedIssueId(null)
    }
    if (!shouldWindow) {
      anchorRef.current = null
      pendingScrollTopRef.current = null
      pendingFocusRef.current = null
      lastTotalCountRef.current = issues.length
      if (windowRange.start !== 0 || windowRange.end !== ISSUE_WINDOW_INITIAL_END) {
        const reset = { start: 0, end: ISSUE_WINDOW_INITIAL_END }
        windowRangeRef.current = reset
        setWindowRange(reset)
      }
      return
    }
    syncWindow(true)
  }, [shouldWindow, issues, rowHeight, canInvestigate, noticeLayoutKey, syncWindow])

  useIsomorphicLayoutEffect(() => {
    const el = scrollRef.current
    const pendingScroll = pendingScrollTopRef.current
    if (pendingScroll !== null && el) {
      pendingScrollTopRef.current = null
      if (Math.abs(el.scrollTop - pendingScroll) > 1) {
        el.scrollTop = pendingScroll
      }
    }
    const pendingFocus = pendingFocusRef.current
    if (pendingFocus && rowsRef.current) {
      pendingFocusRef.current = null
      const rows = rowsRef.current.children
      for (let i = 0; i < rows.length; i++) {
        const row = rows[i] as HTMLElement
        if (row.dataset.issueId !== pendingFocus.id) continue
        const focusables = row.querySelectorAll<HTMLElement>('button:not([disabled]), a[href], [tabindex]:not([tabindex="-1"])')
        const target = pendingFocus.edge === 'last' ? focusables[focusables.length - 1] : focusables[0]
        target?.focus({ preventScroll: true })
        break
      }
    }
  }, [rowHeight, windowRange, issues, canInvestigate, noticeLayoutKey, focusedIssueId])

  useEffect(() => {
    if (!shouldWindow) return
    const el = scrollRef.current
    const rowsEl = rowsRef.current
    const noticesEl = noticesRef.current
    if (!el || typeof ResizeObserver === 'undefined') return
    lastClientHeightRef.current = el.clientHeight
    lastListOffsetTopRef.current = readListOffsetTop(el, listWrapRef.current, readElementZoomScale(el))
    const ro = new ResizeObserver(() => {
      const curEl = scrollRef.current
      if (!curEl) return
      const zoomScale = readElementZoomScale(curEl)
      const measured = measureIssueRowStride(rowsRef.current, rowHeightRef.current, zoomScale)
      const heightChanged = Math.abs(measured - rowHeightRef.current) > 0.01
      const viewChanged = curEl.clientHeight !== lastClientHeightRef.current
      const curListOffsetTop = readListOffsetTop(curEl, listWrapRef.current, zoomScale)
      const listOffsetChanged = Math.abs(curListOffsetTop - lastListOffsetTopRef.current) > 0.5
      if (!heightChanged && !viewChanged && !listOffsetChanged) return
      lastClientHeightRef.current = curEl.clientHeight
      syncWindow(true)
    })
    ro.observe(el)
    if (rowsEl) ro.observe(rowsEl)
    if (noticesEl) ro.observe(noticesEl)
    return () => ro.disconnect()
  }, [shouldWindow, syncWindow])

  const visibleEnd = shouldWindow ? Math.min(windowRange.end, issues.length) : issues.length
  const visibleStart = shouldWindow
    ? (windowRange.start >= issues.length
        ? Math.max(0, issues.length - ISSUE_WINDOW_INITIAL_END)
        : windowRange.start)
    : 0
  const focusedIdx = shouldWindow && focusedIssueId ? issues.findIndex((item) => item.id === focusedIssueId) : -1
  const pinnedBeforeIdx = focusedIdx >= 0 && focusedIdx < visibleStart ? focusedIdx : -1
  const pinnedAfterIdx = focusedIdx >= visibleEnd && focusedIdx < issues.length ? focusedIdx : -1
  const renderedEntries: Array<{ issue: Issue; idx: number; pinned: boolean }> = []
  if (pinnedBeforeIdx >= 0) {
    renderedEntries.push({ issue: issues[pinnedBeforeIdx], idx: pinnedBeforeIdx, pinned: true })
  }
  for (let i = visibleStart; i < visibleEnd; i++) {
    renderedEntries.push({ issue: issues[i], idx: i, pinned: false })
  }
  if (pinnedAfterIdx >= 0) {
    renderedEntries.push({ issue: issues[pinnedAfterIdx], idx: pinnedAfterIdx, pinned: true })
  }
  const topSpacerPx = shouldWindow ? visibleStart * rowHeight : 0
  const bottomSpacerPx = shouldWindow ? Math.max(0, issues.length - visibleEnd) * rowHeight : 0

  return (
    <div className="flex max-h-[30rem] flex-col rounded-xl border border-theme-border bg-theme-surface shadow-theme-sm @[760px]/home:sticky @[760px]/home:top-0 @[760px]/home:min-h-0 @[760px]/home:flex-1 @[760px]/home:max-h-[calc(100cqh-1rem)]">
      <div className="flex items-center justify-between px-5 py-3 border-b border-theme-border/50 shrink-0">
        <div className="flex items-center gap-2">
          <AlertTriangle className={clsx('w-4 h-4', titleClass)} />
          <span className={clsx('text-xs font-semibold uppercase tracking-wider', titleClass)}>Active Issues</span>
        </div>
        <div className="flex items-center gap-2">
          <button
            type="button"
            className="rounded-md px-2 py-1 text-xs font-medium text-accent-text transition-colors hover:bg-accent-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-radar-accent,var(--accent))]/40"
            onClick={onNavigateToIssues}
          >
            View all
          </button>
          {isRefreshing && !isLoading && (
            <Loader2 className="h-3.5 w-3.5 animate-spin text-theme-text-tertiary" aria-label="Refreshing issues" />
          )}
          <span className={clsx('badge rounded-full', countClass)}>{countLabel}</span>
        </div>
      </div>
      <div
        ref={scrollRef}
        onScroll={shouldWindow ? handleScroll : undefined}
        className={clsx('overflow-y-auto flex-1 min-h-0', shouldWindow && '[overflow-anchor:none]')}
      >
        {isLoading ? (
          <ProblemsPanelState
            icon={<Loader2 className="h-5 w-5 animate-spin text-theme-text-tertiary" />}
            title="Loading issues"
            body="Checking live cluster issues for the selected scope."
          />
        ) : hasHardError ? (
          <ProblemsPanelState
            icon={<AlertTriangle className="h-5 w-5 text-amber-500" />}
            title="Issues unavailable"
            body={formatIssueError(error)}
          />
        ) : (
          <>
            <div ref={noticesRef}>
            {!!error && (
              <ProblemsPanelNotice tone="warning">
                Issue refresh failed. Showing the last successful result.
              </ProblemsPanelNotice>
            )}
            {visibility?.impact && (
              <ProblemsPanelNotice tone="warning">
                Limited visibility - {visibility.impact} Results may be incomplete.
              </ProblemsPanelNotice>
            )}
            {protection && <ProblemsPanelNotice tone="quiet">{protection.note}</ProblemsPanelNotice>}
            {(returned.length > 0 || hasLimitedVisibility) && unchecked && (
              onlyLoading ? (
                <ProblemsPanelNotice tone="quiet" loading>
                  <p><UncheckedLoadingLine kinds={loadingKinds} /></p>
                </ProblemsPanelNotice>
              ) : (
                <ProblemsPanelNotice tone="warning">
                  {uncheckedLines.map((line) => <p key={line}>{line}</p>)}
                  {uncheckedHelp}
                </ProblemsPanelNotice>
              )
            )}
            {isTruncated && (
              <ProblemsPanelNotice tone="neutral">
                Showing {totalReturned} of {issueCount} issues. Narrow by namespace to see the rest.
              </ProblemsPanelNotice>
            )}
            </div>

            {returned.length === 0 ? (
              <ProblemsPanelState
                icon={
                  onlyLoading && !hasLimitedVisibility
                    ? <Loader2 className="h-5 w-5 animate-spin text-theme-text-tertiary" />
                    : hasLimitedVisibility || unchecked
                      ? <AlertTriangle className="h-5 w-5 text-amber-500" />
                      : <CheckCircle className="h-5 w-5 text-green-500" />
                }
                title={hasLimitedVisibility ? 'No visible active issues' : onlyLoading ? 'No issues found yet' : unchecked ? 'No issues found' : protection ? 'No visible active issues' : 'No active issues'}
                body={
                  hasLimitedVisibility
                    ? 'Radar could not read every workload source in this scope.'
                    : onlyLoading
                      ? <UncheckedLoadingLine kinds={loadingKinds} />
                      : unchecked
                        ? uncheckedLines.join(' ')
                        : protection ? 'No critical or warning issues in the checks Radar ran.' : 'No critical or warning issues across the selected scope.'
                }
                action={unchecked && !onlyLoading && !hasLimitedVisibility ? uncheckedHelp : undefined}
              />
            ) : (
              <div ref={listWrapRef} data-issue-list-wrap="true" className="relative">
                {topSpacerPx > 0 && <div aria-hidden style={{ height: topSpacerPx }} />}
                {shouldWindow && visibleStart > 0 && pinnedBeforeIdx !== 0 && (
                  <span
                    tabIndex={0}
                    data-window-sentinel="start"
                    className="sr-only"
                    onFocus={() => focusIssueAt(0, 'first')}
                  />
                )}
                <div ref={rowsRef} role="list" className="relative">
                {renderedEntries.map(({ issue, idx, pinned }) => {
                  // A few issues have room for what the cluster said; a long list keeps it on hover.
                  const showMessages = issues.length <= ISSUE_MESSAGE_LINES_UP_TO
                  const ref = subjectRef(issue)
                  const partialUnknown = issue.onset_coverage?.unknown ?? 0
                  const partialOnset = Boolean(issue.first_seen && partialUnknown > 0)
                  const age = issue.first_seen ? `${partialOnset ? '≥' : ''}${formatCompactAge(issue.first_seen)}` : ''
                  const timing = issueTimingForDisplay(issue)
                  const meta = (age || timing) && (
                    <span className={clsx('ml-auto flex shrink-0 items-center gap-2', canInvestigate && [HOVER_REVEAL_REST, ISSUE_ROW_META_TOUCH_CLASS])}>
                      {age && (
                        <Tooltip content={issueFirstSeenTitle(issue)} delay={100} disabled={canInvestigate}>
                          <span className="text-[10px] leading-none text-theme-text-tertiary tabular-nums">{age}</span>
                        </Tooltip>
                      )}
                      {timing && (
                        <Tooltip content={timing.tooltip} delay={100} disabled={canInvestigate}>
                          <span className="text-[10px] leading-none text-theme-text-secondary">{timing.chip}</span>
                        </Tooltip>
                      )}
                    </span>
                  )
                  const detail = [issue.reason, issue.message].filter(Boolean).join(' - ')

                  return (
                    <div
                      key={issue.id}
                      role="listitem"
                      aria-setsize={issues.length}
                      aria-posinset={idx + 1}
                      data-issue-id={issue.id}
                      data-pinned-focus={pinned ? 'true' : undefined}
                      style={pinned ? { position: 'absolute', top: (idx - visibleStart) * rowHeight, left: 0, right: 0 } : undefined}
                      onFocus={() => setFocusedIssueId(issue.id)}
                      onBlur={(e) => {
                        if (!e.currentTarget.contains(e.relatedTarget as Node | null)) {
                          setFocusedIssueId((prev) => (prev === issue.id ? null : prev))
                        }
                      }}
                      onKeyDown={shouldWindow ? (e) => handleWindowedRowKeyDown(e, idx, visibleStart, visibleEnd) : undefined}
                      className={clsx('group relative', idx < issues.length - 1 && 'border-b border-theme-border')}
                    >
                      <button
                        type="button"
                        className="w-full flex items-start gap-2 px-3 py-1.5 group-hover:bg-theme-hover group-has-[:focus-visible]:bg-theme-hover transition-colors text-left"
                        onClick={() => {
                          recordUsageEvent({ type: 'ui', name: 'issue_action:open' })
                          if (onNavigateToIssue) {
                            onNavigateToIssue(issue)
                            return
                          }
                          onResourceClick({
                            kind: ref.kind,
                            namespace: ref.namespace ?? '',
                            name: ref.name,
                            group: ref.group ?? '',
                          })
                        }}
                      >
                        <StatusDot tone={issue.severity === 'critical' ? 'unhealthy' : 'degraded'} className="mt-[5px] shrink-0" />
                        {/* Exactly two lines at any width: what is wrong, then which object.
                            Nothing wraps; the namespace gives way before the name, and the
                            name loses its middle, where generated names repeat themselves. */}
                        <Tooltip content={detail || undefined} wrapperClassName="min-w-0 flex-1">
                        <div className="min-w-0 flex-1">
                          <div className="flex min-w-0 items-center gap-1.5 whitespace-nowrap">
                            <span className="min-w-0 truncate text-xs font-medium text-theme-text-primary">{issueTitle(issue)}</span>
                            {meta}
                          </div>
                          <div className="mt-0.5 flex min-w-0 items-baseline gap-1.5 whitespace-nowrap text-[11px]">
                            <span className="flex min-w-0 max-w-[45%] shrink-0 text-theme-text-tertiary"><MiddleEllipsis text={KIND_ABBREVIATIONS[issue.kind] ?? issue.kind} /></span>
                            <span className="flex min-w-0 shrink text-theme-text-secondary"><MiddleEllipsis text={issue.name} /></span>
                            {issue.namespace && <span className="min-w-0 shrink-[8] truncate text-[10px] text-theme-text-tertiary">{issue.namespace}</span>}
                          </div>
                          {showMessages && issue.message && <div className="mt-0.5 line-clamp-2 whitespace-normal break-words text-[11px] leading-4 text-theme-text-tertiary">{issue.message}</div>}
                        </div>
                        </Tooltip>
                        {/* The tooltip is pointer-only; keyboard and screen-reader users get the reason here. */}
                        {detail && <span className="sr-only">{`: ${detail}`}</span>}
                      </button>
                      {canInvestigate && (
                        <div className={ISSUE_ROW_ACTION_CLASS}>
                          <span aria-hidden className={clsx(ISSUE_ROW_STRUT, 'text-[10px] py-0.5')}>{'\u200b'}</span>
                          <span className={ISSUE_ROW_ACTION_HIT_CLASS}>
                            <IssueDiagnoseButton size="compact" issueId={issue.id} kind={ref.kind} group={ref.group} namespace={ref.namespace ?? ''} name={ref.name} />
                          </span>
                        </div>
                      )}
                    </div>
                  )
                })}
                </div>
                {shouldWindow && visibleEnd < issues.length && pinnedAfterIdx !== issues.length - 1 && (
                  <span
                    tabIndex={0}
                    data-window-sentinel="end"
                    className="sr-only"
                    onFocus={() => focusIssueAt(issues.length - 1, 'last')}
                  />
                )}
                {bottomSpacerPx > 0 && <div aria-hidden style={{ height: bottomSpacerPx }} />}
                {overdue > 1 && (
                  <button type="button" onClick={onNavigateToIssues}
                    className={clsx('flex w-full items-center gap-2 px-3 py-2 text-left text-xs font-medium text-theme-text-primary hover:bg-theme-hover', issues.length > 0 && 'border-t border-theme-border')}>
                    <StatusDot tone="degraded" />
                    {overdue} ExternalSecret refreshes overdue
                  </button>
                )}
              </div>
            )}
          </>
        )}
      </div>
      {warningEvents > 0 && onNavigateToWarningEvents && (
        // Counted from the Events the API server still keeps, which it drops
        // after its event TTL (an hour unless the cluster sets another).
        <Tooltip content="Warning events the cluster still keeps. Kubernetes drops events after an hour unless the cluster is set to keep them longer." wrapperClassName="!flex shrink-0 border-t border-theme-border/50">
          <button
            type="button"
            onClick={onNavigateToWarningEvents}
            className="flex w-full items-center gap-1.5 px-5 py-2 text-left text-xs text-theme-text-tertiary transition-colors hover:bg-theme-hover hover:text-theme-text-secondary"
          >
            <span><span className="num tabular-nums text-amber-600 dark:text-amber-400">{formatCount(warningEvents)}</span> recent warning {warningEvents === 1 ? 'event' : 'events'}</span>
            <span className="ml-auto shrink-0">Timeline →</span>
          </button>
        </Tooltip>
      )}
    </div>
  )
}

const ISSUE_MESSAGE_LINES_UP_TO = 8
const useIsomorphicLayoutEffect = typeof document !== 'undefined' ? useLayoutEffect : useEffect

function readListOffsetTop(el: HTMLDivElement, wrapEl: HTMLDivElement | null, zoomScale = 1): number {
  if (!wrapEl) return 0
  const safeScale = zoomScale > 0 ? zoomScale : 1
  const elRect = el.getBoundingClientRect()
  return elRect.height > 0
    ? Math.max(0, (wrapEl.getBoundingClientRect().top - elRect.top) / safeScale + el.scrollTop - el.clientTop)
    : Math.max(0, wrapEl.offsetTop - el.offsetTop)
}

function ProblemsPanelState({ icon, title, body, action }: { icon: ReactNode; title: string; body: ReactNode; action?: ReactNode }) {
  return (
    <div className="flex min-h-[220px] flex-col items-center justify-center gap-2 px-6 py-10 text-center">
      <div className="flex h-9 w-9 items-center justify-center rounded-full bg-theme-elevated">
        {icon}
      </div>
      <p className="text-sm font-medium text-theme-text-primary">{title}</p>
      <p className="max-w-[280px] text-xs leading-5 text-theme-text-secondary">{body}</p>
      {action && <div className="w-full max-w-[280px]">{action}</div>}
    </div>
  )
}

const NO_UNCHECKED: UncheckedNotice = { lines: [], loadingKinds: [], onlyLoading: false }

function ProblemsPanelNotice({ tone, loading = false, children }: { tone: 'warning' | 'neutral' | 'quiet'; loading?: boolean; children: ReactNode }) {
  return (
    <div className="px-3 pt-3">
      <div
        className={clsx(
          'relative rounded-lg border px-3 text-xs leading-5',
          loading && 'loading-border',
          tone === 'warning'
            ? 'border-amber-500/20 bg-amber-500/10 py-2 text-theme-text-secondary'
            : tone === 'quiet'
              ? 'border-theme-border py-1.5 text-theme-text-tertiary'
              : 'border-theme-border bg-theme-elevated py-2 text-theme-text-secondary',
        )}
      >
        {children}
      </div>
    </div>
  )
}

function formatIssueError(error: unknown): string {
  return error instanceof Error && error.message
    ? error.message
    : 'Failed to load active issues.'
}
