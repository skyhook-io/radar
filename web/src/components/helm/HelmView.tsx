import { useState, useMemo, useRef, useEffect, useCallback, forwardRef } from 'react'
import { canHaveRemoteManager, RemoteManagerLinks, remoteUpgradeHint, reconciles, releaseManagers, useRemoteManagers } from '../gitops/RemoteManagers'
import type { RemoteManager } from '../../context/NavCustomization'
import { HiddenK3sBadge, ReleaseControllerBadge, managedByOtherController, releaseControllerOf } from './releaseController'
import type { HelmReleaseController } from '@skyhook-io/k8s-ui'
import { useRegisterShortcuts } from '../../hooks/useKeyboardShortcuts'
import { GitBranch, Package, Search, ArrowUpCircle, LayoutGrid, List, Shield, ChevronRight, RotateCcw, Clock } from 'lucide-react'
import { CertaintyGlyph, PaneLoader, PageHeader, SortableTh, FreshnessControl, type SortDir, Input, naturalSort, usePhoneLayout } from '@skyhook-io/k8s-ui'
import { DialogPresence } from '@skyhook-io/k8s-ui/components/ui/DialogPresence'
import { useConnection } from '../../context/ConnectionContext'
import { clsx } from 'clsx'
import { useHelmInventory, useHelmBatchUpgradeInfo, isForbiddenError } from '../../api/client'
import type { HelmOperation, HelmRelease, ObservedHelmRelease, SelectedHelmRelease, UpgradeInfo, ChartSource } from '../../types'
import { getStatusColor, formatAge, isHelmReleaseActionable, PROTECTED_RECORDS, storedInProtectedNamespace, unexpectedStorageGap } from './helm-utils'
import { SEVERITY_BADGE, SEVERITY_DOT, SEVERITY_TEXT } from '../../utils/badge-colors'
import { Tooltip } from '../ui/Tooltip'
import { openTooltipOnKeyboardFocusOnly } from '@skyhook-io/k8s-ui/components/ui/Tooltip'
import { ChartBrowser } from './ChartBrowser'
import { InstallWizard } from './InstallWizard'
import { ObservedHelmNotice } from './ObservedHelmNotice'
import { NotCheckedBadge } from './NotCheckedBadge'

// The list tables' density (TABLE_DENSITY in k8s-ui's table-density.ts), repeated:
// radar-app supports k8s-ui releases older than that module.
const HELM_CELL = 'px-3.5 py-2.5'

type ViewTab = 'releases' | 'charts'

interface HelmViewProps {
  namespaces: string[]
  selectedRelease?: SelectedHelmRelease | null
  onReleaseClick?: (namespace: string, name: string, storageNamespace?: string, observed?: boolean, storageNotCollected?: boolean) => void
}

