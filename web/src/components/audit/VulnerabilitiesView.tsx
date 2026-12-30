import { useId, useRef, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { WithTooltip } from '../ui/Tooltip'
import { useSearchParams } from 'react-router-dom'
import { clsx } from 'clsx'
import { AlertTriangle, ArrowDownWideNarrow, CircleDashed, FileSpreadsheet, ExternalLink, Info, Search, ShieldAlert, ShieldCheck, X } from 'lucide-react'
import {
  Collapse,
  CollapseChevron,
  EmptyState,
  FreshnessControl,
  getRadarUpgradeRequirement,
  PageHeader,
  PaneLoader,
  RadarUpgradeAction,
  RadarUpgradeNote,
  radarUpgradeDetail,
  radarUpgradeHeadline,
  useDebouncedValue,
  useDisclosure,
  VULN_SEVERITY_BAR,
  DistributionBar,
  FilterPill,
  Input,
  RowActionMenu,
  type RowActionItem,
} from '@skyhook-io/k8s-ui'
import { SEVERITY_TEXT } from '@skyhook-io/k8s-ui/utils/badge-colors'
import { formatRelativeAgeTime } from '@skyhook-io/k8s-ui/utils/format'
import { triggerDownload } from '@skyhook-io/k8s-ui/utils/download'
import { ApiError, useCapabilities, useRadarFeature } from '../../api/client'
import { useAPIResources } from '../../api/apiResources'
import { useRadarUpgradeHost } from '../../context/RadarUpgradeHost'
import {
  fetchVulnerabilitiesCSV,
  hasVulnerabilityReports,
  vulnerabilitiesCSVFilename,
  JAVA4SHELL_CVE,
  useVulnerabilities,
  isKindUnknown,
  parseWorkloadParam,
  workloadParam,
  type VulnerabilitiesParams,
  type VulnerabilityExportView,
  type VulnerabilitiesResponse,
  type VulnerabilityCVE,
  type VulnerabilityFix,
  type VulnerabilityGap,
  type VulnerabilityRiskFactor,
  type VulnerabilityIntel,
  type VulnerabilitySeverity,
  type VulnerabilityView,
  type VulnerabilityWorkload,
  type VulnerabilityWorkloadRef,
  type VulnerableImage,
  ownerLookup,
} from '../../api/vulnerabilities'
import type { SelectedResource } from '../../types'
import { SeeTrafficLink } from '../vulnerabilities/traffic'
import { OwnerCell, OwnerProvider, ownerInfo, ownerTip, uncheckedReadsText, useOwners } from '../vulnerabilities/owner'
import { EndOfLifeNote, OptionalHead, OsLabel, availableColumns, columnsFor, daysSince, isoDate, optionalColumn, useOptionalColumns } from '../vulnerabilities/columns'
import { useConnection } from '../../context/ConnectionContext'
import { useDesktopDownload } from '../../hooks/useDesktopDownload'
import { ChecksViewTabs } from './ChecksViewTabs'
import { Java4ShellPanel } from './Java4ShellPanel'
import {
  SeverityText,
  SeverityBar,
  SeverityCounts,
  totalFindings,
  FindingTotal,
  installedLabel,
  ImageName,
  FixVersion,
  ecosystemLabel,
  findingsCertainty,
  readsComplete,
  workloadsByReplicaSet,
  ClearedCount,
  OTHER_BUILD_TIP,
  imageParts,
  gapSentence,
  ExposedMark,
  exposureLookup,
  routesFor,
  routeText,
  routesTip,
  exposureUnknownIn,
  exposureGapSentence,
  uncheckedRoutesSentence,
  EXPOSURE,
  KEV,
  InRowSummary,
  KevBadge,
  KevCount,
  EpssValue,
  feedReady,
  feedNote,
  feedStatusText,
  intelNotes,
  type ExposureLookup,
  RiskContext,
  RISK_ORDER,
  SERIOUS_RISKS,
  RowRiskBadge,
  WorkloadRiskBadge,
  useTipTarget,
  WorkloadsCell,
  riskLookup,
} from '../vulnerabilities/parts'
import { MoreFilters, SEVERITY_FILTERS, SeverityFilter } from '../vulnerabilities/filters'

interface VulnerabilitiesViewProps {
  namespaces: string[]
  onNavigateToResource: (resource: SelectedResource) => void
}

const VIEWS: { key: VulnerabilityView; label: string }[] = [
  { key: 'fix', label: 'By fix' },
  { key: 'image', label: 'By image' },
  { key: 'cve', label: 'By CVE' },
  { key: 'workload', label: 'By workload' },
]

const CHIP = 'min-h-8 rounded-full border px-3 text-xs font-medium transition-colors'
const CHIP_ON = 'selection-strong border-accent text-theme-text-primary'
const TRIVY_INSTALL_URL = 'https://aquasecurity.github.io/trivy-operator/latest/getting-started/installation/'

// Each table's columns, shared by its header, rows and expanded sub-rows so
// detail lines up under the column it belongs to. Short values get fixed
// tracks; the text columns take the rest.
// The image and CVE tables have optional columns (vulnerabilities/columns),
// so their tracks are built per render rather than fixed classes. EPSS
// also needs an answer that carries the feeds, whatever the setting.
const gridOf = (tracks: (string | false | undefined)[]): React.CSSProperties => ({ gridTemplateColumns: tracks.filter(Boolean).join(' ') })
const trackOf = (view: VulnerabilityView, name: string, on: boolean | undefined) => on && optionalColumn(view, name)?.track
// Workloads is one line, "6 · 4 exposed" and the risk badge, so it gets a
// text track rather than a narrow number column.
const imageGrid = (c: Record<string, boolean>) => gridOf(['minmax(220px,1.6fr)', trackOf('image', 'os', c.os), 'minmax(180px,1.2fr)', '88px', 'minmax(0,1.6fr)', trackOf('image', 'scanner', c.scanner), '72px'])
const cveGrid = (c: Record<string, boolean>) => gridOf(['minmax(260px,1.6fr)', '72px', '48px', trackOf('cve', 'epss', c.epss), trackOf('cve', 'published', c.published), trackOf('cve', 'age', c.age), 'minmax(180px,1.4fr)', '56px', '64px', 'minmax(200px,1.2fr)'])
const FIX_COLS = 'grid-cols-[minmax(200px,1.2fr)_minmax(220px,1.5fr)_minmax(120px,0.8fr)_64px_minmax(220px,1.4fr)]'
// The route column shows only when the answer reports exposure.
const workloadGrid = (route: boolean, c: Record<string, boolean>) => gridOf(['minmax(200px,1.4fr)', trackOf('workload', 'owner', c.owner), 'minmax(180px,1.2fr)', route && 'minmax(180px,1.2fr)', route ? 'minmax(0,2fr)' : 'minmax(0,2.4fr)'])
const HEAD = 'grid gap-4 border-b border-theme-border py-2 pl-10 pr-3 text-[11px] font-semibold uppercase tracking-wider text-theme-text-tertiary'
const FOLD_ROW = 'grid grid-cols-[minmax(220px,1.6fr)_minmax(0,4fr)] items-baseline gap-4 py-1.5 pl-10 pr-3 text-xs'
const SUB = 'grid items-baseline gap-4 py-1.5 pl-10 pr-3 text-xs'

const toResource = (w: VulnerabilityWorkloadRef): SelectedResource => ({ kind: w.kind, group: w.group, namespace: w.namespace, name: w.name })

// The Checks › Vulnerabilities tab: scanner findings for the images that run
// now, from /api/vulnerabilities. Filters live in the URL so a filtered view
// is a shareable link; they run server-side, and the summary tiles always
// describe the unfiltered scope.
export function VulnerabilitiesView({ namespaces, onNavigateToResource }: VulnerabilitiesViewProps) {
  const [params, setParams] = useSearchParams()
  const view = (VIEWS.find((v) => v.key === params.get('by'))?.key ?? 'fix') as VulnerabilityView
  const severities = (params.get('severity') ?? '').split(',').filter((s): s is VulnerabilitySeverity => SEVERITY_FILTERS.some((x) => x.key === s))
  const fixableOnly = params.get('fixable') === '1'
  const exposedOnly = params.get('exposed') === '1'
  const eolOnly = params.get('eol') === '1'
  const risks = (params.get('risk') ?? '').split(',').filter((r): r is VulnerabilityRiskFactor => RISK_ORDER.includes(r as VulnerabilityRiskFactor))
  const optional = useOptionalColumns()
  const queryDraft = params.get('q') ?? ''
  const workload = parseWorkloadParam(params.get('workload'))
  const query = useDebouncedValue(queryDraft.trim(), 300)
  const { connection } = useConnection()
  const { data: capabilities } = useCapabilities()
  const { data: resources } = useAPIResources()
  const java4ShellSupported = capabilities?.features?.runtimeAdvisoryChecks === true
  // kev=1 goes only to a Radar that filters by it: an older one would answer
  // every row under a shared link's Known exploited filter.
  const { support: intelSupport, upgrade: intelUpgrade } = useRadarFeature('vulnerabilityIntel')
  const kevRequested = params.get('kev') === '1'
  // When Radar refused kev=1 for want of the catalog: the page then reads
  // without it, keeps it in the URL and says it isn't applied. retriedAt is
  // the ready answer that applied it again, so the cached refusal from
  // before it doesn't count twice.
  const [kevRefusal, setKevRefusal] = useState<{ at: number | null; retriedAt: number }>({ at: null, retriedAt: -Infinity })
  const kevRefusedAt = kevRefusal.at
  const kevOnly = kevRequested && intelSupport === 'supported' && kevRefusedAt === null
  // In Radar Cloud (the host that owns upgrades, or a Radar in Cloud mode),
  // a cluster whose Radar predates KEV gets a quiet line where the Known
  // exploited chip would be.
  const { onRequestRadarUpgrade } = useRadarUpgradeHost()
  const inRadarCloud = !!onRequestRadarUpgrade || capabilities?.deployment?.mode === 'cloud'
  const intelUpgradeNote = inRadarCloud && capabilities?.features?.vulnerabilities === true ? intelUpgrade : null
  const reportsAbsent = java4ShellSupported && resources !== undefined && !hasVulnerabilityReports(resources)

  // Typing and chip toggles replace the entry; a new view or a drill-down
  // pushes one, so Back returns to the list it came from.
  const update = (mutate: (p: URLSearchParams) => void, push = false) => {
    const next = new URLSearchParams(params)
    mutate(next)
    setParams(next, { replace: !push })
  }
  const tableParams: VulnerabilitiesParams = { view, namespaces, severities, fixableOnly, exposed: exposedOnly, osEndOfLife: eolOnly, risk: risks, kev: kevOnly, query, workload }
  const { data, isLoading, isFetching, isPlaceholderData, error, dataUpdatedAt, errorUpdatedAt, refetch } = useVulnerabilities(tableParams, !reportsAbsent)
  const hasReports = !reportsAbsent && (hasVulnerabilityReports(resources) || !!data)
  // A shared link's Known exploited filter on a Radar without the catalog
  // (no Radar Cloud, or Radar Cloud's copy isn't available) is refused with
  // 503 kev_unavailable: the page then shows every row and says the filter
  // isn't applied, and refuses the CSV, which would list every row too.
  // While the catalog is on its way the answer is kev_loading, which is
  // retried (readSettles) with the filter kept. An answer read after the
  // refusal whose catalog is ready applies the filter again; answers from
  // before don't, or the two would take turns. Set during render, as
  // React's derived state is, so the refused request isn't sent twice.
  const kevRefusedNow = error instanceof ApiError && error.data?.error_code === 'kev_unavailable'
  const refusalAt = errorUpdatedAt ?? 0
  if (kevRefusedNow && kevRefusedAt === null && refusalAt > kevRefusal.retriedAt) setKevRefusal({ at: refusalAt, retriedAt: kevRefusal.retriedAt })
  if (kevRefusedAt !== null && feedReady(data?.intel?.kev) && dataUpdatedAt > kevRefusedAt) setKevRefusal({ at: null, retriedAt: dataUpdatedAt })
  const kevNotApplied = kevRequested && (intelSupport === 'unsupported' || kevRefusedAt !== null)
  const trivySearch = new URLSearchParams({ by: 'cve', q: JAVA4SHELL_CVE })
  for (const key of ['namespace', 'namespaces']) {
    const value = params.get(key)
    if (value) trivySearch.set(key, value)
  }
  const advisory = java4ShellSupported && (
    <Java4ShellPanel
      namespaces={namespaces}
      context={connection.context}
      connected={connection.state === 'connected'}
      trivySearch={hasReports ? trivySearch.toString() : undefined}
      onNavigateToResource={onNavigateToResource}
    />
  )

  const setSeverities = (next: VulnerabilitySeverity[]) => update((p) => (next.length > 0 ? p.set('severity', next.join(',')) : p.delete('severity')))

  const header = <PageHeader page="vulnerabilities" icon={ShieldAlert} title="Vulnerabilities" />
  if (isLoading && !reportsAbsent) {
    return (
      <div className="flex-1 flex flex-col min-h-0 p-4 gap-4 overflow-auto">
        <ChecksViewTabs />
        {header}
        {advisory}
        <PaneLoader label="Reading vulnerability reports…" className="flex-1" />
      </div>
    )
  }
  if (!data || reportsAbsent) {
    // No report kind: nothing failed, the cluster has no scanner yet.
    const noScanner = reportsAbsent || isKindUnknown(error)
    return (
      <div className="flex-1 flex flex-col min-h-0 p-4 gap-4 overflow-auto">
        <ChecksViewTabs />
        {/* Only here does the line under the title say what the page is for. */}
        {noScanner ? <PageHeader page="vulnerabilities" icon={ShieldAlert} title="Vulnerabilities" description={PAGE_DESCRIPTION} /> : header}
        {advisory}
        {noScanner ? <NoScannerState /> : (
          <div className="flex flex-1 items-center justify-center"><VulnerabilitiesError error={error} /></div>
        )}
      </div>
    )
  }

  // By fix lists only fixable findings, and hides the chip that says so.
  // An older Radar ignores exposed=1 and reports no exposure, and ignores
  // eol=1 and sends no end-of-life count.
  const exposure = data.exposure
  const eolCount = data.summary.imagesOsEndOfLife
  // Offered when there is something to filter to, and always while a link sets it.
  const eolFilter = eolCount !== undefined && (eolOnly || eolCount > 0)
  // An older Radar ignores risk= and sends no podRisk.
  const podRisk = data.podRisk
  const riskCounts = podRisk?.counts
  // Serious risk is on exactly when the URL selects the serious factors and
  // nothing else.
  const seriousOnly = new Set(risks).size === SERIOUS_RISKS.length && SERIOUS_RISKS.every((f) => risks.includes(f))
  // Filters are hidden, never empty-looking, when no workload in scope has
  // what they filter to; a link that sets one still shows it.
  const seriousChip = !!riskCounts && (seriousOnly || SERIOUS_RISKS.some((f) => (riskCounts[f] ?? 0) > 0))
  const riskFilter = !!riskCounts && (risks.length > 0 || Object.values(riskCounts).some((n) => n > 0))
  // An older Radar carries no intel and ignores kev=1.
  const intel = data.intel
  const kevReady = feedReady(intel?.kev)
  // Before any image is scanned there is nothing to count, and "0" would
  // read as none; a link that sets the filter still shows it.
  const kevChip = !!intel && (data.summary.imagesScanned > 0 || kevRequested)
  const kevNotAppliedWhy = kevNotApplied ? kevNotAppliedReason(intel) : undefined
  const filtered = severities.length > 0 || (fixableOnly && view !== 'fix') || (exposedOnly && !!exposure) || (eolOnly && eolCount !== undefined) || (risks.length > 0 && !!podRisk) || (kevOnly && !!intel) || query !== '' || !!workload
  // Narrowed only to a workload whose images are all clean or unscanned:
  // the folds below list them, so "nothing matches" would mislead.
  const workloadFolds = !!workload && (view === 'image' || view === 'workload') && severities.length === 0 && !fixableOnly && !(exposedOnly && !!exposure) && !(eolOnly && eolCount !== undefined) && query === '' &&
    ((data.unscanned ?? []).length > 0 || (data.clean ?? []).length > 0 || (data.cleanWorkloads ?? []).length > 0)
  const rows = view === 'cve' ? data.cves ?? [] : view === 'workload' ? data.workloads ?? [] : view === 'fix' ? data.fixes ?? [] : data.images ?? []
  // The clean fold lists the scanned images (or workloads) the filters keep
  // that have no reported CVEs: they match too. A filter on findings hides
  // the fold, since a clean image has none to match.
  const cleanShown = !severities.length && !fixableOnly && !(kevOnly && data.intel)
  const cleanMatches = cleanShown ? cleanCount(data, view) : 0

  // With nothing scanned or readable there are no counts to show or filter.
  const known = findingsCertainty(data) !== 'unknown'
  // A new view or filter starts again from the first page of rows.
  // Every filter lives in the URL; the view and the namespace scope aren't filters.
  const clearFilters = () => update((p) => { for (const key of FILTER_KEYS) p.delete(key) }, true)
  const pageKey = JSON.stringify([view, namespaces, severities, fixableOnly, exposedOnly, eolOnly, risks, kevOnly, query, workload])
  const ownerMenu = ownerMenuNote(data)
  // A column of blanks would look broken, so with none found the menu item
  // says so instead. A column of "Not checked" says something, so it stays.
  const ownerNone = ownerMenu === NO_OWNER
  const fixFilter = known && view !== 'fix'
  return (
    <div aria-busy={isFetching} className="flex-1 flex flex-col min-h-0 p-4 gap-4 overflow-auto">
      <ChecksViewTabs />
      <PageHeader
        page="vulnerabilities"
        icon={ShieldAlert}
        title="Vulnerabilities"
        actions={
          <div className="flex items-center gap-2">
            <FreshnessControl mode="auto" dataUpdatedAt={dataUpdatedAt} isFetching={isFetching} onRefresh={() => refetch()} connectionState={connection.state} />
            <PageMenu
              params={tableParams}
              downloadBlocked={kevRequested && !kevOnly ? KEV.downloadBlocked : undefined}
              cluster={connection.clusterName || connection.context}
              columns={data.view === view ? availableColumns(view, data).map((c) => ({ key: c.key, label: c.label, shown: optional.shown.has(c.key), ...(c.key === 'workload.owner' ? ownerMenu : {}) })) : []}
              onToggleColumn={optional.toggle}
            />
          </div>
        }
      />
      {advisory}

      {/* Triage header, as on Best practices: the headline, the severity
          distribution, and one line of filters with the view switcher. */}
      <div className={clsx('flex flex-col gap-3.5 rounded-2xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm transition-opacity', isPlaceholderData && 'opacity-60')}>
        <div className="flex flex-wrap items-end justify-between gap-3">
          <SummaryHeadline data={data} />
          <div className="relative">
            <Search className="absolute left-3 top-1/2 h-4 w-4 -translate-y-1/2 text-theme-text-tertiary" aria-hidden />
            <Input
              type="search"
              aria-label="Search"
              value={queryDraft}
              onChange={(e) => update((p) => (e.target.value ? p.set('q', e.target.value) : p.delete('q')))}
              placeholder="Image, CVE, package or workload"
              className="w-72 rounded-lg border border-theme-border-light bg-theme-field py-1.5 pl-9 pr-3 text-sm text-theme-text-primary placeholder-theme-text-disabled focus:outline-none focus:ring-2 focus:ring-[var(--color-radar-accent,var(--accent))]"
            />
          </div>
        </div>

        {known && <DistributionBar
          ariaLabel={`Findings by severity: ${SEVERITY_FILTERS.map((s) => `${data.summary.counts[s.key]} ${s.label}`).join(', ')}`}
          segments={SEVERITY_FILTERS.map((s) => ({ key: s.key, count: data.summary.counts[s.key], fillClass: VULN_SEVERITY_BAR[s.key.toUpperCase()] }))}
        />}

        <div className="flex flex-wrap items-center gap-1.5">
          {known && <SeverityFilter counts={data.summary.counts} selected={severities} onChange={setSeverities} />}
          {known && (exposure || seriousChip || kevChip || fixFilter || eolFilter || riskFilter) && <span aria-hidden className="mx-1.5 h-5 w-px bg-theme-border" />}
          {kevChip && intel && (
            <KnownExploitedChip
              intel={intel}
              active={kevOnly}
              count={kevReady && data.summary.imagesScanned > 0 ? data.summary.kevCves : undefined}
              onClick={() => update((p) => (kevOnly ? p.delete('kev') : p.set('kev', '1')))}
            />
          )}
          {exposure && (
            <FilterPill
              label={EXPOSURE.chip}
              icon={EXPOSURE.icon}
              tooltip={EXPOSURE.chipTip}
              active={exposedOnly}
              onClick={() => update((p) => (exposedOnly ? p.delete('exposed') : p.set('exposed', '1')))}
            />
          )}
          {seriousChip && (
            <FilterPill
              label="Serious risk"
              tooltip="Only rows affecting a workload that is privileged, has host access or runs as root. Leaves out may run as root and privilege escalation, which mark most workloads."
              active={seriousOnly}
              onClick={() => update((p) => (seriousOnly ? p.delete('risk') : p.set('risk', SERIOUS_RISKS.join(','))))}
            />
          )}
          <MoreFilters
            fixable={fixFilter ? { on: fixableOnly, onToggle: () => update((p) => (fixableOnly ? p.delete('fixable') : p.set('fixable', '1'))) } : undefined}
            endOfLife={eolFilter ? { on: eolOnly, count: eolCount ?? 0, onToggle: () => update((p) => (eolOnly ? p.delete('eol') : p.set('eol', '1'))) } : undefined}
            risk={riskFilter && riskCounts ? {
              counts: riskCounts,
              selected: risks,
              seriousOnly,
              onChange: (next) => update((p) => (next.length > 0 ? p.set('risk', next.join(',')) : p.delete('risk'))),
            } : undefined}
            onClearAll={() => update((p) => { for (const key of ['fixable', 'eol', 'risk']) p.delete(key) })}
          />
          {workload && (
            <>
              <span aria-hidden className="mx-1.5 h-5 w-px bg-theme-border" />
              <span className={clsx(CHIP, CHIP_ON, 'inline-flex items-center gap-1.5 pr-1.5')}>
                {workload.name}
                <span className="font-normal text-theme-text-tertiary">{workload.kind} · {workload.namespace}</span>
                <button type="button" aria-label="Show every workload" onClick={() => update((p) => p.delete('workload'))} className="rounded-full p-0.5 hover:bg-theme-hover">
                  <X className="h-3 w-3" aria-hidden />
                </button>
              </span>
            </>
          )}
          <div role="group" aria-label="Group by" className="ml-auto flex shrink-0 rounded-md border border-theme-border bg-theme-elevated p-0.5">
            {VIEWS.map((v) => (
              <button
                key={v.key}
                type="button"
                aria-pressed={view === v.key}
                onClick={() => update((p) => (v.key === 'fix' ? p.delete('by') : p.set('by', v.key)), true)}
                className={clsx('min-h-7 whitespace-nowrap rounded px-3 text-xs font-medium transition-colors', view === v.key ? 'bg-theme-hover text-theme-text-primary' : 'text-theme-text-secondary hover:text-theme-text-primary')}
              >
                {v.label}
              </button>
            ))}
          </div>
        </div>
        {!intel && intelUpgradeNote && <RadarUpgradeNote requirement={intelUpgradeNote} />}
      </div>

      <div className="flex flex-col gap-1.5">
        <CoverageNotes
          data={data}
          view={view}
          matches={filtered && known && data.view === view ? {
            count: rows.length + (data.coverage.rowsOmitted ?? 0) + cleanMatches,
            // Every filter lives in the URL; the view and the namespace scope aren't filters.
            onClear: clearFilters,
          } : undefined}
        />
        {kevNotAppliedWhy && (
          <p className="text-xs text-warning-text">
            {KEV.notApplied} {kevNotAppliedWhy}{' '}
            <button type="button" onClick={() => { setKevRefusal((r) => ({ ...r, at: null })); update((p) => p.delete('kev')) }} className="text-accent-text hover:underline">Remove the filter</button>
          </p>
        )}
        {error && !kevRefusedNow && <p className="text-xs text-warning-text">Couldn't refresh: {error instanceof Error ? error.message : 'request failed'}. Showing the last answer.</p>}
      </div>

      {/* A view switched to for the first time shows the last answer's
          header while its own rows load. */}
      {data.view !== view ? (
        <PaneLoader label="Reading vulnerability reports…" className="min-h-48" />
      ) : (
        <RiskContext.Provider value={{ lookup: riskLookup(podRisk), selected: new Set(risks), onOpen: (w) => onNavigateToResource(toResource(w)) }}>
        <OwnerProvider info={ownerInfo(data)}>
        {rows.length === 0 ? (
          <EmptyState
            tone="neutral"
            icon={ShieldAlert}
            headline={emptyHeadline(view, filtered, data, workloadFolds ? workload : null, cleanMatches)}
            action={filtered && !workloadFolds ? <button type="button" onClick={clearFilters} className="btn-secondary px-3 py-1.5 text-xs font-medium">Clear filters</button> : undefined}
            body={filtered && !workloadFolds ? undefined : data.summary.imagesScanned === 0 && data.summary.imagesUnscanned > 0 ? 'Trivy Operator scans each workload shortly after it starts. If nothing appears within a few minutes, check that it is running and that its target namespaces include these. The images waiting for a report are listed below.' : undefined}
          />
        ) : view === 'fix' ? (
          <Paged key={pageKey} rows={data.fixes ?? []}>{(rows) => <FixTable fixes={rows} onOpen={(w) => onNavigateToResource(toResource(w))} onShowCVE={(id) => update((p) => { p.set('by', 'cve'); p.set('q', id) }, true)} />}</Paged>
        ) : view === 'cve' ? (
          <Paged key={pageKey} rows={data.cves ?? []}>{(rows) => <CVETable cves={rows} columns={columnsFor('cve', optional.shown, data)} intel={intel} onOpen={(w) => onNavigateToResource(toResource(w))} />}</Paged>
        ) : view === 'workload' ? (
          <Paged key={pageKey} rows={data.workloads ?? []}>{(rows) => <WorkloadTable
            workloads={rows}
            columns={{ ...columnsFor('workload', optional.shown, data), ...(ownerNone && { owner: false }) }}
            exposure={exposure}
            severities={severities}
            query={query}
            namespaces={namespaces}
            onOpen={(w) => onNavigateToResource(toResource(w))}
            onShow={(w, by) => update((p) => { p.set('by', by); p.set('workload', workloadParam(w)); p.delete('q') }, true)}
          />}</Paged>
        ) : (
          <Paged key={pageKey} rows={data.images ?? []}>{(rows) => <ImageTable
            images={rows}
            columns={columnsFor('image', optional.shown, data)}
            onOpen={(w) => onNavigateToResource(toResource(w))}
            onOpenReport={(img) => onNavigateToResource({ kind: img.report.kind, group: img.report.group, namespace: img.report.namespace ?? '', name: img.report.name })}
          />}</Paged>
        )}

        {(data.coverage.rowsOmitted ?? 0) > 0 && (
          <p className="text-xs text-theme-text-tertiary">{data.coverage.rowsOmitted} more rows not shown. Narrow with a filter or the namespace picker.</p>
        )}

        {cleanShown && (view === 'image' || view === 'workload') && (
          <CleanList data={data} view={view} onOpen={(w) => onNavigateToResource(toResource(w))} />
        )}
        <UnscannedList data={data} onOpen={(w) => onNavigateToResource(toResource(w))} />
        </OwnerProvider>
        </RiskContext.Provider>
      )}
    </div>
  )
}

const VIEW_NAMES: Partial<Record<VulnerabilityView, string>> = { fix: 'By fix', image: 'By image', cve: 'By CVE', workload: 'By workload' }

// The page's overflow menu: CSV of the view on screen with its filters, or
// of every finding (one row per CVE, image and workload, the shape a POA&M
// or a ticket import wants). Each lists every row and every value the table
// shortens. Below them, after a divider, a checkbox for each of the view's
// optional columns.
function PageMenu({ params, downloadBlocked, cluster, columns: columnChoices, onToggleColumn }: {
  params: VulnerabilitiesParams
  /** Why the downloads are off: the file would be wider than the link asks for. */
  downloadBlocked?: string
  cluster: string
  /** The view's optional columns this answer has data for. */
  columns: { key: string; label: string; shown: boolean; hint?: string; tooltip?: string }[]
  onToggleColumn: (key: string) => void
}) {
  const { support, guard } = useRadarFeature('vulnerabilitiesExport')
  const desktopDownload = useDesktopDownload()
  const download = useMutation({
    // The file is named for the view and cluster the request was for.
    mutationFn: ({ params, as }: { params: VulnerabilitiesParams; as: VulnerabilityExportView; cluster: string }) => guard(() => fetchVulnerabilitiesCSV(params, as)),
    onSuccess: (csv, { as, cluster }) => triggerDownload(csv, 'text/csv;charset=utf-8', vulnerabilitiesCSVFilename(as, cluster), desktopDownload),
    meta: { errorMessage: 'Could not download the CSV' },
  })
  const pending = download.isPending ? download.variables?.as : undefined
  const downloads: RowActionItem[] = support !== 'supported' ? [] : [
    { key: 'view', label: `Download ${VIEW_NAMES[params.view] ?? 'this view'} as CSV`, icon: FileSpreadsheet, pending: pending === params.view, disabled: !!pending || !!downloadBlocked, disabledReason: downloadBlocked, onClick: () => download.mutate({ params, as: params.view, cluster }) },
    { key: 'findings', label: 'Download all findings as CSV', icon: FileSpreadsheet, pending: pending === 'findings', disabled: !!pending || !!downloadBlocked, disabledReason: downloadBlocked, onClick: () => download.mutate({ params, as: 'findings', cluster }) },
  ]
  const columns: RowActionItem[] = columnChoices.map((c) => ({
    key: c.key, label: `Show ${c.label}`, hint: c.hint, tooltip: c.tooltip, checked: c.shown, onClick: () => onToggleColumn(c.key),
  }))
  // Each group after the first opens with a divider.
  const items = [downloads, columns].filter((g) => g.length > 0)
    .flatMap((g, i) => g.map((item, j) => ({ ...item, divider: i > 0 && j === 0 })))
  return <RowActionMenu compact={false} ariaLabel="More actions" items={items} />
}

function emptyHeadline(view: VulnerabilityView, filtered: boolean, data: VulnerabilitiesResponse, workload: { name: string } | null, cleanMatches: number): string {
  // Narrowed to one workload, the folds below say what it runs.
  if (workload && (data.unscanned ?? []).length > 0) {
    const scanned = (data.clean ?? []).length > 0 || (data.cleanWorkloads ?? []).length > 0
    return scanned ? `No reported CVEs for ${workload.name}, and not every image it runs is scanned yet` : `No report yet for the images ${workload.name} runs`
  }
  if (workload && ((data.clean ?? []).length > 0 || (data.cleanWorkloads ?? []).length > 0)) return `No CVEs reported for ${workload.name}`
  if (filtered && cleanMatches > 0) {
    return view === 'image'
      ? `None of the ${cleanMatches} matching ${cleanMatches === 1 ? 'image has' : 'images have'} a reported CVE`
      : `None of the ${cleanMatches} matching ${cleanMatches === 1 ? 'workload runs' : 'workloads run'} an image with a reported CVE`
  }
  if (filtered) return 'Nothing matches these filters'
  const s = data.summary
  if (!readsComplete(data.coverage) && totalFindings(s.counts) === 0 && s.imagesClean === 0) return 'No findings could be read in this scope'
  if (s.imagesScanned === 0) return s.imagesUnscanned > 0 ? "Trivy hasn't scanned the images in this scope yet" : 'No workloads run in this scope'
  if (view === 'fix' && totalFindings(s.counts) > 0) return `None of the ${totalFindings(s.counts)} reported findings has a fixed release yet`
  return `No CVEs reported for the ${s.imagesScanned} scanned ${s.imagesScanned === 1 ? 'image' : 'images'} that run`
}

const OWNER_LOOKS_FOR = 'It looks for a Sveltos profile, a Helm release, an Argo CD or Flux app, or a team label on the workload or its namespace.'

const NO_OWNER = {
  hint: 'none found',
  tooltip: `Radar found no owner for these workloads. ${OWNER_LOOKS_FOR}`,
}

/**
 * The Owner menu item's note when none of the table's workloads has an
 * owner: "none found" only when Radar could look everywhere with the
 * viewer's access. Owners of workloads only in the folds don't count; they
 * show on hover there.
 */
function ownerMenuNote(data: VulnerabilitiesResponse): { hint: string; tooltip: string } | undefined {
  const ownership = data.ownership
  if (!ownership || ownership.unavailable) return undefined
  const find = ownerLookup(data.owners)
  const owners = (data.workloads ?? []).map((w) => find(w))
  if (owners.some((o) => o?.manager || o?.team)) return undefined
  if (owners.some((o) => o?.managerUnchecked) || ownership.unchecked?.length) {
    return {
      hint: 'not checked with your access',
      tooltip: `Radar couldn't check every place that names an owner for these workloads. ${uncheckedReadsText(ownership.unchecked) ?? "With your access, Radar couldn't read some of these workloads or the apps their labels name."} ${OWNER_LOOKS_FOR}`,
    }
  }
  return owners.some((o) => o?.managerUnknown) ? undefined : NO_OWNER
}

const PAGE_DESCRIPTION = "Known CVEs in the images that run now, from Trivy Operator's reports."

// A cluster without Trivy Operator: what the page is for, and the one step
// that fills it. The Java4Shell check above it works without Trivy.
function NoScannerState() {
  return (
    <section aria-label="Trivy Operator not installed" className="flex flex-col gap-4 rounded-2xl border border-theme-border bg-theme-surface p-6 shadow-theme-sm">
      <div className="flex items-start gap-3">
        <ShieldAlert className="mt-0.5 h-5 w-5 shrink-0 text-theme-text-tertiary" aria-hidden />
        <div className="flex flex-col gap-1">
          <h2 className="text-base font-semibold text-theme-text-primary">Trivy Operator isn't installed in this cluster</h2>
          <p className="max-w-2xl text-sm text-theme-text-secondary">
            Radar reads the vulnerability reports Trivy Operator writes for each running image. With it installed, this page shows:
          </p>
        </div>
      </div>
      <ul className="grid max-w-3xl list-disc gap-x-8 gap-y-1.5 pl-12 text-sm text-theme-text-secondary sm:grid-cols-2">
        <li>The package upgrades that clear the most Critical and High CVEs</li>
        <li>Every image, CVE and workload, worst first</li>
        <li>Which affected workloads have a route from outside the cluster</li>
        <li>CSV downloads for a compliance tracker or a ticket import</li>
      </ul>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2 pl-8">
        <a href={TRIVY_INSTALL_URL} target="_blank" rel="noreferrer" className="btn-brand inline-flex items-center gap-1.5 px-3 py-1.5 text-sm font-medium">
          Install Trivy Operator <ExternalLink className="h-3.5 w-3.5" aria-hidden />
        </a>
        <span className="text-xs text-theme-text-tertiary">Findings appear here once Trivy has scanned your workloads.</span>
      </div>
    </section>
  )
}

function VulnerabilitiesError({ error }: { error: unknown }) {
  const upgrade = getRadarUpgradeRequirement(error)
  if (upgrade) {
    return <EmptyState tone="neutral" icon={ShieldAlert} headline={radarUpgradeHeadline('Vulnerability views')} body={radarUpgradeDetail(upgrade)} action={<RadarUpgradeAction requirement={upgrade} />} />
  }
  return (
    <EmptyState
      tone="neutral"
      icon={AlertTriangle}
      headline="Couldn't read vulnerability reports"
      body={error instanceof ApiError ? error.message : 'Failed to read vulnerability reports.'}
    />
  )
}

// The headline: images with Critical CVEs, then the other totals in a line.
// Every total is a lower bound while anything is unscanned or unread.
function SummaryHeadline({ data }: { data: VulnerabilitiesResponse }) {
  const s = data.summary
  const certainty = findingsCertainty(data)
  if (certainty === 'unknown') {
    // Unknown because reports couldn't be read is not the same as unscanned;
    // the coverage notes below say what couldn't be read.
    const unread = data.coverage.gaps.length > 0
    return <span className="text-sm text-theme-text-secondary">{unread ? 'Findings unknown' : 'No running image is scanned yet'}{!unread && s.imagesUnscanned > 0 ? ` · ${s.imagesUnscanned} not scanned` : ''}</span>
  }
  const bound = certainty === 'lower_bound' ? '≥ ' : ''
  return (
    <div className="flex min-w-0 flex-col gap-0.5">
      <div className="flex flex-wrap items-baseline gap-x-2">
        <FindingTotal value={s.imagesWithCritical} certainty={certainty} className="text-2xl font-semibold text-theme-text-primary" />
        <span className="text-sm text-theme-text-secondary">
          {s.imagesWithCritical === 1 ? 'image' : 'images'} with Critical CVEs
          <span className="text-theme-text-tertiary">{` · of ${s.imagesScanned} scanned${s.imagesUnscanned > 0 ? `, ${s.imagesUnscanned} not scanned yet` : ''}`}</span>
        </span>
      </div>
      <span className="text-xs text-theme-text-tertiary">
        {`${bound}${s.fixableCriticalHighCves} Critical and High CVEs with a fix · ${bound}${s.workloadsWithCriticalOrHigh} of ${s.workloads} workloads with Critical or High`}
        {workloadsByReplicaSet(data.coverage) && ' (a Deployment may count once per ReplicaSet)'}
      </span>
    </div>
  )
}

// How each view orders its rows, for the sort hint's tooltip.
function sortRule(view: VulnerabilityView, kev: boolean): string {
  const tiebreak = view === 'workload' ? '' : ' Then the most exposed workloads, then the most workloads.'
  const first = kev ? `rows with a known exploited CVE (CISA KEV) come first, then exposed rows, then` : 'exposed rows come first, then'
  return `Most severe first. Within each severity, ${first} those whose exposure is unknown.${tiebreak}`
}

// The page's own filter keys: Clear filters removes these and leaves the
// view, the namespace scope and app state such as an open drawer.
const FILTER_KEYS = ['severity', 'fixable', 'exposed', 'eol', 'risk', 'kev', 'q', 'workload']

const ROW_NOUNS: Partial<Record<VulnerabilityView, [string, string]>> = {
  fix: ['fix', 'fixes'], image: ['image', 'images'], cve: ['CVE', 'CVEs'], workload: ['workload', 'workloads'],
}

function CoverageNotes({ data, view, matches }: {
  data: VulnerabilitiesResponse
  view: VulnerabilityView
  /** Set while filters narrow the table: how many rows match, and how to clear them. */
  matches?: { count: number; onClear: () => void }
}) {
  const [one, many] = ROW_NOUNS[view] ?? ['row', 'rows']
  const gaps = gapSentence(data.coverage.gaps)
  const exposureNotes = [exposureGapSentence(data.exposure?.gaps), uncheckedRoutesSentence(data.exposure?.unchecked)].filter(Boolean).join(' ')
  const unscannedExposed = (data.unscanned ?? []).reduce((n, u) => n + (u.exposedTotal ?? 0), 0)
  const scan = data.summary.newestScan
    ? data.summary.oldestScan && data.summary.oldestScan !== data.summary.newestScan
      ? `Scans from ${formatRelativeAgeTime(data.summary.oldestScan)} to ${formatRelativeAgeTime(data.summary.newestScan)}`
      : `Scanned ${formatRelativeAgeTime(data.summary.newestScan)}`
    : null
  return (
    <div className="flex flex-col gap-1.5 text-xs">
      <p className="flex flex-wrap items-center gap-x-1.5 gap-y-1 text-theme-text-tertiary">
        {scan}
        {matches && (
          <>
            <span aria-hidden>·</span>
            <span className="text-theme-text-secondary">{matches.count.toLocaleString('en-US')} {matches.count === 1 ? `${one} matches` : `${many} match`}</span>
            <button type="button" onClick={matches.onClear} className="text-accent-text hover:underline">Clear filters</button>
          </>
        )}
        {/* For someone comparing these numbers with Trivy's own: why they can differ.
            With nothing scanned there are no numbers or order to explain. */}
        {data.summary.imagesScanned > 0 && <WithTooltip tip={[
          "Reports list what was known when each image was scanned, after Trivy's own filters.",
          'A CVE counts once per package version in an image, and findings Trivy left unrated are rated from their CVSS score, so totals can differ from the summaries in Trivy\'s reports.',
          data.coverage.inactiveReports > 0 ? `${data.coverage.inactiveReports} ${data.coverage.inactiveReports === 1 ? 'report is' : 'reports are'} about older revisions or builds that don't run now, and ${data.coverage.inactiveReports === 1 ? "isn't" : "aren't"} counted.` : '',
        ].filter(Boolean).join(' ')}>
          <Info className="h-3.5 w-3.5" aria-label="How these numbers relate to Trivy's" />
        </WithTooltip>}
        {data.exposure && data.summary.imagesScanned > 0 && (
          <WithTooltip tip={sortRule(view, feedReady(data.intel?.kev))}>
            <span className="inline-flex items-center gap-1 rounded px-1 hover:text-theme-text-secondary" tabIndex={0} aria-label={`Sort: ${sortRule(view, feedReady(data.intel?.kev))}`}>
              <ArrowDownWideNarrow className="h-3.5 w-3.5" aria-hidden />
              {feedReady(data.intel?.kev) ? 'Severity, known exploited, exposure' : 'Severity, then exposure'}
            </span>
          </WithTooltip>
        )}
        {exposureNotes && (
          <WithTooltip tip={exposureNotes}>
            <span className="inline-flex items-center gap-1 text-warning-text" tabIndex={0} aria-label={exposureNotes}>
              <AlertTriangle className="h-3.5 w-3.5" aria-hidden />
              Exposure partly unknown
            </span>
          </WithTooltip>
        )}
        {intelNotes(data.intel).map((n) => (
          <WithTooltip key={n.label} tip={n.tip}>
            <span className={clsx('inline-flex items-center gap-1', n.warn ? 'text-warning-text' : 'text-theme-text-tertiary')} tabIndex={0} aria-label={n.tip}>
              <KEV.icon className="h-3.5 w-3.5" aria-hidden />
              {n.label}
            </span>
          </WithTooltip>
        ))}
        {unscannedExposed > 0 && (
          <WithTooltip tip="Exposed workloads whose images Trivy hasn't scanned yet: their findings are unknown. They're listed under the table.">
            <span className="inline-flex items-center gap-1 text-warning-text" tabIndex={0}>
              <CircleDashed className="h-3.5 w-3.5" aria-hidden />
              {unscannedExposed} exposed {unscannedExposed === 1 ? 'workload' : 'workloads'} not scanned
            </span>
          </WithTooltip>
        )}
      </p>
      {gaps && <p className="text-warning-text">{gaps}</p>}
      {data.coverage.truncated && <p className="text-warning-text">This request reached its findings limit, so some images' findings weren't read and are marked unread. Narrow with the namespace picker.</p>}
    </div>
  )
}

// Rows drawn at a time: a pivot can return 2,000, and drawing them all makes
// switching views slow. The worst rows come first.
const PAGE_ROWS = 100

function Paged<T>({ rows, children }: { rows: T[]; children: (rows: T[]) => React.ReactNode }) {
  const [shown, setShown] = useState(PAGE_ROWS)
  const rest = rows.length - shown
  return (
    <>
      {children(rows.slice(0, shown))}
      {rest > 0 && (
        <button type="button" onClick={() => setShown(shown + PAGE_ROWS)} className="self-start text-xs text-accent-text hover:underline">
          Show {Math.min(PAGE_ROWS, rest)} more ({rest} not shown)
        </button>
      )}
    </>
  )
}

// What keeps its own action in a row's summary: a click there doesn't toggle the row.
const ROW_CONTROLS = 'a[href], button, input, select, textarea, label, summary, [role="button"], [role="link"], [role="menuitem"], [contenteditable="true"]'

/**
 * A table row that opens to show more. A click anywhere on its summary
 * toggles it, except on a control there (the risk badge, a link), on
 * content drawn outside it (the risk popover), or at the end of a drag
 * that selected text. For the keyboard the toggle is the chevron, a real
 * button named by the summary, the row's one Tab stop besides its controls:
 * a button can't hold the controls, so it doesn't wrap the summary.
 */
function Disclosure({ summary, children, flush = false }: { summary: React.ReactNode; children: React.ReactNode | ((open: boolean) => React.ReactNode); flush?: boolean }) {
  const [open, setOpen] = useState(false)
  const { panelId, buttonProps } = useDisclosure(open)
  const summaryId = useId()
  const rowRef = useRef<HTMLDivElement | null>(null)
  const onRowClick = (e: React.MouseEvent) => {
    const row = rowRef.current
    const target = e.target as Element
    // React passes on clicks from a portal drawn from inside the row.
    if (!row || !row.contains(target)) return
    const control = target.closest(ROW_CONTROLS)
    if (control && row.contains(control)) return
    const selection = window.getSelection()
    if (selection && !selection.isCollapsed && selection.toString() !== '' && (row.contains(selection.anchorNode) || row.contains(selection.focusNode))) return
    setOpen((o) => !o)
  }
  return (
    <div className="border-b border-theme-border last:border-0">
      <div
        ref={rowRef}
        data-row-summary
        onClick={onRowClick}
        className="flex w-full cursor-pointer items-center gap-3 px-3 py-2.5 text-left hover:bg-theme-hover has-[>button:focus-visible]:bg-theme-hover"
      >
        <button
          {...buttonProps}
          type="button"
          aria-labelledby={summaryId}
          onClick={() => setOpen((o) => !o)}
          className="-m-1 shrink-0 rounded p-1 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-theme-text-primary/20"
        >
          <CollapseChevron open={open} className="h-4 w-4 text-theme-text-tertiary" />
        </button>
        <div id={summaryId} className="flex min-w-0 flex-1">
          <InRowSummary>{summary}</InRowSummary>
        </div>
      </div>
      <Collapse open={open} id={panelId} mountLazily>
        <div className={clsx('border-t border-theme-border bg-theme-base', flush ? 'py-2' : 'px-3 py-3 pl-10')}>{typeof children === 'function' ? children(open) : children}</div>
      </Collapse>
    </div>
  )
}

function WorkloadLinks({ workloads, onOpen, inline = false, exposure }: { workloads: VulnerabilityWorkloadRef[]; onOpen: (w: VulnerabilityWorkloadRef) => void; inline?: boolean; exposure?: ExposureLookup }) {
  const owners = useOwners()
  return (
    <ul className={clsx('flex min-w-0', inline ? 'flex-wrap gap-x-4 gap-y-0.5' : 'flex-col gap-0.5')}>
      {workloads.map((w) => {
        const exposed = routesFor(exposure, w)
        return (
        <li key={`${w.namespace}/${w.kind}/${w.name}/${w.container ?? ''}`} className="flex min-w-0 flex-wrap items-baseline gap-x-1 gap-y-0.5">
          {exposed && <ExposedMark exposed={exposed} />}
          <WithTooltip tip={ownerTip(owners?.find(w))}>
            <button type="button" onClick={() => onOpen(w)} className="group flex min-w-0 items-baseline gap-1.5 text-left text-xs">
              <span className="truncate text-accent-text group-hover:underline">{w.name}</span>
              <span className="shrink-0 text-theme-text-tertiary">{w.kind} · {w.namespace}{w.container ? ` · ${w.container}` : ''}</span>
            </button>
          </WithTooltip>
          <WorkloadRiskBadge workload={w} className="self-center" />
        </li>
        )
      })}
    </ul>
  )
}

// An expanded image's workloads, under the row's Workloads column.
function AffectedWorkloads({ workloads, total, onOpen, exposure }: { workloads: VulnerabilityWorkloadRef[]; total: number; onOpen: (w: VulnerabilityWorkloadRef) => void; exposure?: ExposureLookup }) {
  return (
    <span className="flex min-w-0 flex-wrap items-baseline gap-x-4">
      <WorkloadLinks workloads={workloads} onOpen={onOpen} inline exposure={exposure} />
      {total > workloads.length && <span className="text-theme-text-tertiary">and {total - workloads.length} more</span>}
    </span>
  )
}

const MAX_CONTAINER_LINES = 2

function containerText(c: VulnerabilityWorkload['containers'][number]): string {
  const counts = c.scanned && c.counts
    ? totalFindings(c.counts) === 0 ? 'no reported CVEs' : SEVERITY_FILTERS.filter((s) => c.counts![s.key] > 0).map((s) => `${c.counts![s.key]} ${s.label}`).join(', ')
    : c.findingsUnread ? 'findings not read' : 'not scanned yet'
  return `${c.name} (${imageParts(c.image).name}): ${counts}`
}

// A workload's containers, two lines at most: past two, the first and how
// many more, with each one on hover.
function WorkloadContainers({ containers }: { containers: VulnerabilityWorkload['containers'] }) {
  const shown = containers.length > MAX_CONTAINER_LINES ? containers.slice(0, 1) : containers
  const rest = containers.slice(shown.length)
  const restTip = rest.map(containerText).join('. ')
  const restTarget = useTipTarget(`${rest.length} more containers: ${restTip}`)
  return (
    <ul className="flex min-w-0 flex-col gap-1">
      {shown.map((c) => (
        <li key={`${c.name}/${c.image}`} className="flex min-w-0 items-baseline gap-x-2 text-xs">
          <span className="shrink-0 text-theme-text-secondary">{c.name}</span>
          <ImageName image={c.image} className="min-w-0 text-theme-text-tertiary" />
          {c.scanned && c.counts ? <span className="shrink-0"><SeverityCounts counts={c.counts} /></span> : c.findingsUnread ? <span className="shrink-0 text-warning-text">findings not read</span> : <span className="shrink-0 text-warning-text">not scanned yet</span>}
        </li>
      ))}
      {rest.length > 0 && (
        <li className="flex text-xs">
          <WithTooltip tip={restTip}>
            <span className="text-theme-text-tertiary underline decoration-dotted underline-offset-2" {...restTarget}>
              and {rest.length} more {rest.length === 1 ? 'container' : 'containers'}
            </span>
          </WithTooltip>
        </li>
      )}
    </ul>
  )
}

function NumHead({ children }: { children: React.ReactNode }) {
  return <span className="text-right">{children}</span>
}

function Num({ children, strong = false }: { children: React.ReactNode; strong?: boolean }) {
  return <span className={clsx('text-right font-mono text-xs tabular-nums', strong ? 'font-medium text-theme-text-primary' : 'text-theme-text-secondary')}>{children}</span>
}

function ImageTable({ images, columns, onOpen, onOpenReport }: { images: VulnerableImage[]; columns: Record<string, boolean>; onOpen: (w: VulnerabilityWorkloadRef) => void; onOpenReport: (img: VulnerableImage) => void }) {
  const grid = imageGrid(columns)
  return (
    <div className="shrink-0 overflow-x-auto overflow-y-hidden rounded-lg border border-theme-border bg-theme-surface">
      <div style={{ minWidth: 860 + (columns.os ? 156 : 0) + (columns.scanner ? 128 : 0) }}>
        <div className={HEAD} style={grid}>
          <span>Image</span>{columns.os && <OptionalHead column={optionalColumn('image', 'os')} />}<span>Findings</span><NumHead>With a fix</NumHead><span>Workloads</span>{columns.scanner && <OptionalHead column={optionalColumn('image', 'scanner')} />}<NumHead>Scanned</NumHead>
        </div>
        {images.map((img) => {
          const exposure = exposureLookup(img.exposed)
          const total = img.counts.critical + img.counts.high + img.counts.medium + img.counts.low + img.counts.unknown
          const fixable = img.fixable.critical + img.fixable.high + img.fixable.medium + img.fixable.low + img.fixable.unknown
          return (
            <Disclosure
              key={img.id}
              flush
              summary={
                <div className="grid flex-1 items-center gap-4 text-sm" style={grid}>
                  <span className="flex min-w-0 flex-col">
                    {/* The OS sits on the name's line, or in its column when that is on;
                        the badges follow, and the name gives way before them. */}
                    <span className="flex min-w-0 items-center gap-1.5">
                      <span className="flex min-w-0 items-baseline gap-1.5">
                        <ImageName image={img.image} digest={img.digest} className="text-theme-text-primary" />
                        {!columns.os && <OsLabel os={img.os} endOfLife={img.osEndOfLife} lead />}
                      </span>
                      {!img.findingsUnread && <KevCount count={img.kevCves} what="of its CVEs" />}
                      <RowRiskBadge factors={img.riskFactors} workloads={img.workloads} />
                    </span>
                    {imageParts(img.image).path && <span className="truncate font-mono text-xs text-theme-text-tertiary">{imageParts(img.image).path}</span>}
                  </span>
                  {columns.os && (img.os || img.osEndOfLife ? <OsLabel os={img.os} endOfLife={img.osEndOfLife} /> : <span className="text-xs text-theme-text-tertiary">—</span>)}
                  {img.findingsUnread ? <span className="text-xs text-warning-text">Findings not read</span> : <SeverityBar counts={img.counts} className="max-w-[280px]" />}
                  <WithTooltip tip={img.findingsUnread ? undefined : `${fixable} of ${total} findings have a fixed release`}>
                    <Num>{img.findingsUnread ? '—' : <>{fixable}<span className="text-theme-text-tertiary"> of {total}</span></>}</Num>
                  </WithTooltip>
                  <ImageWorkloads img={img} />
                  {columns.scanner && <span className="truncate text-xs text-theme-text-secondary">{img.scanner ? [img.scanner.name, img.scanner.version].filter(Boolean).join(' ') : '—'}</span>}
                  <span className="text-right text-xs text-theme-text-tertiary">{formatRelativeAgeTime(img.scannedAt)}</span>
                </div>
              }
            >
              <div className="grid gap-4 py-1.5 pl-10 pr-3" style={grid}>
                <div className="flex min-w-0 flex-col gap-1.5" style={{ gridColumn: `span ${columns.os ? 4 : 3}` }}>
                  <span className="text-xs font-medium text-theme-text-secondary">
                    {img.matching === img.findingsTotal ? 'Findings, worst first' : `${img.matching} of ${img.findingsTotal} findings match`}
                  </span>
                  <FindingsList findings={img.findings} total={img.findingsTotal} unread={img.findingsUnread} packageUrl={columns.packageUrl} />
                  <span className="flex gap-3 text-xs">
                    {img.matching > img.findings.length && <span className="text-theme-text-tertiary">{img.matching - img.findings.length} more in the report.</span>}
                    <button type="button" onClick={() => onOpenReport(img)} className="text-accent-text hover:underline">Open the scan report</button>
                  </span>
                </div>
                <div className="flex min-w-0 flex-col gap-1.5" style={{ gridColumn: `span ${columns.scanner ? 3 : 2}` }}>
                  <span className="text-xs font-medium text-theme-text-secondary">{img.workloadsTotal} {img.workloadsTotal === 1 ? 'container' : 'containers'}{img.workloadsTotal > img.workloads.length ? ` (first ${img.workloads.length})` : ''}</span>
                  <WorkloadLinks workloads={img.workloads} onOpen={onOpen} exposure={exposure} />
                </div>
              </div>
            </Disclosure>
          )
        })}
      </div>
    </div>
  )
}

// An image's row counts containers, so its workloads are counted from the
// listed ones: past the list's cap that count is a floor.
function ImageWorkloads({ img }: { img: VulnerableImage }) {
  const capped = img.workloadsTotal > img.workloads.length
  return (
    <WorkloadsCell
      workloads={img.workloads}
      capped={capped}
      exposed={img.exposed}
      exposedTotal={img.exposedTotal}
      exposureUnknown={img.exposureUnknown}
    />
  )
}

function FindingsList({ findings, total, unread, packageUrl }: { findings: VulnerableImage['findings']; total: number; unread?: boolean; packageUrl?: boolean }) {
  if (unread) {
    return <span className="text-xs text-warning-text">Not read: this request reached its findings limit before this image. Narrow with the namespace picker.</span>
  }
  if (findings.length === 0) {
    return <span className="text-xs text-theme-text-tertiary">{total === 0 ? 'No CVEs reported for this image.' : 'No findings match the filters.'}</span>
  }
  return (
    <div className="flex flex-col divide-y divide-theme-border border-y border-theme-border">
      {packageUrl && (
        <div className={clsx('grid items-center gap-3 py-1 text-[11px] font-semibold uppercase tracking-wider text-theme-text-tertiary', FINDING_COLS_PURL)}>
          <span>CVE</span><span>Severity</span><span>Package</span><span>Fix</span><OptionalHead column={optionalColumn('image', 'packageUrl')} />
        </div>
      )}
      {findings.map((f, i) => (
        <div key={`${f.id}/${f.package}/${f.installedVersion}/${i}`} className={clsx('grid items-center gap-3 py-1 text-xs', packageUrl ? FINDING_COLS_PURL : FINDING_COLS)}>
          <span className="flex min-w-0 items-center gap-1">
            {f.link ? (
              <WithTooltip tip={f.title}><a href={f.link} target="_blank" rel="noreferrer" className="truncate font-mono text-accent-text hover:underline">{f.id}</a></WithTooltip>
            ) : (
              <WithTooltip tip={f.title}><span className="truncate font-mono text-theme-text-primary">{f.id}</span></WithTooltip>
            )}
            <KevBadge kev={f.kev} />
          </span>
          <SeverityText severity={f.severity} fromScore={f.severityFromScore} score={f.score} />
          <span className="truncate font-mono text-theme-text-secondary">{f.package}</span>
          <FixVersion installed={f.installedVersion} fixed={f.fixedVersion} target={f.fixTarget} />
          {packageUrl && (
            <WithTooltip tip={f.packageUrl}>
              <span className="truncate font-mono text-theme-text-tertiary">{f.packageUrl || '—'}</span>
            </WithTooltip>
          )}
        </div>
      ))}
    </div>
  )
}

const FINDING_COLS = 'grid-cols-[minmax(136px,auto)_72px_minmax(0,0.8fr)_minmax(0,1.4fr)]'
const FINDING_COLS_PURL = 'grid-cols-[minmax(136px,auto)_72px_minmax(0,0.8fr)_minmax(0,1.4fr)_minmax(0,1fr)]'

function FixTable({ fixes, onOpen, onShowCVE }: { fixes: VulnerabilityFix[]; onOpen: (w: VulnerabilityWorkloadRef) => void; onShowCVE: (id: string) => void }) {
  return (
    <div className="flex shrink-0 flex-col gap-2">
      <div className="overflow-x-auto overflow-y-hidden rounded-lg border border-theme-border bg-theme-surface">
        <div className="min-w-[960px]">
          <div className={clsx(HEAD, FIX_COLS)}>
            <span>Package</span><WithTooltip tip="Upgrading a package means rebuilding the image that holds it."><span className="self-start underline decoration-dotted underline-offset-2">Upgrade</span></WithTooltip><span>Clears</span><NumHead>Images</NumHead><span>Workloads</span>
          </div>
          {fixes.map((f) => {
            const runners = f.affected.flatMap((a) => a.workloads)
            const exposure = exposureLookup(f.exposed)
            const several = f.from.length > 1
            return (
              <Disclosure
                key={`${f.packageType ?? ''}/${f.package}/${f.to ?? (f.fixedVersions ?? []).join('|')}`}
                flush
                summary={
                  <div className={clsx('grid flex-1 items-center gap-4 text-sm', FIX_COLS)}>
                    <span className="flex min-w-0 flex-col">
                      <span className="flex min-w-0 items-center gap-1.5">
                        <span className="truncate font-mono text-theme-text-primary">{f.package}</span>
                        <KevCount count={f.kevCves} what="of the CVEs it clears" />
                        <RowRiskBadge factors={f.riskFactors} workloads={runners} />
                      </span>
                      {f.packageType && <span className="truncate text-xs text-theme-text-tertiary">{ecosystemLabel(f.packageType)}</span>}
                    </span>
                    <WithTooltip tip={f.to ? `${f.from.join(', ')} → ${f.to}` : "Radar can't pick one release that fixes every CVE here: it can't order this package's versions, or no listed release is above the installed one. These are the fixed releases the scanner lists."}>
                      {/* The installed side gives way first: the target is what to act on. */}
                      <span className="flex min-w-0 items-baseline font-mono text-xs">
                        <span className="min-w-0 shrink-[100] truncate text-theme-text-tertiary">{installedLabel(f.from)}</span>
                        <span className="shrink-0 whitespace-pre text-theme-text-tertiary">{f.to ? ' → ' : ' · '}</span>
                        {f.to
                          ? <span className={clsx('min-w-0 truncate', SEVERITY_TEXT.success)}>{f.to}</span>
                          : <span className="min-w-0 truncate text-theme-text-secondary">fixed in {(f.fixedVersions ?? []).join(', ')}</span>}
                      </span>
                    </WithTooltip>
                    <SeverityCounts counts={f.counts} />
                    <Num>{f.images}</Num>
                    <WorkloadsCell
                      workloads={runners}
                      total={f.workloads}
                      exposed={f.exposed}
                      exposedTotal={f.exposedTotal}
                      exposureUnknown={f.exposureUnknown}
                    />
                  </div>
                }
              >
                <div className={clsx(SUB, FIX_COLS)}>
                  <span className="text-theme-text-tertiary">{f.cvesTotal} {f.cvesTotal === 1 ? 'CVE' : 'CVEs'}{f.to ? ' cleared' : ''}</span>
                  <span className="col-span-4 flex flex-wrap gap-1.5">
                    {f.cves.map((id) => (
                      <button key={id} type="button" onClick={() => onShowCVE(id)} className="badge-sm bg-theme-elevated font-mono text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary">{id}</button>
                    ))}
                    {f.cvesTotal > f.cves.length && <span className="text-theme-text-tertiary">and {f.cvesTotal - f.cves.length} more</span>}
                  </span>
                </div>
                {f.affected.map((a) => (
                  <div key={a.imageId} className={clsx(SUB, FIX_COLS)}>
                    <ImageName image={a.image} className="text-theme-text-primary" />
                    <span className="truncate font-mono text-theme-text-tertiary">{several ? a.installedVersions.join(', ') : ''}</span>
                    <span />
                    <span />
                    <AffectedWorkloads workloads={a.workloads} total={a.workloadsTotal} onOpen={onOpen} exposure={exposure} />
                  </div>
                ))}
                {f.images > f.affected.length && <p className={clsx(SUB, 'text-theme-text-tertiary')}>{f.images - f.affected.length} more images.</p>}
              </Disclosure>
            )
          })}
        </div>
      </div>
    </div>
  )
}

function CVETable({ cves, columns, intel, onOpen }: { cves: VulnerabilityCVE[]; columns: Record<string, boolean>; intel?: VulnerabilityIntel; onOpen: (w: VulnerabilityWorkloadRef) => void }) {
  const grid = cveGrid(columns)
  const extra = (columns.published ? 1 : 0) + (columns.age ? 1 : 0) + (columns.epss ? 1 : 0)
  const now = Date.now()
  return (
    <div className="flex shrink-0 flex-col gap-2">
      <div className="shrink-0 overflow-x-auto overflow-y-hidden rounded-lg border border-theme-border bg-theme-surface">
        <div style={{ minWidth: 1080 + (columns.published ? 108 : 0) + (columns.age ? 92 : 0) + (columns.epss ? 80 : 0) }}>
          <div className={HEAD} style={grid}>
            <span>CVE</span><span>Severity</span><NumHead>Score</NumHead>
            {columns.epss && <span className="justify-self-end"><OptionalHead column={optionalColumn('cve', 'epss')} /></span>}
            {columns.published && <OptionalHead column={optionalColumn('cve', 'published')} />}
            {columns.age && <OptionalHead column={optionalColumn('cve', 'age')} align="right" />}
            <span>Package</span><span>Fix</span><NumHead>Images</NumHead><span>Workloads</span>
          </div>
          {cves.map((c) => {
            const exposure = exposureLookup(c.exposed)
            return (
            <Disclosure
              key={c.id}
              flush
              summary={
                <div className="grid flex-1 items-center gap-4 text-sm" style={grid}>
                  <span className="flex min-w-0 flex-col">
                    <span className="flex min-w-0 items-center gap-1.5">
                      <span className="truncate font-mono text-theme-text-primary">{c.id}</span>
                      <KevBadge kev={c.kev} />
                      <RowRiskBadge factors={c.riskFactors} workloads={c.affected.flatMap((a) => a.workloads)} />
                    </span>
                    {c.title && <span className="truncate text-xs text-theme-text-tertiary">{c.title}</span>}
                  </span>
                  <SeverityText severity={c.severity} />
                  <Num>{c.score?.toFixed(1) ?? '—'}</Num>
                  {columns.epss && <span className="text-right text-xs"><EpssValue epss={c.epss} feed={intel?.epss} /></span>}
                  {columns.published && <PublishedDate at={c.publishedAt} now={now} />}
                  {columns.age && <CVEAge at={c.publishedAt} now={now} />}
                  <span className="truncate font-mono text-xs text-theme-text-secondary">{c.packages.join(', ')}</span>
                  <CVEFix cve={c} />
                  <Num>{c.images}</Num>
                  <WorkloadsCell
                    workloads={c.affected.flatMap((a) => a.workloads)}
                    total={c.workloads}
                    exposed={c.exposed}
                    exposedTotal={c.exposedTotal}
                    exposureUnknown={c.exposureUnknown}
                  />
                </div>
              }
            >
              {c.affected.map((a) => (
                <div key={a.imageId} className={SUB} style={grid}>
                  <ImageName image={a.image} className="text-theme-text-primary" />
                  <span style={{ gridColumn: `span ${2 + extra}` }} />
                  <span className="col-span-2 flex min-w-0 flex-col">
                    {a.packages.map((p) => (
                      <span key={`${p.package}/${p.installedVersion}`} className="flex min-w-0 gap-1.5">
                        <span className="shrink-0 font-mono text-theme-text-secondary">{p.package}</span>
                        <FixVersion installed={p.installedVersion} fixed={p.fixedVersion} target={p.fixTarget} />
                      </span>
                    ))}
                  </span>
                  <span />
                  <AffectedWorkloads workloads={a.workloads} total={a.workloadsTotal} onOpen={onOpen} exposure={exposure} />
                </div>
              ))}
              <div className={clsx(SUB, 'flex gap-4')}>
                {c.images > c.affected.length && <span className="text-theme-text-tertiary">{c.images - c.affected.length} more images.</span>}
                {c.link && <a href={c.link} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 text-accent-text hover:underline">Advisory <ExternalLink className="h-3 w-3" aria-hidden /></a>}
              </div>
            </Disclosure>
            )
          })}
        </div>
      </div>
    </div>
  )
}

function WorkloadTable({ workloads, columns, exposure, severities, query, namespaces, onOpen, onShow }: {
  workloads: VulnerabilityWorkload[]
  /** Its optional columns that are on. */
  columns: Record<string, boolean>
  /** Absent from an older Radar: the route column is left out, not shown empty. */
  exposure: VulnerabilitiesResponse['exposure']
  severities: VulnerabilitySeverity[]
  query: string
  /** The table's namespace scope, so an expanded row reads what the row did. */
  namespaces: string[]
  onOpen: (w: VulnerabilityWorkloadRef) => void
  onShow: (w: VulnerabilityWorkloadRef, by: VulnerabilityView) => void
}) {
  const grid = workloadGrid(!!exposure, columns)
  return (
    <div className="shrink-0 overflow-x-auto overflow-y-hidden rounded-lg border border-theme-border bg-theme-surface">
      <div style={{ minWidth: (exposure ? 920 : 760) + (columns.owner ? 176 : 0) }}>
        <div className={HEAD} style={grid}>
          <span>Workload</span>{columns.owner && <OptionalHead column={optionalColumn('workload', 'owner')} />}<span>Findings across its images</span>{exposure && <span>{EXPOSURE.column}</span>}<span>Containers</span>
        </div>
        {workloads.map((w) => (
          <Disclosure
            key={`${w.namespace}/${w.kind}/${w.name}`}
            flush
            summary={
              <div className="grid flex-1 items-start gap-4 text-sm" style={grid}>
                <span className="flex min-w-0 flex-col gap-0.5">
                  <span className="flex min-w-0 items-center gap-1.5">
                    <span className="truncate text-theme-text-primary">{w.name}</span>
                    <KevCount count={w.kevCves} what="of the CVEs in its images" />
                    <WorkloadRiskBadge workload={w} />
                  </span>
                  <span className="truncate text-xs text-theme-text-tertiary">{w.kind} · {w.namespace}</span>
                </span>
                {columns.owner && <OwnerCell workload={w} />}
                <WorkloadFindings workload={w} />
                {exposure && <WorkloadRoute workload={w} gaps={exposure.gaps} />}
                <WorkloadContainers containers={w.containers} />
              </div>
            }
          >
            {(open) => <WorkloadUpgrades workload={w} grid={grid} ownerColumn={!!columns.owner} routeColumn={!!exposure} active={open} severities={severities} query={query} namespaces={namespaces} onOpen={onOpen} onShow={onShow} />}
          </Disclosure>
        ))}
      </div>
    </div>
  )
}

// The workload's routes from outside the cluster; empty when none was seen,
// Unknown where Radar couldn't read a route kind in its namespace.
function WorkloadRoute({ workload: w, gaps }: { workload: VulnerabilityWorkload; gaps?: VulnerabilityGap[] }) {
  const routes = w.routes ?? []
  const total = w.routesTotal ?? routes.length
  if (routes.length > 0) {
    return (
      <WithTooltip tip={routesTip(routes, total)}>
        <span className="flex min-w-0 items-center gap-1 truncate text-xs text-theme-text-secondary">
          <ExposedMark tip={routesTip(routes, total)} />
          {routeText(routes[0])}{total > 1 && <span className="text-theme-text-tertiary"> and {total - 1} more</span>}
        </span>
      </WithTooltip>
    )
  }
  if (w.exposureUnknown || exposureUnknownIn(gaps, w.namespace)) {
    return (
      <WithTooltip tip={EXPOSURE.unknownTip}>
        <span className="text-xs text-theme-text-tertiary">{EXPOSURE.unknown}</span>
      </WithTooltip>
    )
  }
  return <span />
}

// Days since the CVE was published; a dash when Trivy gave no readable date.
function CVEAge({ at, now }: { at?: string; now: number }) {
  const days = at ? daysSince(at, now) : undefined
  return <Num>{days === undefined ? '—' : `${days.toLocaleString('en-US')} d`}</Num>
}

// The CVE's publication date; its age, which is not how long it has been
// here, is in the tooltip.
function PublishedDate({ at, now }: { at?: string; now: number }) {
  const days = at ? daysSince(at, now) : undefined
  return (
    <WithTooltip tip={days === undefined ? undefined : `Published ${days.toLocaleString('en-US')} ${days === 1 ? 'day' : 'days'} ago. That is the CVE's age, not how long it has been in this cluster.`}>
      <span className="font-mono text-xs tabular-nums text-theme-text-secondary">{at ? isoDate(at) : '—'}</span>
    </WithTooltip>
  )
}

// Whether an upgrade clears the CVE: in every image, some, or none.
function CVEFix({ cve: c }: { cve: VulnerabilityCVE }) {
  const all = c.fixableImages >= c.images
  const text = c.fixableImages === 0 ? 'No' : all ? 'Yes' : `${c.fixableImages} of ${c.images}`
  return (
    <WithTooltip tip={c.fixableImages > 0 && !all ? `A fixed release is reported in ${c.fixableImages} of the ${c.images} images` : undefined}>
      <span className={clsx('text-xs', c.fixableImages === 0 ? 'text-theme-text-tertiary' : all ? SEVERITY_TEXT.success : 'text-theme-text-secondary')}>
        {text}
      </span>
    </WithTooltip>
  )
}

const MAX_WORKLOAD_UPGRADES = 8

// What a workload's owner changes: the By fix rows narrowed to this
// workload, read when the row opens.
function WorkloadUpgrades({ workload: w, grid, ownerColumn, routeColumn, active, severities, query, namespaces, onOpen, onShow }: {
  workload: VulnerabilityWorkload
  /** The table's columns; sub-rows keep a cell for the owner column too. */
  grid: React.CSSProperties
  ownerColumn: boolean
  /** The table shows the route column; sub-rows keep a cell for it so detail lines up. */
  routeColumn: boolean
  /** False once the row closes: its subtree stays mounted, its polling stops. */
  active: boolean
  severities: VulnerabilitySeverity[]
  query: string
  /** The table's namespace scope, so an expanded row reads what the row did. */
  namespaces: string[]
  onOpen: (w: VulnerabilityWorkloadRef) => void
  onShow: (w: VulnerabilityWorkloadRef, by: VulnerabilityView) => void
}) {
  const ref = { kind: w.kind, group: w.group, namespace: w.namespace, name: w.name }
  const ownerLine = ownerTip(useOwners()?.find(ref))
  const routeCell = routeColumn && <span />
  const ownerCell = ownerColumn && <span />
  // The row's own scope: the newest report for an image wins across every
  // namespace read, so a narrower read could pick an older one.
  const { data, isLoading, error } = useVulnerabilities({ view: 'fix', namespaces, severities, query, workload: ref }, active)
  const total = totalFindings(w.counts)
  const fixable = totalFindings(w.fixable)
  const fixes = data?.fixes ?? []
  const several = w.containers.length > 1
  const filtered = severities.length > 0 || query !== ''
  // Containers whose findings weren't read: their upgrades are unknown.
  const unknown = w.containers.filter((c) => !c.scanned || c.findingsUnread).length
  const actions = (
    <span className="flex flex-wrap gap-x-4">
      <button type="button" onClick={() => onOpen(ref)} className="text-accent-text hover:underline">Open {w.name}</button>
      {total > 0 && <button type="button" onClick={() => onShow(ref, 'cve')} className="text-accent-text hover:underline">{filtered ? 'Its CVEs' : 'All its CVEs'}</button>}
      {fixes.length > MAX_WORKLOAD_UPGRADES && <button type="button" onClick={() => onShow(ref, 'fix')} className="text-accent-text hover:underline">All {fixes.length} upgrades</button>}
      {/* Here, with the workload's other actions, rather than on the row
          the user clicks to open and close. */}
      {(w.routes?.length ?? 0) > 0 && <SeeTrafficLink workload={ref} />}
    </span>
  )
  let lead: React.ReactNode
  if (isLoading) lead = <span className="text-theme-text-tertiary">Reading its upgrades…</span>
  else if (error) lead = <span className="text-warning-text">Couldn't read its upgrades: {error instanceof Error ? error.message : 'request failed'}.</span>
  else if (total === 0 && unknown > 0) lead = <span className="text-warning-text">{unknown === w.containers.length ? "No findings were read for its containers: not scanned yet, or too many to read." : 'Its other containers have no reported CVEs; the rest weren\'t read.'}</span>
  // The workload's counts cover its whole images; under a filter only the
  // upgrade rows follow it, so the sentence leaves the counts out.
  else if (filtered) lead = <span className="text-theme-text-secondary">{fixes.length === 0 ? 'None of the findings that match has a fixed release yet.' : `${fixes.length} ${fixes.length === 1 ? 'upgrade' : 'upgrades'} for the findings that match`}</span>
  else if (fixes.length === 0) lead = <span className="text-theme-text-tertiary">None of its {total} findings has a fixed release yet.</span>
  else lead = (
    <span className="text-theme-text-secondary">
      {/* Without a confirmed version for every upgrade, they don't promise to clear. */}
      {fixes.length} {fixes.every((f) => f.to) ? (fixes.length === 1 ? 'upgrade clears' : 'upgrades clear') : (fixes.length === 1 ? 'upgrade listed for' : 'upgrades listed for')} {fixable} of its {total} findings
      {total > fixable && <span className="text-theme-text-tertiary">; {total - fixable} have no fix yet</span>}
      {unknown > 0 && <span className="text-warning-text">. {unknown} {unknown === 1 ? "container's" : "containers'"} findings weren't read</span>}
    </span>
  )
  return (
    <>
      <div className={SUB} style={grid}>
        <span className="col-span-full">{lead}</span>
      </div>
      {fixes.length > 0 && (
        <div className={clsx(SUB, 'text-theme-text-tertiary')} style={grid}>
          <span />
          {ownerCell}
          <span className="grid min-w-0 grid-cols-[1.75rem_2.25rem_minmax(0,1fr)] gap-2">
            <span className="text-right">C</span><span className="text-right">H</span><span>Upgrade</span>
          </span>
          {routeCell}
          <span />
        </div>
      )}
      {fixes.slice(0, MAX_WORKLOAD_UPGRADES).map((f) => (
        <div key={`${f.packageType ?? ''}/${f.package}/${f.to ?? (f.fixedVersions ?? []).join('|')}`} className={SUB} style={grid}>
          <span className="flex min-w-0 items-baseline gap-2">
            <span className="truncate font-mono text-theme-text-primary">{f.package}</span>
            {f.packageType && <span className="truncate text-theme-text-tertiary">{ecosystemLabel(f.packageType)}</span>}
          </span>
          {ownerCell}
          {/* Critical and High cleared, in fixed columns so rows line up. */}
          <span className="grid min-w-0 grid-cols-[1.75rem_2.25rem_minmax(0,1fr)] items-baseline gap-2">
            <ClearedCount count={f.counts.critical} severity="critical" />
            <ClearedCount count={f.counts.high} severity="high" />
            {f.to
              ? <WithTooltip tip={`${f.from.join(', ')} → ${f.to}`}><FixVersion installed={installedLabel(f.from)} target={f.to} /></WithTooltip>
              : <span className="truncate font-mono text-theme-text-secondary">fixed in {(f.fixedVersions ?? []).join(', ')}</span>}
          </span>
          {routeCell}
          <span className="flex min-w-0 flex-wrap gap-x-3">
            {several && f.affected.map((a) => <ImageName key={a.imageId} image={a.image} className="text-theme-text-tertiary" />)}
          </span>
        </div>
      ))}
      {ownerLine && <div className={clsx(SUB, 'flex text-theme-text-secondary')}>{ownerLine}</div>}
      <div className={clsx(SUB, 'flex')}>{actions}</div>
    </>
  )
}

// A workload's counts cover only its scanned containers: with none scanned
// they are unknown, never "no reported CVEs".
function WorkloadFindings({ workload }: { workload: VulnerabilityWorkload }) {
  const unscanned = workload.containers.filter((c) => !c.scanned).length
  const unread = workload.containers.filter((c) => c.scanned && c.findingsUnread).length
  if (unscanned + unread === workload.containers.length) {
    return <span className="text-xs text-warning-text">{unread === 0 ? 'Not scanned yet' : 'Findings not read'}</span>
  }
  const containers = (n: number) => `${n} ${n === 1 ? 'container' : 'containers'}`
  const notCounted = [
    unscanned > 0 && `${containers(unscanned)} not scanned yet`,
    unread > 0 && `${containers(unread)} with findings not read`,
  ].filter(Boolean).join(', ')
  return (
    <div className="flex min-w-0 flex-1 flex-col gap-1">
      <SeverityBar counts={workload.counts} className="max-w-[280px]" />
      {notCounted && <span className="text-xs text-warning-text">Not counted: {notCounted}</span>}
    </div>
  )
}

// How many scanned images (By image) or workloads (By workload) the clean
// fold lists, those past the answer's cap included; 0 in the other views.
function cleanCount(data: VulnerabilitiesResponse, view: VulnerabilityView): number {
  const listed = view === 'image' ? (data.clean ?? []).length : view === 'workload' ? (data.cleanWorkloads ?? []).length : 0
  return listed === 0 ? 0 : listed + (data.coverage.cleanOmitted ?? 0)
}

// Scanned and clean, folded away so the rows are the ones that need work.
function CleanList({ data, view, onOpen }: { data: VulnerabilitiesResponse; view: VulnerabilityView; onOpen: (w: VulnerabilityWorkloadRef) => void }) {
  const images = view === 'image' ? data.clean ?? [] : []
  const workloads = view === 'workload' ? data.cleanWorkloads ?? [] : []
  const count = cleanCount(data, view)
  if (count === 0) return null
  return (
    <div className="shrink-0 rounded-lg border border-theme-border bg-theme-surface">
      <Disclosure
        flush
        summary={
          <span className="flex items-center gap-2 text-sm text-theme-text-secondary">
            <ShieldCheck className={clsx('h-4 w-4', SEVERITY_TEXT.success)} aria-hidden />
            {view === 'image'
              ? `${count} scanned ${count === 1 ? 'image has' : 'images have'} no reported CVEs`
              : `${count} ${count === 1 ? 'workload runs' : 'workloads run'} only images with no reported CVEs`}
          </span>
        }
      >
        {view === 'image' ? (
          <ul className="flex flex-col">
            {images.map((c) => (
              <li key={c.id} className={FOLD_ROW}>
                <span className="flex min-w-0 items-baseline gap-2">
                  <ImageName image={c.image} className="text-theme-text-primary" />
                  {c.osEndOfLife && <EndOfLifeNote lead />}
                  <span className="shrink-0 text-theme-text-tertiary">scanned {formatRelativeAgeTime(c.scannedAt)}</span>
                </span>
                <span className="flex min-w-0 flex-wrap items-baseline gap-x-4">
                  <WorkloadLinks workloads={c.workloads} onOpen={onOpen} inline />
                  {c.workloadsTotal > c.workloads.length && <span className="text-theme-text-tertiary">and {c.workloadsTotal - c.workloads.length} more</span>}
                </span>
              </li>
            ))}
          </ul>
        ) : (
          <div className="py-1.5 pl-10 pr-3"><WorkloadLinks workloads={workloads} onOpen={onOpen} inline /></div>
        )}
      </Disclosure>
    </div>
  )
}

// The rows follow a search or workload filter, so they're counted here, not
// by the summary's unfiltered total.
function UnscannedList({ data, onOpen }: { data: VulnerabilitiesResponse; onOpen: (w: VulnerabilityWorkloadRef) => void }) {
  const unscanned = data.unscanned ?? []
  if (unscanned.length === 0) return null
  const count = unscanned.length + (data.coverage.unscannedOmitted ?? 0)
  return (
    <div className="shrink-0 rounded-lg border border-theme-border bg-theme-surface">
      <Disclosure
        flush
        summary={
          <span className="flex items-center gap-2 text-sm text-theme-text-secondary">
            <CircleDashed className="h-4 w-4 text-theme-text-tertiary" aria-hidden />
            {count} running {count === 1 ? 'image has' : 'images have'} no report yet: unknown, not clean
          </span>
        }
      >
        <ul className="flex flex-col">
          {unscanned.map((u) => (
            <li key={u.image} className={FOLD_ROW}>
              <span className="flex min-w-0 flex-col">
                <ImageName image={u.image} className="text-theme-text-primary" />
                {u.otherBuildScanned && (
                  <WithTooltip tip={OTHER_BUILD_TIP}>
                    <span className="self-start text-xs text-theme-text-tertiary underline decoration-dotted underline-offset-2">Trivy scanned another build of this tag</span>
                  </WithTooltip>
                )}
              </span>
              <span className="flex min-w-0 flex-wrap items-baseline gap-x-4">
                <WorkloadLinks workloads={u.workloads} onOpen={onOpen} inline exposure={exposureLookup(u.exposed)} />
                {u.workloadsTotal > u.workloads.length && <span className="text-theme-text-tertiary">and {u.workloadsTotal - u.workloads.length} more</span>}
              </span>
            </li>
          ))}
        </ul>
      </Disclosure>
    </div>
  )
}

// Why a link's Known exploited filter can't be applied. Without intel (an
// older Radar, or one without Radar Cloud) the reason names no product.
function kevNotAppliedReason(intel?: VulnerabilityIntel): string {
  return (intel && feedNote('KEV', intel.kev)) || KEV.noCatalog
}

// The Known exploited chip, on a Radar that gets KEV from Radar Cloud.
// Without the catalog it can't filter: it stays visible, inert, and says
// why, so a cluster without it never reads as one with no known exploited
// CVEs.
function KnownExploitedChip({ intel, active, count, onClick }: { intel: VulnerabilityIntel; active: boolean; count?: number; onClick: () => void }) {
  if (!feedReady(intel.kev)) {
    // No catalog: a quiet, inert chip that says why, never one that reads
    // as an error or as "none".
    if (intel.kev.state === 'loading') {
      return (
        <span className="inline-flex items-center gap-1.5 rounded-md border border-dashed border-theme-border-light px-2.5 py-1 text-xs font-medium text-theme-text-tertiary">
          <KEV.icon className="h-3.5 w-3.5" aria-hidden />
          {KEV.loading}
        </span>
      )
    }
    const tip = feedNote('KEV', intel.kev) ?? ''
    return (
      <WithTooltip tip={tip}>
        <span tabIndex={0} aria-label={`${KEV.chip}: ${tip}`} className="inline-flex items-center gap-1.5 rounded-md border border-dashed border-theme-border-light px-2.5 py-1 text-xs font-medium text-theme-text-tertiary">
          <KEV.icon className="h-3.5 w-3.5" aria-hidden />
          {KEV.chip}<span className="font-normal">· {KEV.noData}</span>
        </span>
      </WithTooltip>
    )
  }
  // A copy that couldn't be refreshed for days still filters, with a warning.
  const status = feedStatusText(intel, (iso) => formatRelativeAgeTime(iso))
  return (
    <FilterPill
      label={KEV.chip}
      icon={intel.kev.stale ? AlertTriangle : KEV.icon}
      tone="danger"
      count={count}
      tooltip={[KEV.chipTip, KEV.countTip, status].filter(Boolean).join(' ')}
      active={active}
      onClick={onClick}
      className={intel.kev.stale && !active ? 'text-warning-text' : undefined}
    />
  )
}
