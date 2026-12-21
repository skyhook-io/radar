import { useEffect, useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import {
  sveltosPauseOutcomeMessage,
  SVELTOS_CONFIG_GROUP,
  SVELTOS_REDUCED_TARGET_LIMIT,
  SveltosProfileDetailView,
  formatSveltosTargetParam,
  type SelectedResource,
  type SveltosProfileDetailHost,
} from '@skyhook-io/k8s-ui'
import type { SveltosRef, SveltosTargetState } from '@skyhook-io/k8s-ui/types/sveltos'
import { isForbiddenError, isListTooLargeError, isNotFoundError, useGitOpsActionCapabilities, useResource } from '../../api/client'
import {
  useSveltosPlanOverview,
  useSveltosProfileDetail,
  useSveltosProfileExplainCandidates,
} from '../../api/sveltos'
import { useOptionalTheme } from '../../context/ThemeContext'
import { withCrossViewParams } from '../../utils/navigation'
import { SveltosProfilePause } from './SveltosProfilePause'
import { useGitOpsDetailNav } from './gitops-navigation'
import { sveltosDetailHost, sveltosReadError, sveltosReadRetry } from './sveltos-detail-host'
import { sveltosUpgradeNote } from './SveltosUpgradeNote'

const DEFAULT_LIMIT = 50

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
  const profileName = [namespace, name].filter(Boolean).join('/')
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
  const reduceLimit = limit > SVELTOS_REDUCED_TARGET_LIMIT &&
    isListTooLargeError(detailQuery.error ?? detailQuery.loadMoreError)
  useEffect(() => {
    if (reduceLimit) setLimit(SVELTOS_REDUCED_TARGET_LIMIT)
  }, [reduceLimit])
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
    ...sveltosDetailHost(onOpenResource, namespaces),
    onNavigateBack: () => navigate(backHref),
    codeTheme: theme,
    onOpenResource,
    onOpenOwner: openOwner,
    resolveDetailLink: detailLink,
    pauseAction: sveltosSupport === 'supported'
      ? {
          renderControl: profile => (
            <SveltosProfilePause
              profile={profile}
              disabledReason={pauseDisabledReason}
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
    useRawYaml: enabled => {
      const rawResource = useResource<Record<string, unknown>>(kind, namespace, name, SVELTOS_CONFIG_GROUP, { enabled })
      return {
        data: rawResource.data,
        loading: rawResource.isLoading,
        error: sveltosReadError(rawResource.error, `YAML for Sveltos profile ${profileName}`),
        onRetry: sveltosReadRetry(rawResource.error, rawResource.refetch),
      }
    },
    usePlanOverview: enabled => {
      const overviewQuery = useSveltosPlanOverview(kind, namespace, name, { enabled, namespaces })
      return {
        data: overviewQuery.data,
        loading: overviewQuery.isLoading,
        error: sveltosReadError(overviewQuery.error, 'Dry-run plan'),
        onRetry: sveltosReadRetry(overviewQuery.error, overviewQuery.refetch),
      }
    },
    useProfileCandidates: (filter, enabled) => {
      const candidatesQuery = useSveltosProfileExplainCandidates(
        kind,
        namespace,
        name,
        { q: filter, namespaces },
        { enabled },
      )
      return {
        data: candidatesQuery.data,
        loading: candidatesQuery.isLoading && !candidatesQuery.data,
        filtering: candidatesQuery.isFetching && candidatesQuery.isPlaceholderData,
        error: sveltosReadError(candidatesQuery.error, 'Cluster registrations'),
        onRetry: sveltosReadRetry(candidatesQuery.error, candidatesQuery.refetch),
      }
    },
  }

  const unsupportedNote = sveltosUpgradeNote(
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
      initialConfig={searchParams.get('tab') === 'config'}
      selectedTarget={selectedTarget}
      onSelectTarget={(ref: SveltosRef) => {
        const next = new URLSearchParams(searchParams)
        next.set('target', formatSveltosTargetParam(ref))
        setSearchParams(next)
      }}
      loading={detailQuery.isLoading || reduceLimit}
      isPlaceholderData={detailQuery.isPlaceholderData}
      error={sveltosReadError(detailQuery.error, `Sveltos profile ${profileName}`)}
      readErrorTitle={isNotFoundError(detailQuery.error) ? 'Profile not found'
        : isForbiddenError(detailQuery.error) ? 'Access denied' : 'Profile temporarily unavailable'}
      onReadRetry={sveltosReadRetry(detailQuery.error, detailQuery.refetch)}
      refreshError={detailQuery.error ? {
        message: sveltosReadError(detailQuery.error, `Sveltos profile ${profileName}`) ?? 'Read unavailable',
        lastUpdatedAt: detailQuery.dataUpdatedAt,
        onRetry: sveltosReadRetry(detailQuery.error, detailQuery.refetch),
      } : undefined}
      unsupportedNote={unsupportedNote}
      tooLarge={isListTooLargeError(detailQuery.error)}
      limit={limit}
      hasMore={detailQuery.hasNextPage}
      onLoadMore={() => {
        void detailQuery.fetchNextPage()
      }}
      loadingMore={detailQuery.isFetchingNextPage}
      pageReset={detailQuery.pageReset}
      loadMoreError={sveltosReadError(detailQuery.loadMoreError, 'Target list')}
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