export function HelmView({ namespaces, selectedRelease, onReleaseClick }: HelmViewProps) {
  const [activeTab, setActiveTab] = useState<ViewTab>('releases')
  const [searchTerm, setSearchTerm] = useState('')
  const [selectedChart, setSelectedChart] = useState<{ repo: string; chart: string; version: string; source: ChartSource } | null>(null)

  const { data: inventory, isPending: isLoading, error: releasesError, dataUpdatedAt: releasesUpdatedAt, isFetching: releasesFetching, refetch: refetchReleases } = useHelmInventory(namespaces)
  const releases = inventory?.releases
  const observed = inventory?.observed
  const degraded = Boolean(inventory?.storageDenied)
  const unexpectedGap = Boolean(unexpectedStorageGap(inventory))
  const storageNotCollected = Boolean(inventory?.storageNotCollected)
  // Revision and update time exist only on rows from Helm's storage.
  const showHelmColumns = !degraded || Boolean(releases?.length)
  const rowCount = inventory ? inventory.releases.length + inventory.observed.length : undefined
  const isForbidden = isForbiddenError(releasesError)
  const releasesErrorMessage = releasesError instanceof Error ? releasesError.message : 'Failed to load Helm releases'

  // Lazy load upgrade info after releases are loaded
  const { data: upgradeInfo, isLoading: upgradeLoading, error: upgradeError, refetch: refetchUpgradeInfo } = useHelmBatchUpgradeInfo(
    // Some older Radars fail the whole check when asked about the namespace they protect.
    namespaces.filter((ns) => ns !== inventory?.storageProtectedNamespace),
    Boolean(releases && releases.length > 0)
  )
  const upgradeErrorMessage = upgradeError instanceof Error ? upgradeError.message : 'Upgrade checks failed'

  const { connection } = useConnection()
  // A manual refetch ignores the query's enabled flag, and with no rows from
  // Helm there is nothing to check.
  const refetchAll = () => Promise.all([refetchReleases(), refresh(), ...(releases?.length ? [refetchUpgradeInfo()] : [])])

  // Filter releases by search term
  // Resources-table cycle: asc → desc → off (null restores the default order).
  const [sort, setSort] = useState<{ key: HelmSortKey; dir: SortDir } | null>(null)
  const onSort = useCallback(
    (key: HelmSortKey) =>
      setSort((prev) => {
        if (!prev || prev.key !== key) return { key, dir: 'asc' }
        if (prev.dir === 'asc') return { key, dir: 'desc' }
        return null
      }),
    [],
  )
  // Phones hide these columns, so a sort on one of them (set at a wider
  // width) would order the list with no visible header; fall back to the
  // default order there instead.
  const isPhone = usePhoneLayout()
  const effectiveSort = isPhone && sort && PHONE_HIDDEN_SORT_KEYS.has(sort.key) ? null : sort

  const filteredReleases = useMemo(() => {
    const defaultKey = (release: HelmRelease | ObservedHelmRelease) => `${release.namespace} ${release.name}`
    const rows: HelmListRow[] = [
      ...naturalSort(releases ?? [], defaultKey).map((release): HelmListRow => ({ observed: false, release })),
      ...naturalSort(observed ?? [], defaultKey).map((release): HelmListRow => ({ observed: true, release })),
    ]
    const term = searchTerm.trim().toLowerCase()
    const filtered = term
      ? rows.filter(
          (row) =>
            row.release.name.toLowerCase().includes(term) ||
            row.release.namespace.toLowerCase().includes(term) ||
            row.release.chart?.toLowerCase().includes(term) ||
            (row.observed && row.release.otherCharts?.some((label) => label.toLowerCase().includes(term)))
        )
      : rows

    return effectiveSort ? sortRows(filtered, effectiveSort.key, effectiveSort.dir) : filtered
  }, [releases, observed, searchTerm, effectiveSort])

  const { index: managerIndex, refresh } = useRemoteManagers(activeTab === 'releases' && filteredReleases.some(row => canHaveRemoteManager(row.release)))

  // Keyboard navigation state
  const searchInputRef = useRef<HTMLInputElement>(null)
  const highlightedRowRef = useRef<HTMLTableRowElement>(null)
  const [highlightedIndex, setHighlightedIndex] = useState(-1)
  const filteredReleasesCountRef = useRef(0)
  filteredReleasesCountRef.current = filteredReleases.length

  // Reset highlight when the visible order changes (search or sort) — otherwise
  // the index would point at whatever release shifted into that row.
  useEffect(() => { setHighlightedIndex(-1) }, [searchTerm, effectiveSort])

  // Scroll highlighted row into view
  useEffect(() => {
    if (highlightedIndex >= 0 && highlightedRowRef.current) {
      highlightedRowRef.current.scrollIntoView({ block: 'nearest' })
    }
  }, [highlightedIndex])

  // Helper: get release at highlighted index
  const getHighlightedRelease = useCallback(() => {
    if (highlightedIndex < 0 || highlightedIndex >= filteredReleases.length) return null
    return filteredReleases[highlightedIndex]
  }, [highlightedIndex, filteredReleases])

  // Register Helm keyboard shortcuts
  useRegisterShortcuts([
    {
      id: 'helm-search',
      keys: '/',
      description: 'Focus search',
      category: 'Search',
      scope: 'helm',
      handler: () => searchInputRef.current?.focus(),
    },
    {
      id: 'helm-nav-down',
      keys: 'j',
      description: 'Next row',
      category: 'Helm',
      scope: 'helm',
      handler: () => setHighlightedIndex(i => {
        const max = filteredReleasesCountRef.current - 1
        return i < max ? i + 1 : i
      }),
    },
    {
      id: 'helm-nav-down-arrow',
      keys: 'ArrowDown',
      description: 'Next row',
      category: 'Helm',
      scope: 'helm',
      handler: () => setHighlightedIndex(i => {
        const max = filteredReleasesCountRef.current - 1
        return i < max ? i + 1 : i
      }),
    },
    {
      id: 'helm-nav-up',
      keys: 'k',
      description: 'Previous row',
      category: 'Helm',
      scope: 'helm',
      handler: () => setHighlightedIndex(i => i > 0 ? i - 1 : 0),
    },
    {
      id: 'helm-nav-up-arrow',
      keys: 'ArrowUp',
      description: 'Previous row',
      category: 'Helm',
      scope: 'helm',
      handler: () => setHighlightedIndex(i => i > 0 ? i - 1 : 0),
    },
    {
      id: 'helm-open',
      keys: 'Enter',
      description: 'Open release detail',
      category: 'Helm',
      scope: 'helm',
      handler: () => {
        const row = getHighlightedRelease()
        if (row) onReleaseClick?.(row.release.namespace, row.release.name, row.release.storageNamespace, row.observed, row.observed && storageNotCollected)
      },
      enabled: highlightedIndex >= 0,
    },
    {
      id: 'helm-clear-highlight',
      keys: 'Escape',
      description: 'Clear highlight / blur search',
      category: 'Helm',
      scope: 'helm',
      handler: () => {
        if (highlightedIndex >= 0) setHighlightedIndex(-1)
        else searchInputRef.current?.blur()
      },
    },
  ])

  const handleChartSelect = (repo: string, chart: string, version: string, source: ChartSource) => {
    setSelectedChart({ repo, chart, version, source })
  }

  const handleInstallSuccess = (releaseNamespace: string, releaseName: string) => {
    setSelectedChart(null)
    setActiveTab('releases')
    refetchReleases()
    // Navigate to the new release
    onReleaseClick?.(releaseNamespace, releaseName)
  }

  return (
    <div className="flex h-full w-full">
      {/* Main Content */}
      <div className="flex-1 flex flex-col overflow-hidden min-w-0 w-full">
        {/* Page header — consistent across views; the tabs + search sit below. */}
        <div className="px-4 pt-4 pb-1">
          <PageHeader
            page="helm"
            icon={Package}
            title="Helm"
            description="Installed Helm releases and the chart catalog for this cluster."
            actions={
              activeTab === 'releases' ? (
                <FreshnessControl
                  mode="snapshot"
                  dataUpdatedAt={releasesUpdatedAt}
                  isFetching={releasesFetching || upgradeLoading}
                  onRefresh={refetchAll}
                  connectionState={connection.state}
                />
              ) : undefined
            }
          />
        </div>
        {/* Tab bar */}
        <div className="flex items-center gap-1 px-4 pt-3 border-b border-theme-border bg-theme-surface/50">
          <button
            onClick={() => setActiveTab('releases')}
            className={clsx(
              'flex items-center gap-2 px-4 py-2.5 text-sm font-medium border-b-2 -mb-px transition-colors',
              activeTab === 'releases'
                ? 'text-theme-text-primary border-blue-500'
                : 'text-theme-text-secondary border-transparent hover:text-theme-text-primary hover:border-theme-border'
            )}
          >
            <List className="w-4 h-4" />
            Installed
            {rowCount !== undefined && (
              <span className="badge-sm bg-theme-elevated">
                {rowCount}
              </span>
            )}
          </button>
          <button
            onClick={() => setActiveTab('charts')}
            className={clsx(
              'flex items-center gap-2 px-4 py-2.5 text-sm font-medium border-b-2 -mb-px transition-colors',
              activeTab === 'charts'
                ? 'text-theme-text-primary border-blue-500'
                : 'text-theme-text-secondary border-transparent hover:text-theme-text-primary hover:border-theme-border'
            )}
          >
            <LayoutGrid className="w-4 h-4" />
            Catalog
          </button>
        </div>

        {activeTab === 'releases' ? (
          <>
            {/* Releases Toolbar */}
            <div className={clsx('flex items-center gap-4 border-b border-theme-border bg-theme-surface/50 shrink-0', 'px-4 py-2.5')}>
              <div className="flex-1 relative">
                <Search className="absolute left-3 top-1/2 -translate-y-1/2 w-4 h-4 text-theme-text-tertiary" />
                <Input
                  ref={searchInputRef}
                  placeholder="Search releases..."
                  value={searchTerm}
                  onChange={(e) => setSearchTerm(e.target.value)}
                  className={clsx('w-full max-w-md pl-10 pr-4 bg-theme-elevated border border-theme-border-light rounded-lg text-sm text-theme-text-primary placeholder-theme-text-disabled focus:outline-none focus:ring-2 focus:ring-blue-500', 'py-1.5')}
                />
              </div>
            </div>

            {/* Releases Table */}
            <div className="flex-1 overflow-auto">
              {upgradeError && !!releases?.length && (
                <div className="m-4 rounded-lg border border-amber-500/30 bg-amber-500/10 px-3 py-2 text-sm text-amber-300">
                  Upgrade checks failed: {upgradeErrorMessage}
                </div>
              )}
              {inventory && degraded && <ObservedHelmNotice inventory={inventory} />}
              {isLoading ? (
                <PaneLoader className="h-full" />
              ) : isForbidden ? (
                <div className="flex flex-col items-center justify-center h-full text-theme-text-tertiary">
                  <Shield className="w-8 h-8 text-amber-400 mb-2" />
                  <p className="text-theme-text-secondary font-medium">Access Restricted</p>
                  <p className="text-sm mt-1">Insufficient permissions to list Helm releases</p>
                </div>
              ) : releasesError ? (
                <div className="flex flex-col items-center justify-center h-full text-theme-text-tertiary gap-3 px-6 text-center">
                  <Package className="w-10 h-10 text-amber-400" />
                  <div>
                    <p className="text-theme-text-secondary font-medium">Failed to load Helm releases</p>
                    <p className="text-sm mt-1 break-all">{releasesErrorMessage}</p>
                  </div>
                  <button
                    onClick={() => refetchReleases()}
                    className="px-3 py-1.5 text-sm text-theme-text-primary border border-theme-border rounded-lg hover:bg-theme-elevated transition-colors"
                  >
                    Retry
                  </button>
                </div>
              ) : unexpectedGap && rowCount === 0 ? (
                <div className="flex flex-col items-center justify-center gap-2 px-6 py-16 text-center text-theme-text-tertiary">
                  <Package className="w-12 h-12 text-theme-text-disabled" />
                  <span className="text-theme-text-secondary">No releases found on the objects you can read</span>
                  <span className="max-w-lg text-sm">This doesn’t mean there are no releases: they may be in namespaces you can’t read, or have no objects.</span>
                </div>
              ) : filteredReleases.length === 0 ? (
                <div className="flex flex-col items-center justify-center h-full text-theme-text-tertiary gap-2">
                  <Package className="w-12 h-12 text-theme-text-disabled" />
                  <span>No Helm releases found</span>
                  {inventory?.storageProtectedNamespace && (
                    <span className="max-w-lg px-6 text-center text-sm">Radar protects its own namespace, {inventory.storageProtectedNamespace}, so a release stored there may not be listed.</span>
                  )}
                  {searchTerm && (
                    <button
                      onClick={() => setSearchTerm('')}
                      className="text-blue-400 hover:text-blue-300 text-sm"
                    >
                      Clear search
                    </button>
                  )}
                  {!searchTerm && !unexpectedGap && (
                    <button
                      onClick={() => setActiveTab('charts')}
                      className="mt-2 px-4 py-2 text-sm text-skyhook-400 hover:text-skyhook-300 border border-skyhook-500/30 rounded-lg hover:bg-skyhook-500/10 transition-colors"
                    >
                      Browse charts to install
                    </button>
                  )}
                </div>
              ) : (
                // On phones the fixed-width columns would leave Name no room;
                // what they hide is all in the release detail.
                <table className="w-full table-fixed">
                  <thead className="bg-theme-base sticky top-0 z-10">
                    <tr>
                      <SortableTh label="Name" sortKey="name" activeKey={effectiveSort?.key ?? null} direction={effectiveSort?.dir ?? 'asc'} onSort={onSort} className="w-[28%] phone:w-auto" />
                      <SortableTh label="Namespace" sortKey="namespace" activeKey={effectiveSort?.key ?? null} direction={effectiveSort?.dir ?? 'asc'} onSort={onSort} className="w-[18%] phone:hidden" />
                      <SortableTh label="Chart" sortKey="chart" activeKey={effectiveSort?.key ?? null} direction={effectiveSort?.dir ?? 'asc'} onSort={onSort} className="w-[22%] phone:hidden" />
                      <SortableTh label="App Version" sortKey="appVersion" activeKey={effectiveSort?.key ?? null} direction={effectiveSort?.dir ?? 'asc'} onSort={onSort} className="w-24 hidden xl:table-cell" />
                      <SortableTh label="Status" sortKey="status" activeKey={effectiveSort?.key ?? null} direction={effectiveSort?.dir ?? 'asc'} onSort={onSort} className="w-40 phone:w-[6.5rem]" />
                      {showHelmColumns && <SortableTh label="Rev" sortKey="revision" activeKey={effectiveSort?.key ?? null} direction={effectiveSort?.dir ?? 'asc'} onSort={onSort} className="w-16 phone:hidden" />}
                      {showHelmColumns && <SortableTh label="Updated" sortKey="updated" activeKey={effectiveSort?.key ?? null} direction={effectiveSort?.dir ?? 'asc'} onSort={onSort} className="w-24 phone:hidden" />}
                    </tr>
                  </thead>
                  <tbody className="table-divide-subtle">
                    {filteredReleases.map((row, index) => {
                      const { release } = row
                      const shared = {
                        managers: releaseManagers(managerIndex, release),
                        ref: index === highlightedIndex ? highlightedRowRef : null,
                        isSelected:
                          selectedRelease?.namespace === release.namespace &&
                          selectedRelease?.name === release.name &&
                          (selectedRelease?.storageNamespace || selectedRelease?.namespace) === (release.storageNamespace || release.namespace),
                        isHighlighted: index === highlightedIndex,
                        onClick: () => onReleaseClick?.(release.namespace, release.name, release.storageNamespace, row.observed, row.observed && storageNotCollected),
                        onMouseEnter: () => setHighlightedIndex(-1),
                      }
                      return row.observed ? (
                        <ObservedReleaseRow key={releaseIdentityKey(release)} {...shared} release={row.release} protectedRecords={storedInProtectedNamespace(row.release, inventory)} noCallout={!unexpectedGap} showHelmColumns={showHelmColumns} />
                      ) : (
                        <ReleaseRow key={releaseIdentityKey(release)} {...shared} release={row.release} upgradeInfo={upgradeInfo?.releases[releaseIdentityKey(release)]} />
                      )
                    })}
                  </tbody>
                </table>
              )}
            </div>
          </>
        ) : (
          <ChartBrowser onChartSelect={handleChartSelect} />
        )}
      </div>

      {/* Install wizard modal */}
      <DialogPresence>
        {selectedChart && (
          <InstallWizard
            repo={selectedChart.repo}
            chartName={selectedChart.chart}
            version={selectedChart.version}
            source={selectedChart.source}
            onClose={() => setSelectedChart(null)}
            onSuccess={handleInstallSuccess}
          />
        )}
      </DialogPresence>
    </div>
  )
}

