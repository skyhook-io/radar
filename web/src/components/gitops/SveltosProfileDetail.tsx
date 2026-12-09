import { useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import {
  SVELTOS_CONFIG_GROUP,
  SveltosProfileDetailView,
  kindToPluralWithGroup,
  radarUpgradeNoteText,
  sveltosClusterKey,
  sveltosTargetParam,
  type RadarUpgradeRequirement,
  type SelectedResource,
  type SveltosClusterRef,
  type SveltosHostAdapter,
  type SveltosTargetDetail,
  type SveltosTargetState,
} from '@skyhook-io/k8s-ui'
import { resourceCoverageNotice, resourceNarrowedNotice } from '@skyhook-io/k8s-ui/utils/resource-coverage'
import { isListTooLargeError, useGitOpsActionCapabilities, useRadarFeature, useResource } from '../../api/client'
import { isRadarFeatureUnsupported, RadarFeatureUnsupportedError } from '../../api/radarFeatures'
import {
  useSveltosPlanOverview,
  useSveltosProfileDetail,
  useSveltosProfileExplain,
  useSveltosProfileExplainCandidates,
  useSveltosTargetEvidence,
} from '../../api/sveltos'
import { useOptionalTheme } from '../../context/ThemeContext'
import { withCrossViewParams } from '../../utils/navigation'
import { SveltosProfilePause } from './SveltosProfilePause'
import { useGitOpsDetailNav } from './gitops-navigation'

const DEFAULT_LIMIT = 50

function formatUnsupportedNote(
  support: string,
  error: unknown,
  upgrade: RadarUpgradeRequirement | null | undefined,
  fallback: string,
): string | undefined {
  if (support !== 'unsupported' && !isRadarFeatureUnsupported(error)) return undefined
  const req = error instanceof RadarFeatureUnsupportedError ? error.radarUpgrade : upgrade
  return req ? radarUpgradeNoteText(req) : fallback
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
  const [searchParams, setSearchParams] = useSearchParams()
  const theme = useOptionalTheme()
  const { detailLink, openOwner } = useGitOpsDetailNav()
  const selectedTarget = searchParams.get('target') ?? undefined
  const [query, setQuery] = useState('')
  const [stateFilter, setStateFilter] = useState<SveltosTargetState | undefined>()
  const [limit, setLimit] = useState(DEFAULT_LIMIT)

  const { support: sveltosSupport } = useRadarFeature('sveltos')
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

  const {
    permissions: actionPermissions,
    disabledReasons: actionDisabledReasons,
    permissionCheckUnavailable,
  } = useGitOpsActionCapabilities(
    kind,
    SVELTOS_CONFIG_GROUP,
    namespace,
    name,
    sveltosSupport === 'supported' && Boolean(detail),
  )

  const pauseActionKey = detail?.pauseAnnotationPresent ? 'resume' : 'pause'
  const pauseDisabledReason = actionDisabledReasons[pauseActionKey]
  const deniedPermissions = useMemo(
    () =>
      Object.values(actionPermissions ?? {})
        .filter(permission => !permission.unsupported && permission.allowed === false)
        .flatMap(permission => permission.denied ?? []),
    [actionPermissions],
  )

  const allTargets = useMemo(() => {
    if (!pages?.length) return []
    const seen = new Set<string>()
    const merged: SveltosTargetDetail[] = []
    for (const page of pages) {
      for (const target of page.targets.items) {
        const key = sveltosClusterKey(target.ref)
        if (seen.has(key)) continue
        seen.add(key)
        merged.push(target)
      }
    }
    return merged
  }, [pages])

  const backHref = withCrossViewParams('/gitops', searchParams.toString())

  const adapter: SveltosHostAdapter = {
    backHref,
    onNavigateBack: () => navigate(backHref),
    codeTheme: theme,
    onOpenResource,
    onOpenOwner: openOwner,
    resolveDetailLink: detailLink,
    pauseAction: sveltosSupport === 'supported'
      ? {
          renderControl: profile => (
            <SveltosProfilePause profile={profile} disabledReason={pauseDisabledReason} onOpenOwner={openOwner} />
          ),
          disabledReason: pauseDisabledReason,
          deniedPermissions,
          permissionCheckUnavailable,
        }
      : undefined,
    resolveResourceLink: resource => {
      if (resource.deploymentType !== 'Local') return undefined
      return {
        onClick: () =>
          onOpenResource({
            kind: kindToPluralWithGroup(resource.kind, resource.group ?? ''),
            namespace: resource.namespace ?? '',
            name: resource.name,
            group: resource.group,
          }),
      }
    },
    loadRawYaml: enabled => {
      const rawResource = useResource<Record<string, unknown>>(kind, namespace, name, SVELTOS_CONFIG_GROUP, { enabled })
      return {
        data: rawResource.data,
        loading: rawResource.isLoading,
        error: rawResource.error?.message,
      }
    },
    usePlanOverview: enabled => {
      const overviewQuery = useSveltosPlanOverview(kind, namespace, name, { enabled, namespaces })
      const unsupportedNote = formatUnsupportedNote(
        overviewQuery.support,
        overviewQuery.error,
        overviewQuery.upgrade,
        'this cluster runs a Radar that predates dry-run plans.',
      )
      return {
        groups: overviewQuery.data?.planOverview,
        omittedGroups: overviewQuery.data?.planOverviewOmittedGroups,
        unavailableCount: overviewQuery.data?.planUnavailableCount,
        truncated: overviewQuery.data?.evidenceTruncated,
        loading: overviewQuery.isLoading,
        error: overviewQuery.error?.message,
        support: overviewQuery.support,
        unsupportedNote,
      }
    },
    useTargetEvidence: (profile, target, { enabled, dryRun }) => {
      const evidenceQuery = useSveltosTargetEvidence(profile.kind, profile.namespace, profile.name, sveltosTargetParam(target), {
        enabled,
        namespaces,
      })
      const unsupportedNote = formatUnsupportedNote(
        evidenceQuery.support,
        evidenceQuery.error,
        evidenceQuery.upgrade,
        dryRun
          ? 'this cluster runs a Radar that predates dry-run plans.'
          : 'this cluster runs a Radar that predates applied-object details.',
      )
      return {
        target: evidenceQuery.target,
        loading: evidenceQuery.isLoading,
        error: evidenceQuery.error?.message,
        unsupportedNote,
      }
    },
    targetingAdapter: {
      useProfileCandidates: (filter, enabled) => {
        const targetingFeature = useRadarFeature('sveltos')
        const candidatesQuery = useSveltosProfileExplainCandidates(
          kind,
          namespace,
          name,
          { q: filter, limit: 50, namespaces },
          { enabled },
        )
        const regCoverage = candidatesQuery.data?.coverage?.sveltosclusters
        const capiCoverage = candidatesQuery.data?.coverage?.clusters
        const coverageNotice =
          resourceCoverageNotice(regCoverage, 'cluster registrations') ??
          resourceNarrowedNotice(regCoverage) ??
          resourceCoverageNotice(capiCoverage, 'Cluster API clusters') ??
          resourceNarrowedNotice(capiCoverage)
        const candidates = candidatesQuery.data?.explainCandidates ?? []
        return {
          candidates,
          total: candidatesQuery.data?.explainCandidatesTotal ?? candidates.length,
          truncated: candidatesQuery.data?.explainCandidatesTruncated,
          coverageNotice,
          loading: candidatesQuery.isLoading && !candidatesQuery.data,
          filtering: candidatesQuery.isFetching && candidatesQuery.isPlaceholderData,
          error: candidatesQuery.isError ? (candidatesQuery.error?.message ?? 'Error') : undefined,
          support: targetingFeature.support,
          unsupportedNote: formatUnsupportedNote(
            targetingFeature.support,
            candidatesQuery.error,
            targetingFeature.upgrade,
            'Targeting explanations need a newer Radar.',
          ),
        }
      },
      useExplainTarget: (profile, targetApiKey, enabled) => {
        const targetingFeature = useRadarFeature('sveltos')
        const explainQuery = useSveltosProfileExplain(profile.kind, profile.namespace, profile.name, targetApiKey ? [targetApiKey] : [], {
          enabled: enabled && targetingFeature.support === 'supported',
        })
        return {
          explanation: explainQuery.data?.targeting?.[0],
          loading: explainQuery.isLoading,
          error: explainQuery.error?.message,
          support: targetingFeature.support,
          unsupportedNote: formatUnsupportedNote(
            targetingFeature.support,
            explainQuery.error,
            targetingFeature.upgrade,
            'Targeting explanations need a newer Radar.',
          ),
        }
      },
    },
  }

  const unsupportedNote = formatUnsupportedNote(
    detailQuery.support,
    detailQuery.error,
    detailQuery.upgrade,
    'Upgrade Radar on this cluster to view Sveltos delivery details.',
  )

  return (
    <SveltosProfileDetailView
      kind={kind}
      namespace={namespace}
      name={name}
      namespaces={namespaces}
      detail={detail}
      targets={allTargets}
      cleanup={detailQuery.cleanupItems ?? detail?.cleanup}
      cleanupHasMore={detailQuery.cleanupHasMore}
      cleanupPageReset={detailQuery.cleanupPageReset}
      onLoadMoreCleanup={detailQuery.loadMoreCleanup}
      loadingMoreCleanup={detailQuery.loadingMoreCleanup}
      removalPreviews={detailQuery.removalPreviewItems ?? detail?.removalPreviews}
      removalPreviewsHasMore={detailQuery.removalPreviewsHasMore}
      removalPreviewsPageReset={detailQuery.removalPreviewsPageReset}
      onLoadMoreRemovalPreviews={detailQuery.loadMoreRemovalPreviews}
      loadingMoreRemovalPreviews={detailQuery.loadingMoreRemovalPreviews}
      selectedTarget={selectedTarget}
      selectedTargetEnvelope={detail?.selectedTarget ?? firstPage?.selectedTarget}
      onSelectTarget={(ref: SveltosClusterRef) => {
        const next = new URLSearchParams(searchParams)
        next.set('target', sveltosTargetParam(ref))
        setSearchParams(next)
      }}
      loading={detailQuery.isLoading}
      isPlaceholderData={detailQuery.isPlaceholderData}
      error={detailQuery.error?.message}
      unsupportedNote={unsupportedNote}
      tooLarge={isListTooLargeError(detailQuery.error)}
      tooLargeMessage={detailQuery.error?.message}
      limit={limit}
      onReduceLimit={setLimit}
      hasMore={Boolean(detailQuery.hasNextPage)}
      onLoadMore={() => {
        if (detailQuery.isPlaceholderData || detailQuery.isFetchingNextPage || !detailQuery.hasNextPage) return
        void detailQuery.fetchNextPage()
      }}
      loadingMore={detailQuery.isFetchingNextPage}
      pageReset={detailQuery.pageReset}
      pageResetPaused={detailQuery.pageResetPaused}
      onReloadPages={detailQuery.reloadPages}
      query={query}
      onQueryChange={setQuery}
      stateFilter={stateFilter}
      onStateFilterChange={setStateFilter}
      adapter={adapter}
    />
  )
}
