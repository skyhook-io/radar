import { useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import {
  SVELTOS_CONFIG_GROUP,
  SveltosProfileDetailView,
  kindToPluralWithGroup,
  radarUpgradeNoteText,
  sveltosTargetParam,
  type RadarUpgradeRequirement,
  type SelectedResource,
  type SveltosClusterRef,
  type SveltosProfileDetailHost,
  type SveltosTargetState,
} from '@skyhook-io/k8s-ui'
import { resourceCoverageNotice, resourceNarrowedNotice } from '@skyhook-io/k8s-ui/utils/resource-coverage'
import { isListTooLargeError, useGitOpsActionCapabilities, useResource } from '../../api/client'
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
import { SveltosProfilePause, sveltosPauseOutcomeMessage } from './SveltosProfilePause'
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
  const { detailLink, navigateToDetail, openOwner } = useGitOpsDetailNav()
  const selectedTarget = searchParams.get('target') ?? undefined
  const [query, setQuery] = useState('')
  const [stateFilter, setStateFilter] = useState<SveltosTargetState | undefined>()
  const [limit, setLimit] = useState(DEFAULT_LIMIT)

  const detailQuery = useSveltosProfileDetail(kind, namespace, name, {
    namespaces,
    target: selectedTarget,
    limit,
    q: query,
    state: stateFilter,
  })
  const detail = detailQuery.detail
  const sveltosSupport = detailQuery.support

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

  const backHref = withCrossViewParams('/gitops', searchParams.toString())

  const host: SveltosProfileDetailHost = {
    backHref,
    onNavigateBack: () => navigate(backHref),
    codeTheme: theme,
    onOpenResource,
    onOpenOwner: openOwner,
    resolveDetailLink: detailLink,
    onNavigateDetail: navigateToDetail,
    pauseAction: sveltosSupport === 'supported'
      ? {
          renderControl: profile => (
            <SveltosProfilePause
              profile={profile}
              disabledReason={pauseDisabledReason}
              skipProfileRefetch
              skipOverviewRefetch
              onWritten={result => {
                void detailQuery.refreshAfterWrite({
                  outcomeMessage: sveltosPauseOutcomeMessage(result.pauseAnnotationPresent, result.outcome),
                })
              }}
              onOpenOwner={openOwner}
            />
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
    useProfileCandidates: (filter, enabled) => {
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
        support: candidatesQuery.support,
        unsupportedNote: formatUnsupportedNote(
          candidatesQuery.support,
          candidatesQuery.error,
          candidatesQuery.upgrade,
          'Targeting explanations need a newer Radar.',
        ),
      }
    },
    useExplainTarget: (profile, targetApiKey, enabled) => {
      const explainQuery = useSveltosProfileExplain(profile.kind, profile.namespace, profile.name, targetApiKey ? [targetApiKey] : [], {
        enabled,
      })
      return {
        explanation: explainQuery.data?.targeting?.[0],
        loading: explainQuery.isLoading,
        error: explainQuery.error?.message,
        support: explainQuery.support,
        unsupportedNote: formatUnsupportedNote(
          explainQuery.support,
          explainQuery.error,
          explainQuery.upgrade,
          'Targeting explanations need a newer Radar.',
        ),
      }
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
      targets={detailQuery.targets}
      targetsTotal={detailQuery.targetsTotal}
      selectedTarget={selectedTarget}
      selectedTargetEnvelope={detail?.selectedTarget}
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
      hasMore={detailQuery.hasNextPage}
      onLoadMore={() => {
        void detailQuery.fetchNextPage()
      }}
      loadingMore={detailQuery.isFetchingNextPage}
      pageReset={detailQuery.pageReset}
      loadMoreError={detailQuery.loadMoreError?.message}
      removalPreviews={detailQuery.removalPreviews}
      removalPreviewsTotal={detailQuery.removalPreviewsTotal}
      removalPreviewsTruncated={detailQuery.removalPreviewsTruncated}
      removalPreviewsHasMore={detailQuery.hasMoreRemovalPreviews}
      onLoadMoreRemovalPreviews={() => {
        void detailQuery.fetchMoreRemovalPreviews()
      }}
      loadingMoreRemovalPreviews={detailQuery.isFetchingMoreRemovalPreviews}
      removalPreviewsLoadMoreError={detailQuery.removalPreviewsLoadMoreError?.message}
      writeRefreshNotice={detailQuery.writeRefreshFailure ? {
        ...detailQuery.writeRefreshFailure,
        onReload: () => { void detailQuery.reloadPages() },
      } : undefined}
      query={query}
      onQueryChange={setQuery}
      stateFilter={stateFilter}
      onStateFilterChange={setStateFilter}
      host={host}
    />
  )
}