function releaseIdentityKey(release: Pick<HelmRelease, 'namespace' | 'name' | 'storageNamespace'>): string {
  return `${release.storageNamespace || release.namespace}/${release.name}`
}

type HelmSortKey = 'name' | 'namespace' | 'chart' | 'appVersion' | 'status' | 'revision' | 'updated'

// Columns the release table hides on phones (the phone: classes on the headers).
const PHONE_HIDDEN_SORT_KEYS: ReadonlySet<HelmSortKey> = new Set<HelmSortKey>(['namespace', 'chart', 'revision', 'updated'])

// A row read from Helm's storage, or one built from the stamps on its objects.
type HelmListRow = { observed: false; release: HelmRelease } | { observed: true; release: ObservedHelmRelease }

// A value only Helm's storage has is unknown on an observed row, and unknown
// sorts last in both directions rather than passing for a low value.
export function sortRows(rows: HelmListRow[], key: HelmSortKey, dir: SortDir): HelmListRow[] {
  const byName = naturalSort(rows, (row) => row.release.name)
  if (key !== 'status' && key !== 'revision' && key !== 'updated') {
    return naturalSort(byName, (row) => row.release[key] ?? '', dir)
  }
  const value = (release: HelmRelease) => (key === 'updated' ? Date.parse(release.updated) || 0 : release[key])
  const stored = byName.filter((row) => !row.observed)
  return [...naturalSort(stored, (row) => value(row.release), dir), ...byName.filter((row) => row.observed)]
}

