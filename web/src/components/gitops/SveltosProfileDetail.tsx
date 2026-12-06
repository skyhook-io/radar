import { useMemo, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { AlertTriangle, GitBranch } from 'lucide-react'
import yaml from 'yaml'
import {
  ManagedByChip,
  PageHeader,
  PaneLoader,
  SVELTOS_CONFIG_GROUP,
  SveltosPlanOverview,
  SveltosTargetEvidence,
  SveltosTargetList,
  SveltosTargetingEvidence,
  gitOpsRouteForKind,
  gitOpsRouteForOwner,
  isSveltosClusterTarget,
  kindToPluralWithGroup,
  radarUpgradeNoteText,
  sveltosClusterKey,
  sveltosTargetApiKey,
  sveltosTargetParam,
  type RadarUpgradeRequirement,
  type SelectedResource,
  type SveltosAppliedResource,
  type SveltosTargetDetail,
  type SveltosTargetState,
} from '@skyhook-io/k8s-ui'
import { SveltosProfileFacts, SveltosTargetLink } from '@skyhook-io/k8s-ui/components/resources/renderers/SveltosRenderers'
import { Collapse, CollapseChevron, useDisclosure } from '@skyhook-io/k8s-ui/components/ui/Collapse'
import { AlertBanner } from '@skyhook-io/k8s-ui/components/ui/drawer-components'
import type { ResourceRef } from '@skyhook-io/k8s-ui/types/core'
import { gapReasonText } from '@skyhook-io/k8s-ui/utils/read-actions'
import { resourceCoverageNotice, resourceNarrowedNotice } from '@skyhook-io/k8s-ui/utils/resource-coverage'
import { isListTooLargeError, useRadarFeature, useResource } from '../../api/client'
import { isRadarFeatureUnsupported, RadarFeatureUnsupportedError } from '../../api/radarFeatures'
import {
  useSveltosPlanOverview,
  useSveltosProfileDetail,
  useSveltosProfileExplain,
  useSveltosProfileExplainCandidates,
  useSveltosTargetEvidence,
} from '../../api/sveltos'
import { CodeViewer } from '../ui/CodeViewer'
import { SveltosProfilePause } from './SveltosProfilePause'
import { sveltosClusterLocation } from './gitops-navigation'

const tabs = ['Clusters', 'Spec', 'YAML'] as const
const DEFAULT_LIMIT = 50
const REDUCED_LIMIT = 10

const PROFILE_FACTS_TRUNCATED_SECTIONS = new Set([
  'specSummary.clusterSelector.matchLabels',
  'specSummary.clusterSelector.matchExpressions',
  'specSummary.clusterRefs',
  'specSummary.setRefs',
  'dependsOn',
])

function formatEvidenceUnsupported(
  support: string,
  error: unknown,
  upgrade: RadarUpgradeRequirement | null | undefined,
  fallback: string,
): string | undefined {
  if (support !== 'unsupported' && !isRadarFeatureUnsupported(error)) return undefined
  const req = error instanceof RadarFeatureUnsupportedError ? error.radarUpgrade : upgrade
  return req ? radarUpgradeNoteText(req) : fallback
}

function SveltosProfilePlanOverview({
  kind,
  namespace,
  name,
  namespaces,
}: {
  kind: string
  namespace: string
  name: string
  namespaces: string[]
}) {
  const overviewQuery = useSveltosPlanOverview(kind, namespace, name, { namespaces })
  if (overviewQuery.support === 'unknown') return null
  const unsupportedNote = formatEvidenceUnsupported(
    overviewQuery.support,
    overviewQuery.error,
    overviewQuery.upgrade,
    'this cluster runs a Radar that predates dry-run plans.',
  )
  return (
    <SveltosPlanOverview
      groups={overviewQuery.data?.planOverview}
      omittedGroups={overviewQuery.data?.planOverviewOmittedGroups}
      unavailableCount={overviewQuery.data?.planUnavailableCount}
      loading={overviewQuery.isLoading}
      error={unsupportedNote ? undefined : overviewQuery.error?.message}
      unsupportedNote={unsupportedNote}
      truncated={overviewQuery.data?.evidenceTruncated}
    />
  )
}

function SveltosProfileTargetEvidence({
  kind,
  namespace,
  name,
  namespaces,
  dryRun,
  target,
  onOpenResource,
}: {
  kind: string
  namespace: string
  name: string
  namespaces: string[]
  dryRun: boolean
  target: SveltosTargetDetail
  onOpenResource: (resource: SelectedResource) => void
}) {
  const alreadyLoaded = target.applied !== undefined || target.plan !== undefined
  const evidenceQuery = useSveltosTargetEvidence(kind, namespace, name, sveltosTargetParam(target.ref), {
    enabled: !alreadyLoaded,
    namespaces,
  })
  const unsupportedNote = alreadyLoaded
    ? undefined
    : formatEvidenceUnsupported(
        evidenceQuery.support,
        evidenceQuery.error,
        evidenceQuery.upgrade,
        dryRun
          ? 'this cluster runs a Radar that predates dry-run plans.'
          : 'this cluster runs a Radar that predates applied-object details.',
      )
  const resolved = evidenceQuery.target ?? target
  const renderAppliedResource = (resource: SveltosAppliedResource) => {
    if (resource.deploymentType !== 'Local') return undefined
    const label = [resource.namespace, resource.name].filter(Boolean).join('/')
    return (
      <button
        type="button"
        onClick={() => onOpenResource({
          kind: kindToPluralWithGroup(resource.kind, resource.group ?? ''),
          namespace: resource.namespace ?? '',
          name: resource.name,
          group: resource.group,
        })}
        className="text-accent-text hover:underline"
      >
        {label}
      </button>
    )
  }

  return (
    <SveltosTargetEvidence
      target={target.ref}
      dryRun={dryRun}
      rolloutPosition={resolved.rolloutPosition}
      applied={resolved.applied}
      plan={resolved.plan}
      loading={!alreadyLoaded && evidenceQuery.isLoading}
      error={unsupportedNote ? undefined : evidenceQuery.error?.message}
      unsupportedNote={unsupportedNote}
      renderAppliedResource={renderAppliedResource}
    />
  )
}

export function SveltosProfileDetail({
  kind,
  namespace,
  name,
  namespaces,
  onOpenResource,
}: {
  kind: string
  namespace: string
  name: string
  namespaces: string[]
  onOpenResource: (resource: SelectedResource) => void
}) {
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const selectedTarget = searchParams.get('target') ?? undefined
  const [tab, setTab] = useState<(typeof tabs)[number]>('Clusters')
  const [query, setQuery] = useState('')
  const [stateFilter, setStateFilter] = useState<SveltosTargetState | undefined>()
  const [limit, setLimit] = useState(DEFAULT_LIMIT)

  const expectedKind = kind === 'clusterprofiles' ? 'ClusterProfile' : 'Profile'
  const { support: pauseSupport } = useRadarFeature('sveltosProfilePause')

  const detailQuery = useSveltosProfileDetail(kind, namespace, name, {
    namespaces,
    target: selectedTarget,
    limit,
    q: query,
    state: stateFilter,
  })
  const pages = detailQuery.data?.pages
  const firstPage = pages?.[0]
  const detail = pages?.[pages.length - 1]

  // Raw object YAML/Spec is loaded lazily only when the user opens those tabs.
  const rawResource = useResource<Record<string, unknown>>(kind, namespace, name, SVELTOS_CONFIG_GROUP, {
    enabled: (tab === 'Spec' || tab === 'YAML') && Boolean(detail),
  })

  const allTargets = useMemo(() => {
    if (!pages?.length) return []
    const seen = new Set<string>()
    const merged: SveltosTargetDetail[] = []
    for (const page of pages) {
      for (const target of page.targets) {
        const key = sveltosClusterKey(target.ref)
        if (seen.has(key)) continue
        seen.add(key)
        merged.push(target)
      }
    }
    return merged
  }, [pages])

  const pinnedTarget = detail?.pinnedTarget ?? firstPage?.pinnedTarget
  const pinnedCleanup = detail?.pinnedCleanup ?? firstPage?.pinnedCleanup

  const handleLoadMore = () => {
    if (detailQuery.isPlaceholderData || detailQuery.isFetchingNextPage || !detailQuery.hasNextPage) return
    void detailQuery.fetchNextPage()
  }

  const handleQueryChange = (nextQ: string) => {
    setQuery(nextQ)
  }

  const handleStateFilterChange = (nextState: SveltosTargetState | undefined) => {
    setStateFilter(nextState)
  }

  const manager = detail?.relationships?.ownership?.manager
  const open = (ref: ResourceRef) =>
    onOpenResource({
      kind: kindToPluralWithGroup(ref.kind, ref.group ?? ''),
      namespace: ref.namespace,
      name: ref.name,
      group: ref.group,
    })

  const summariesCoverage = detail?.coverage?.clustersummaries
  const summaryCoverageNote = useMemo(() => {
    if (!detail) return undefined
    const gaps = summariesCoverage && 'gaps' in summariesCoverage ? summariesCoverage.gaps : []
    const narrowed = summariesCoverage && 'narrowedBy' in summariesCoverage ? (summariesCoverage.narrowedBy ?? []) : []
    const hasIssue = Boolean(
      detail.partial ||
      (summariesCoverage && (summariesCoverage.status !== 'complete' || gaps.length > 0 || narrowed.length > 0)),
    )
    if (!hasIssue) return undefined
    const reasons = [...new Set(gaps.map(gap => gapReasonText(gap.code)))]
    if (reasons.length > 0) {
      return `Radar couldn't read every ClusterSummary (${reasons.join('; ')}). Delivery counts may be incomplete.`
    }
    if (narrowed.includes('namespace_pin')) {
      return "Radar is pinned to a single namespace, so ClusterSummaries in other namespaces aren't read. Delivery counts may be incomplete."
    }
    if (narrowed.includes('user_access')) {
      return 'ClusterSummary reads were narrowed to namespaces your permissions allow. Delivery counts may be incomplete.'
    }
    if (narrowed.includes('namespace_collection')) {
      return 'Radar collects ClusterSummaries only in some namespaces. Delivery counts may be incomplete.'
    }
    return "Radar couldn't read every ClusterSummary. Delivery counts may be incomplete."
  }, [detail, summariesCoverage])

  const hasExtraTruncatedMetadata = Boolean(
    detail?.envelopeTruncated?.some(section => !PROFILE_FACTS_TRUNCATED_SECTIONS.has(section)),
  )

  const unsupportedFeature = detailQuery.support === 'unsupported' || isRadarFeatureUnsupported(detailQuery.error)
  const upgradeRequirement = detailQuery.error instanceof RadarFeatureUnsupportedError
    ? detailQuery.error.radarUpgrade
    : detailQuery.upgrade
  const tooLargeError = isListTooLargeError(detailQuery.error)

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-auto">
      <header className="space-y-4 border-b border-theme-border px-5 py-4">
        <PageHeader
          icon={GitBranch}
          title={name}
          description={['Sveltos', expectedKind, namespace].filter(Boolean).join(' · ')}
          onBack={() => navigate('/gitops')}
          actions={detail && pauseSupport === 'supported' ? (
            <SveltosProfilePause profile={detail} />
          ) : undefined}
        />
        {detail && (
          <>
            {manager && <ManagedByChip manager={manager} onOpen={owner => navigate(gitOpsRouteForOwner(owner))} />}
            <SveltosProfileFacts
              facts={{
                kind: detail.kind,
                specSummary: detail.specSummary,
                syncMode: detail.syncMode,
                modeNote: detail.modeNote,
                pauseState: detail.pauseState,
                reconciliationLabel: detail.reconciliationLabel,
                maxUpdate: detail.maxUpdate,
                tier: detail.tier,
                dependsOn: detail.dependsOn,
                envelopeTruncated: detail.envelopeTruncated,
              }}
              onNavigate={open}
            />
            {hasExtraTruncatedMetadata && (
              <p className="text-xs text-theme-text-tertiary">
                Some profile metadata lists were shortened to fit the response size limit.
              </p>
            )}
          </>
        )}
      </header>
      {unsupportedFeature ? (
        <div className="p-5">
          <AlertBanner
            variant="info"
            title="Sveltos profile details need a newer Radar"
            message={upgradeRequirement ? radarUpgradeNoteText(upgradeRequirement) : 'Upgrade Radar on this cluster to view Sveltos delivery details.'}
          />
        </div>
      ) : detailQuery.isLoading && !detail ? (
        <PaneLoader label="Loading profile…" className="flex-1" />
      ) : tooLargeError ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
          <AlertTriangle className="h-6 w-6 text-warning-text" aria-hidden />
          <div className="space-y-1 max-w-md">
            <h2 className="text-sm font-semibold text-theme-text-primary">Profile detail too large to show</h2>
            <p className="text-xs text-theme-text-secondary">
              {detailQuery.error?.message || 'This profile detail exceeds Radar’s response size limit. Reduce the page size or narrow filters.'}
            </p>
            {namespaces.length > 0 && (
              <p className="text-xs text-theme-text-tertiary">Scope: {namespaces.join(', ')}</p>
            )}
          </div>
          <div className="flex flex-wrap items-center justify-center gap-2">
            {limit > REDUCED_LIMIT && (
              <button
                type="button"
                onClick={() => { setLimit(REDUCED_LIMIT) }}
                className="rounded-md border border-theme-border bg-theme-elevated px-3 py-1.5 text-xs text-theme-text-primary hover:bg-theme-hover"
              >
                Load fewer targets ({REDUCED_LIMIT} per page)
              </button>
            )}
            {(query !== '' || stateFilter !== undefined) && (
              <button
                type="button"
                onClick={() => { setQuery(''); setStateFilter(undefined) }}
                className="rounded-md border border-theme-border bg-theme-elevated px-3 py-1.5 text-xs text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary"
              >
                Clear filters
              </button>
            )}
          </div>
        </div>
      ) : !detail ? (
        <div className="p-5">
          <AlertBanner
            variant="error"
            title="Could not read the Sveltos profile"
            message={detailQuery.error?.message}
          />
        </div>
      ) : (
        <>
          <nav aria-label="Profile view" className="flex shrink-0 gap-4 border-b border-theme-border px-5">
            {tabs.map(tabName => (
              <button
                key={tabName}
                type="button"
                aria-pressed={tab === tabName}
                onClick={() => setTab(tabName)}
                className={`border-b-2 px-2 py-2.5 text-sm font-medium ${
                  tab === tabName
                    ? 'border-current text-theme-text-primary'
                    : 'border-transparent text-theme-text-secondary hover:text-theme-text-primary'
                }`}
              >
                {tabName}
              </button>
            ))}
          </nav>
          <div className="min-w-0 space-y-4 p-5">
            {(tab === 'Spec' || tab === 'YAML') && (
              rawResource.isLoading ? (
                <PaneLoader label="Loading YAML…" className="h-48" />
              ) : rawResource.error || !rawResource.data ? (
                <AlertBanner
                  variant="error"
                  title="Could not read the Sveltos profile YAML"
                  message={rawResource.error?.message}
                />
              ) : (
                <CodeViewer
                  code={yaml.stringify(tab === 'Spec' ? (rawResource.data.spec ?? {}) : rawResource.data, { lineWidth: 0 })}
                  language="yaml"
                  showLineNumbers
                />
              )
            )}
            {tab === 'Clusters' && (
              <>
                <p className="text-sm font-medium text-theme-text-primary">{detail.deliveryLabel}</p>
                {summaryCoverageNote && (
                  <AlertBanner variant="warning" title="Partial ClusterSummary coverage" message={summaryCoverageNote} />
                )}
                {detail.syncMode === 'DryRun' && detail.targetCount >= 2 && (
                  <SveltosProfilePlanOverview
                    kind={kind}
                    namespace={namespace}
                    name={name}
                    namespaces={namespaces}
                  />
                )}
                <SveltosTargetList
                  targets={allTargets}
                  targetsTotal={detail.targetsTotal}
                  counts={detail.counts}
                  cleanup={detail.cleanup}
                  cleanupTotal={detail.cleanupTotal}
                  cleanupTruncated={detail.cleanupTruncated}
                  pinnedTarget={pinnedTarget}
                  pinnedCleanup={pinnedCleanup}
                  pinnedTargetMissing={detailQuery.isPlaceholderData ? undefined : detail.pinnedTargetMissing}
                  targetsNotEvaluated={detail.targetsNotEvaluated}
                  rolloutHaltedBy={detail.rolloutHaltedBy}
                  paused={detail.paused}
                  loading={detailQuery.isLoading}
                  hasMore={!detailQuery.isPlaceholderData && Boolean(detailQuery.hasNextPage)}
                  nextOffset={detailQuery.isPlaceholderData ? undefined : detail.nextOffset}
                  limit={detail.limit}
                  onLoadMore={handleLoadMore}
                  loadingMore={detailQuery.isFetchingNextPage}
                  query={query}
                  onQueryChange={handleQueryChange}
                  stateFilter={stateFilter}
                  onStateFilterChange={handleStateFilterChange}
                  renderTarget={ref => isSveltosClusterTarget(ref) ? (
                    <Link className="text-accent-text hover:underline" to={sveltosClusterLocation(ref, searchParams)}>
                      {ref.namespace}/{ref.name}
                    </Link>
                  ) : <SveltosTargetLink target={ref} onNavigate={open} />}
                  renderTargetEvidence={target => (
                    <SveltosProfileTargetEvidence
                      kind={kind}
                      namespace={namespace}
                      name={name}
                      namespaces={namespaces}
                      dryRun={detail.syncMode === 'DryRun'}
                      target={target}
                      onOpenResource={onOpenResource}
                    />
                  )}
                  renderCleanupSummary={record => (
                    <button
                      type="button"
                      onClick={() => onOpenResource({
                        kind: 'clustersummaries',
                        group: SVELTOS_CONFIG_GROUP,
                        namespace: record.summaryRef.namespace ?? '',
                        name: record.summaryRef.name,
                      })}
                      className="text-accent-text hover:underline"
                    >
                      {record.summaryRef.name}
                    </button>
                  )}
                  selected={selectedTarget}
                  onOpenDependency={(dependency, target) => {
                    const route = gitOpsRouteForKind(expectedKind, namespace, dependency, SVELTOS_CONFIG_GROUP)
                    if (route) navigate(`${route}&target=${encodeURIComponent(sveltosTargetParam(target))}`)
                  }}
                />
                <SveltosProfileWhyCluster
                  kind={kind}
                  namespace={namespace}
                  name={name}
                  namespaces={namespaces}
                />
              </>
            )}
          </div>
        </>
      )}
    </div>
  )
}

