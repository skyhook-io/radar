import { useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { AlertTriangle, GitBranch } from 'lucide-react'
import yaml from 'yaml'
import {
  ManagedByChip,
  PageHeader,
  PaneLoader,
  SVELTOS_CONFIG_GROUP,
  SveltosTargetList,
  gitOpsRouteForKind,
  gitOpsRouteForOwner,
  kindToPluralWithGroup,
  radarUpgradeNoteText,
  sveltosClusterKey,
  sveltosTargetParam,
  type SelectedResource,
  type SveltosTargetDetail,
  type SveltosTargetState,
} from '@skyhook-io/k8s-ui'
import { SveltosProfileFacts, SveltosTargetLink } from '@skyhook-io/k8s-ui/components/resources/renderers/SveltosRenderers'
import { AlertBanner } from '@skyhook-io/k8s-ui/components/ui/drawer-components'
import type { ResourceRef } from '@skyhook-io/k8s-ui/types/core'
import { gapReasonText } from '@skyhook-io/k8s-ui/utils/read-actions'
import { isListTooLargeError, useResource } from '../../api/client'
import { isRadarFeatureUnsupported, RadarFeatureUnsupportedError } from '../../api/radarFeatures'
import { useSveltosProfileDetail } from '../../api/sveltos'
import { CodeViewer } from '../ui/CodeViewer'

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
  const [offset, setOffset] = useState(0)
  const [limit, setLimit] = useState(DEFAULT_LIMIT)

  const expectedKind = kind === 'clusterprofiles' ? 'ClusterProfile' : 'Profile'
  const filterKey = JSON.stringify([kind, namespace, name, namespaces.join(','), selectedTarget ?? '', query.trim(), stateFilter ?? '', limit])
  const [accumulated, setAccumulated] = useState<{ key: string; pages: Map<number, SveltosTargetDetail[]> }>(() => ({
    key: filterKey,
    pages: new Map(),
  }))
  if (accumulated.key !== filterKey) {
    setAccumulated({ key: filterKey, pages: new Map() })
    if (offset !== 0) setOffset(0)
  }

  const detailQuery = useSveltosProfileDetail(kind, namespace, name, {
    namespaces,
    target: selectedTarget,
    offset,
    limit,
    q: query,
    state: stateFilter,
  })
  const detail = detailQuery.data

  // Raw object YAML/Spec is loaded lazily only when the user opens those tabs.
  const rawResource = useResource<Record<string, unknown>>(kind, namespace, name, SVELTOS_CONFIG_GROUP, {
    enabled: (tab === 'Spec' || tab === 'YAML') && Boolean(detail),
  })

  const allTargets = useMemo(() => {
    if (!detail) return []
    const pages = new Map<number, SveltosTargetDetail[]>(accumulated.key === filterKey ? accumulated.pages : [])
    pages.set(detail.offset, detail.targets)
    const orderedOffsets = [...pages.keys()].sort((a, b) => a - b)
    const seen = new Set<string>()
    const merged: SveltosTargetDetail[] = []
    for (const pageOffset of orderedOffsets) {
      for (const target of pages.get(pageOffset) ?? []) {
        const key = sveltosClusterKey(target.ref)
        if (seen.has(key)) continue
        seen.add(key)
        merged.push(target)
      }
    }
    return merged
  }, [accumulated, detail, filterKey])

  const handleLoadMore = (nextOffset: number) => {
    if (detail) {
      setAccumulated(prev => {
        const nextPages = new Map(prev.key === filterKey ? prev.pages : [])
        nextPages.set(detail.offset, detail.targets)
        return { key: filterKey, pages: nextPages }
      })
    }
    setOffset(nextOffset)
  }

  const handleQueryChange = (nextQ: string) => {
    setQuery(nextQ)
    setOffset(0)
  }

  const handleStateFilterChange = (nextState: SveltosTargetState | undefined) => {
    setStateFilter(nextState)
    setOffset(0)
  }

  const manager = detail?.relationships?.ownership?.manager
  const open = (ref: ResourceRef) =>
    onOpenResource({
      kind: kindToPluralWithGroup(ref.kind, ref.group ?? ''),
      namespace: ref.namespace,
      name: ref.name,
      group: ref.group,
    })

  const summariesCoverage = detail?.coverage?.[`${SVELTOS_CONFIG_GROUP}/clustersummaries`]
  const summaryCoverageNote = useMemo(() => {
    if (!summariesCoverage) return undefined
    const gaps = 'gaps' in summariesCoverage ? summariesCoverage.gaps : []
    const hasIssue = summariesCoverage.status !== 'complete' || gaps.length > 0
    if (!hasIssue) return undefined
    const reasons = [...new Set(gaps.map(gap => gapReasonText(gap.code)))]
    return reasons.length > 0
      ? `Radar couldn't read every ClusterSummary (${reasons.join('; ')}). Delivery counts may be incomplete.`
      : "Radar couldn't read every ClusterSummary. Delivery counts may be incomplete."
  }, [summariesCoverage])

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
                onClick={() => { setLimit(REDUCED_LIMIT); setOffset(0) }}
                className="rounded-md border border-theme-border bg-theme-elevated px-3 py-1.5 text-xs text-theme-text-primary hover:bg-theme-hover"
              >
                Load fewer targets ({REDUCED_LIMIT} per page)
              </button>
            )}
            {(query !== '' || stateFilter !== undefined) && (
              <button
                type="button"
                onClick={() => { setQuery(''); setStateFilter(undefined); setOffset(0) }}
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
                <SveltosTargetList
                  targets={allTargets}
                  targetsTotal={detail.targetsTotal}
                  counts={detail.counts}
                  cleanup={detail.cleanup}
                  cleanupTotal={detail.cleanupTotal}
                  cleanupTruncated={detail.cleanupTruncated}
                  pinnedTarget={detail.pinnedTarget}
                  pinnedCleanup={detail.pinnedCleanup}
                  pinnedTargetMissing={detail.pinnedTargetMissing}
                  targetsNotEvaluated={detail.targetsNotEvaluated}
                  paused={detail.paused}
                  loading={detailQuery.isLoading}
                  hasMore={detail.hasMore}
                  nextOffset={detail.nextOffset}
                  limit={detail.limit}
                  onLoadMore={handleLoadMore}
                  loadingMore={detailQuery.isFetching && offset > 0}
                  query={query}
                  onQueryChange={handleQueryChange}
                  stateFilter={stateFilter}
                  onStateFilterChange={handleStateFilterChange}
                  renderTarget={ref => <SveltosTargetLink target={ref} onNavigate={open} />}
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
              </>
            )}
          </div>
        </>
      )}
    </div>
  )
}