interface ReleaseRowProps {
  managers?: RemoteManager[]
  release: HelmRelease
  upgradeInfo?: UpgradeInfo
  isSelected: boolean
  isHighlighted?: boolean
  onClick: () => void
  onMouseEnter?: () => void
}

type ObservedReleaseRowProps = Omit<ReleaseRowProps, 'release' | 'upgradeInfo'> & { release: ObservedHelmRelease; protectedRecords: boolean; noCallout: boolean; showHelmColumns: boolean }

// Get actionable tooltip content for health issues
function getActionableTooltip(issue: string | undefined, summary: string | undefined, health: string): React.ReactNode {
  const issueDetails: Record<string, { description: string; action: string }> = {
    OOMKilled: {
      description: 'Container exceeded its memory limit and was killed.',
      action: 'Increase memory limits in Helm values or optimize app memory usage.',
    },
    CrashLoopBackOff: {
      description: 'Container is repeatedly crashing.',
      action: 'Check pod logs for crash reason.',
    },
    ImagePullBackOff: {
      description: 'Cannot pull container image.',
      action: 'Verify image name in Helm values and registry credentials.',
    },
  }

  const details = issue ? issueDetails[issue] : null

  return (
    <div className="max-w-xs">
      <div className={clsx(
        'font-medium',
        health === 'unhealthy' ? SEVERITY_TEXT.error : SEVERITY_TEXT.warning
      )}>
        {summary || issue || health}
      </div>
      {details && (
        <>
          <div className="text-theme-text-secondary text-[10px] mt-1">{details.description}</div>
          <div className="text-blue-400 text-[10px] mt-1.5 border-t border-theme-border pt-1.5">
            💡 {details.action}
          </div>
        </>
      )}
      {!details && issue && (
        <div className="text-blue-400 text-[10px] mt-1.5">Click release for details</div>
      )}
    </div>
  )
}