function SveltosProfileWhyCluster({
  kind,
  namespace,
  name,
  namespaces,
}: {
  kind: string
  namespace: string
  name: string
  namespaces: string[]
}) {
  const [open, setOpen] = useState(false)
  const { buttonProps, panelId } = useDisclosure(open)
  const [selectedCandidate, setSelectedCandidate] = useState<{ apiKey: string; label: string } | null>(null)
  const [filter, setFilter] = useState('')

  const targetingFeature = useRadarFeature('sveltosTargeting')
  const candidatesQuery = useSveltosProfileExplainCandidates(
    kind,
    namespace,
    name,
    { q: filter, limit: 50, namespaces },
    { enabled: open },
  )

  const candidates = useMemo(() => {
    if (candidatesQuery.isError) return []
    return (candidatesQuery.data?.explainCandidates ?? [])
      .filter(ref => isSveltosClusterTarget(ref))
      .map(ref => ({
        apiKey: sveltosTargetApiKey(ref),
        label: sveltosTargetParam(ref),
        ref,
      }))
  }, [candidatesQuery.data, candidatesQuery.isError])

  const selectedApiKey = selectedCandidate?.apiKey ?? ''
  const explainQuery = useSveltosProfileExplain(kind, namespace, name, selectedApiKey ? [selectedApiKey] : [], {
    enabled: open && Boolean(selectedApiKey) && targetingFeature.support === 'supported',
  })

  const unsupportedNote = formatEvidenceUnsupported(
    targetingFeature.support,
    candidatesQuery.error ?? explainQuery.error,
    targetingFeature.upgrade,
    'Targeting explanations need a newer Radar.',
  )
  const options = useMemo(() => {
    if (!selectedCandidate) return candidates
    if (candidates.some(item => item.apiKey === selectedCandidate.apiKey)) return candidates
    return [selectedCandidate, ...candidates]
  }, [candidates, selectedCandidate])
  const candidatesTotal = candidatesQuery.data?.explainCandidatesTotal ?? candidates.length
  const candidatesTruncated = Boolean(candidatesQuery.data?.explainCandidatesTruncated) || candidatesTotal > candidates.length
  const showFilter = candidatesTruncated || candidatesTotal > 50 || filter !== ''
  const isFiltering = candidatesQuery.isFetching && candidatesQuery.isPlaceholderData
  const regCoverage = candidatesQuery.data?.coverage?.sveltosclusters
  const capiCoverage = candidatesQuery.data?.coverage?.clusters
  const coverageNotice =
    resourceCoverageNotice(regCoverage, 'cluster registrations') ??
    resourceNarrowedNotice(regCoverage) ??
    resourceCoverageNotice(capiCoverage, 'Cluster API clusters') ??
    resourceNarrowedNotice(capiCoverage)
  const explanation = explainQuery.data?.targeting?.[0]

  return (
    <section className="space-y-2">
      <button
        {...buttonProps}
        type="button"
        onClick={() => setOpen(value => !value)}
        className="inline-flex items-center gap-1.5 text-sm font-medium text-theme-text-primary"
      >
        <CollapseChevron open={open} className="h-4 w-4" />
        Why isn’t a cluster targeted?
      </button>
      <Collapse open={open} id={panelId} unmountOnExit>
        <div className="space-y-2">
          {unsupportedNote ? (
            <p role="status" className="text-xs text-theme-text-secondary">
              {unsupportedNote}
            </p>
          ) : targetingFeature.support === 'unknown' ? (
            <PaneLoader label="Checking Radar support…" />
          ) : candidatesQuery.isLoading && !candidatesQuery.data ? (
            <PaneLoader label="Loading cluster registrations…" />
          ) : candidatesQuery.isError ? (
            <p role="status" className="text-xs text-theme-text-secondary">
              Radar couldn’t read cluster registrations.
            </p>
          ) : (
            <>
              {coverageNotice && (
                <p role="status" className="text-xs text-theme-text-secondary">
                  {coverageNotice}
                </p>
              )}
              {candidates.length === 0 && !filter.trim() && !selectedCandidate && !candidatesQuery.isPlaceholderData ? (
                <p className="text-xs text-theme-text-secondary">
                  No readable cluster registrations outside Sveltos’ recorded targets.
                </p>
              ) : (
                <div className="flex flex-wrap items-center gap-2">
                  {showFilter && (
                    <input
                      type="search"
                      aria-label="Filter cluster registrations"
                      placeholder="Filter clusters…"
                      value={filter}
                      onChange={event => setFilter(event.target.value)}
                      className="w-48 rounded border border-theme-border bg-theme-base px-2 py-1 text-xs text-theme-text-primary placeholder:text-theme-text-tertiary"
                    />
                  )}
                  <select
                    aria-label="Cluster to explain"
                    value={selectedApiKey}
                    onChange={event => {
                      const nextKey = event.target.value
                      if (!nextKey) {
                        setSelectedCandidate(null)
                        return
                      }
                      const picked = options.find(item => item.apiKey === nextKey)
                      setSelectedCandidate(picked ? { apiKey: picked.apiKey, label: picked.label } : { apiKey: nextKey, label: nextKey })
                    }}
                    className="max-w-full rounded border border-theme-border bg-theme-base px-2 py-1 text-xs text-theme-text-primary"
                  >
                    <option value="">Choose a cluster</option>
                    {options.map(({ apiKey, label }) => (
                      <option key={apiKey} value={apiKey}>
                        {label}
                      </option>
                    ))}
                  </select>
                  {isFiltering && (
                    <span className="text-xs text-theme-text-secondary">Filtering…</span>
                  )}
                  {!isFiltering && candidatesTruncated && (
                    <span className="text-xs text-theme-text-secondary">Filter to find more clusters.</span>
                  )}
                  {!isFiltering && candidates.length === 0 && filter.trim() && (
                    <span className="text-xs text-theme-text-secondary">No clusters match the filter.</span>
                  )}
                </div>
              )}
              {selectedApiKey &&
                (explainQuery.isLoading ? (
                  <PaneLoader label="Checking targeting evidence…" />
                ) : explainQuery.error ? (
                  <p role="status" className="text-xs text-theme-text-secondary">
                    {explainQuery.error.message || 'Radar couldn’t explain targeting for this cluster.'}
                  </p>
                ) : (
                  explanation && <SveltosTargetingEvidence explanation={explanation} />
                ))}
            </>
          )}
        </div>
      </Collapse>
    </section>
  )
}