function getListOperation(release: HelmRelease): HelmOperation | undefined {
  if (release.lastOperation) {
    const releaseStatus = release.status.toLowerCase()
    if (release.lastOperation.status === 'failed' && releaseStatus === 'failed') {
      return undefined
    }
    if (isListOperation(release.lastOperation)) {
      return release.lastOperation
    }
  }
  return release.operations?.find(isListOperation)
}

function isListOperation(operation: HelmOperation): boolean {
  return operation.kind === 'upgrade_rolled_back' || operation.kind === 'rollback' || operation.status === 'stuck_pending'
}

function HelmOperationChip({ operation }: { operation: HelmOperation }) {
  const isPending = operation.status === 'stuck_pending'
  const isRollback = operation.kind === 'upgrade_rolled_back' || operation.kind === 'rollback'
  const Icon = isRollback ? RotateCcw : Clock
  const tone: keyof typeof SEVERITY_BADGE = operation.kind === 'rollback' ? 'info' : isPending ? 'warning' : 'alert'
  const label = operation.kind === 'upgrade_rolled_back'
    ? 'rolled back'
    : operation.kind === 'rollback'
      ? 'rollback'
      : 'stuck'

  return (
    <Tooltip content={
      <div className="max-w-xs">
        <div className="font-medium text-theme-text-primary">{operationSummary(operation)}</div>
        <div className="mt-1 text-[10px] text-theme-text-secondary">{operation.message}</div>
        {operation.failureDescription && (
          <div className="mt-1.5 border-t border-theme-border pt-1.5 text-[10px] text-theme-text-tertiary">
            {operation.failureDescription}
          </div>
        )}
      </div>
    }>
      <span className={clsx('badge-sm shrink-0', SEVERITY_BADGE[tone])} aria-label={operationSummary(operation)}>
        <Icon className="h-3 w-3" />
        <span className="sr-only">{label}</span>
        <span className="hidden 2xl:inline" aria-hidden="true">{label}</span>
      </span>
    </Tooltip>
  )
}

function operationSummary(operation: HelmOperation): string {
  switch (operation.kind) {
    case 'upgrade_rolled_back':
      return 'Helm rolled back after failed upgrade'
    case 'rollback':
      return 'Helm rollback applied'
    case 'pending':
      return 'Helm operation may be stuck'
    case 'upgrade_failed':
      return 'Helm upgrade failed'
    default:
      return 'Helm release failed'
  }
}

function ReleaseHealthBadge({ release, observed }: { release: Pick<HelmRelease, 'resourceHealth' | 'healthIssue' | 'healthSummary'>; observed?: boolean }) {
  if (!release.resourceHealth || release.resourceHealth === 'unknown') return null

  // Healthy objects say nothing about Helm's status, and a failed release can
  // have them, so an observed row states the count instead of a green mark.
  const neutral = observed && release.resourceHealth === 'healthy'
  if (neutral && !release.healthSummary) return null

  const healthStyles: Record<string, { badge: string; dot: string }> = {
    healthy: { badge: SEVERITY_BADGE.success, dot: SEVERITY_DOT.success },
    degraded: { badge: SEVERITY_BADGE.warning, dot: SEVERITY_DOT.warning },
    unhealthy: { badge: SEVERITY_BADGE.error, dot: SEVERITY_DOT.error },
  }

  const style = healthStyles[release.resourceHealth] || healthStyles.healthy
  const tooltipContent = observed ? (
    <div className="max-w-xs">
      {getActionableTooltip(release.healthIssue, release.healthSummary, release.resourceHealth)}
      <div className="mt-1 text-[10px] text-theme-text-secondary">Health of the objects you can read. It doesn’t tell you the release’s Helm status.</div>
    </div>
  ) : getActionableTooltip(release.healthIssue, release.healthSummary, release.resourceHealth)

  return (
    <Tooltip content={tooltipContent}>
      <span className={clsx(
        'badge-sm shrink-0',
        neutral ? SEVERITY_BADGE.neutral : style.badge
      )}>
        {!neutral && <span className={clsx('w-1.5 h-1.5 rounded-full', style.dot)} />}
        {release.healthIssue || (neutral || release.resourceHealth !== 'healthy' ? release.healthSummary : null)}
      </span>
    </Tooltip>
  )
}

const UNREAD_FROM_HELM = 'Helm records this in its release Secret, which wasn’t read here.'

function observedChartLabel(release: ObservedHelmRelease): { text: string; tooltip: string; known: boolean } {
  if (release.chart) {
    if (release.chartVersions?.length) {
      return { text: `${release.chart}, mixed versions`, tooltip: `Its objects carry different versions of ${release.chart}: ${release.chartVersions.join(', ')}.`, known: true }
    }
    const text = release.chartVersion ? `${release.chart}-${release.chartVersion}` : release.chart
    return { text, tooltip: release.chartVersion ? text : `${text}. Its version couldn’t be read from its objects.`, known: true }
  }
  if (release.otherCharts?.length) {
    return { text: 'Several charts', tooltip: `Its objects name these charts, and none matches the release name: ${release.otherCharts.join(', ')}`, known: false }
  }
  return { text: 'Unknown', tooltip: 'Its objects have no helm.sh/chart label.', known: false }
}

const ObservedReleaseRow = forwardRef<HTMLTableRowElement, ObservedReleaseRowProps>(
  function ObservedReleaseRow({ release, protectedRecords, noCallout, managers, showHelmColumns, isSelected, isHighlighted, onClick, onMouseEnter }, ref) {
  const chart = observedChartLabel(release)
  const unread = protectedRecords ? PROTECTED_RECORDS : UNREAD_FROM_HELM
  return (
    <tr
      ref={ref}
      onClick={onClick}
      onMouseEnter={onMouseEnter}
      className={clsx(
        'cursor-pointer transition-colors',
        isSelected
          ? 'selection-strong hover:bg-skyhook-500/30'
          : isHighlighted
            ? 'selection selection-ring'
            : 'hover:bg-theme-surface/50'
      )}
    >
      <td className={clsx(HELM_CELL, 'phone:px-3')}>
        <div className="flex min-w-0 items-center gap-2 phone:flex-wrap phone:gap-y-1">
          <Package className="w-4 h-4 text-theme-text-tertiary shrink-0" />
          <span className="min-w-0 truncate text-sm font-medium text-theme-text-primary phone:max-w-[calc(100%-1.5rem)] phone:shrink-0">{release.name}</span>
          <ReleaseHealthBadge release={release} observed />
          {(protectedRecords || noCallout) && (
            <Tooltip content={unread}>
              <span tabIndex={0} onFocus={openTooltipOnKeyboardFocusOnly} className={clsx('badge-sm shrink-0 whitespace-nowrap', SEVERITY_BADGE.neutral)}>Limited details</span>
            </Tooltip>
          )}
          {managers ? <RemoteManagerLinks managers={managers} variant="badge" openRelease={onClick} /> : <ControllerBadge release={release} />}
        </div>
        <span className="hidden truncate pl-6 text-xs text-theme-text-tertiary phone:block">{release.namespace}</span>
      </td>
      <td className={clsx(HELM_CELL, 'w-[18%] phone:hidden')}>
        <Tooltip content={release.namespace}>
          <span className="block truncate text-sm text-theme-text-secondary">{release.namespace}</span>
        </Tooltip>
      </td>
      <td className={clsx(HELM_CELL, 'w-[22%] phone:hidden')}>
        <Tooltip content={chart.tooltip}>
          <span className={clsx('text-sm truncate block', chart.known ? 'text-theme-text-secondary' : 'text-theme-text-tertiary')}>{chart.text}</span>
        </Tooltip>
      </td>
      <td className={clsx(HELM_CELL, 'w-24 hidden xl:table-cell')}>
        {release.appVersion ? (
          <span className="text-sm text-theme-text-secondary">{release.appVersion}</span>
        ) : release.appVersions?.length ? (
          <Tooltip content={`Its objects carry different app versions: ${release.appVersions.join(', ')}.`}>
            <span className="text-sm text-theme-text-secondary cursor-help">Mixed</span>
          </Tooltip>
        ) : (
          <Tooltip content="No app version could be read from its objects.">
            <span className="text-sm text-theme-text-disabled cursor-help">—</span>
          </Tooltip>
        )}
      </td>
      <td className={clsx(HELM_CELL, 'w-40 phone:w-[6.5rem] phone:px-3')}>
        <div className="flex flex-wrap items-center gap-1">
          <Tooltip content={unread}>
            <span className={clsx('badge', SEVERITY_BADGE.neutral)}>Unknown</span>
          </Tooltip>
          {(release.chartVersions?.length || release.appVersions?.length) ? (
            <Tooltip content={`Its objects carry different versions (${[...(release.chartVersions ?? []), ...(release.appVersions ?? [])].join(', ')}), as an interrupted upgrade can leave them. Helm’s own status can’t be read here.`}>
              <span className={clsx('badge-sm', SEVERITY_BADGE.warning)}>versions differ</span>
            </Tooltip>
          ) : null}
        </div>
      </td>
      {showHelmColumns && (
        <>
          <td className={clsx(HELM_CELL, 'w-16 phone:hidden')}>
            <CertaintyGlyph certainty="unknown" title={unread} />
          </td>
          <td className={clsx(HELM_CELL, 'w-24 phone:hidden')}>
            <CertaintyGlyph certainty="unknown" title={unread} />
          </td>
        </>
      )}
    </tr>
  )
})

function ControllerBadge({ release }: { release: { controller?: HelmReleaseController; managedByFlux?: boolean; managedByFluxHelmRelease?: string; managedByK3s?: boolean } }) {
  const controller = releaseControllerOf(release)
  if (controller) return <ReleaseControllerBadge controller={controller} />
  if (release.managedByFlux) return <HiddenFluxBadge />
  return release.managedByK3s ? <HiddenK3sBadge /> : null
}

// Flux owns the release but the caller can't read its HelmRelease's namespace.
function HiddenFluxBadge() {
  return (
    <Tooltip content="The owning Flux HelmRelease's namespace isn't available in this view, or Radar couldn't check your access. Manage this release through Flux; direct Helm changes may be reconciled back.">
      <span className="badge-sm shrink-0 border border-theme-border bg-theme-elevated text-theme-text-secondary">
        <GitBranch className="w-3 h-3" />
        Flux
      </span>
    </Tooltip>
  )
}

const ReleaseRow = forwardRef<HTMLTableRowElement, ReleaseRowProps>(
  function ReleaseRow({ release, managers, upgradeInfo, isSelected, isHighlighted, onClick, onMouseEnter }, ref) {
  const listOperation = getListOperation(release)

  return (
    <tr
      ref={ref}
      onClick={onClick}
      onMouseEnter={onMouseEnter}
      className={clsx(
        'cursor-pointer transition-colors',
        isSelected
          ? 'selection-strong hover:bg-skyhook-500/30'
          : isHighlighted
            ? 'selection selection-ring'
            : 'hover:bg-theme-surface/50'
      )}
    >
      <td className={clsx(HELM_CELL, 'phone:px-3')}>
        <div className="flex min-w-0 items-center gap-2 phone:flex-wrap phone:gap-y-1">
          <Package className="w-4 h-4 text-theme-text-tertiary shrink-0" />
          <span className="min-w-0 truncate text-sm font-medium text-theme-text-primary phone:max-w-[calc(100%-1.5rem)] phone:shrink-0">{release.name}</span>
          <ReleaseHealthBadge release={release} />
          <NotCheckedBadge count={release.statusUnreadCount} />
          {listOperation && <HelmOperationChip operation={listOperation} />}
          {managers ? <RemoteManagerLinks managers={managers} variant="badge" openRelease={onClick} /> : <ControllerBadge release={release} />}
          {upgradeInfo?.updateAvailable && !managedByOtherController(release) && (
            <Tooltip content={managers?.some(reconciles) ? remoteUpgradeHint(managers, upgradeInfo.latestVersion) : `Upgrade available: ${release.chartVersion} → ${upgradeInfo.latestVersion}`}>
              <span className={clsx('badge-sm shrink-0', SEVERITY_BADGE.warning)}>
                <ArrowUpCircle className="w-3 h-3" />
              </span>
            </Tooltip>
          )}
        </div>
        <span className="hidden truncate pl-6 text-xs text-theme-text-tertiary phone:block">{release.namespace}</span>
      </td>
      <td className={clsx(HELM_CELL, 'w-[18%] phone:hidden')}>
        <Tooltip content={release.namespace}>
          <span className="block truncate text-sm text-theme-text-secondary">{release.namespace}</span>
        </Tooltip>
      </td>
      <td className={clsx(HELM_CELL, 'w-[22%] phone:hidden')}>
        <Tooltip content={`${release.chart}-${release.chartVersion}`}>
          <span className="text-sm text-theme-text-secondary truncate block">
            {release.chart}-{release.chartVersion}
          </span>
        </Tooltip>
      </td>
      <td className={clsx(HELM_CELL, 'w-24 hidden xl:table-cell')}>
        {release.appVersion ? (
          <span className="text-sm text-theme-text-secondary">{release.appVersion}</span>
        ) : (
          <Tooltip content="This chart did not declare an appVersion in Chart.yaml.">
            <span className="text-sm text-theme-text-disabled cursor-help">—</span>
          </Tooltip>
        )}
      </td>
      <td className={clsx(HELM_CELL, 'w-40 phone:w-[6.5rem] phone:px-3')}>
        {isHelmReleaseActionable(release.status) ? (
          <Tooltip content="Click row to view rollback / history / logs and recover">
            <span
              className={clsx('badge inline-flex items-center gap-1 phone:whitespace-normal', getStatusColor(release.status))}
            >
              {release.status}
              <ChevronRight className="w-3 h-3 opacity-70" />
            </span>
          </Tooltip>
        ) : (
          <span
            className={clsx(
              'badge phone:whitespace-normal',
              getStatusColor(release.status)
            )}
          >
            {release.status}
          </span>
        )}
      </td>
      <td className={clsx(HELM_CELL, 'w-16 phone:hidden')}>
        <span className="text-sm text-theme-text-secondary">{release.revision}</span>
      </td>
      <td className={clsx(HELM_CELL, 'w-24 phone:hidden')}>
        <Tooltip content={release.updated}>
          <span className="text-sm text-theme-text-secondary">
            {formatAge(release.updated)}
          </span>
        </Tooltip>
      </td>
    </tr>
  )
})
