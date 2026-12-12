import { useMemo } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import {
  SveltosClusterDetailView,
  kindToPluralWithGroup,
  sveltosClusterType,
  sveltosTargetUrlParam,
  type ResourceCoverage,
  type SelectedResource,
  type SveltosClusterDetailHost,
  type SveltosRef,
  type SveltosClusterProfileRow,
} from '@skyhook-io/k8s-ui'
import { isListTooLargeError, useResource } from '../../api/client'
import {
  useSveltosClusterApplied,
  useSveltosClusterDetail,
  useSveltosClusterNonTargeting,
  useSveltosProfileExplain,
  useSveltosTargetEvidence,
} from '../../api/sveltos'
import { useOptionalTheme } from '../../context/ThemeContext'
import { withCrossViewParams } from '../../utils/navigation'
import { sveltosClustersLocation, useGitOpsDetailNav } from './gitops-navigation'
import { sveltosUpgradeNote } from './SveltosUpgradeNote'

function hasCoverageGap(cov: ResourceCoverage | undefined): boolean {
  if (!cov) return false
  if (cov.status !== 'complete') return true
  if ('gaps' in cov && cov.gaps.length > 0) return true
  if ('narrowedBy' in cov && (cov.narrowedBy?.length ?? 0) > 0) return true
  return false
}

export function SveltosClusterDetail({
  target,
  onOpenResource,
}: {
  target: SveltosRef
  onOpenResource?: (resource: SelectedResource) => void
}) {
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const theme = useOptionalTheme()
  const { detailLink, navigateToDetail } = useGitOpsDetailNav()
  const { namespace = '', name } = target
  const capi = target.kind === 'Cluster'
  const clusterType = sveltosClusterType(target)

  const detailQuery = useSveltosClusterDetail(clusterType, namespace, name)
  const backHref = withCrossViewParams('/gitops', searchParams.toString())
  const clustersBackHref = sveltosClustersLocation(searchParams)

  const host: SveltosClusterDetailHost = {
    backHref,
    onNavigateBack: () => navigate(backHref),
    clustersBackHref,
    onNavigateClustersBack: () => navigate(clustersBackHref),
    codeTheme: theme,
    onOpenResource,
    resolveDetailLink: detailLink,
    onNavigateDetail: navigateToDetail,
    resolveResourceLink: resource => {
      const { kind } = resource.ref
      if (!kind || !onOpenResource || resource.deploymentType !== 'Local') return undefined
      return {
        onClick: () =>
          onOpenResource({
            kind: kindToPluralWithGroup(kind, resource.ref.group),
            namespace: resource.ref.namespace ?? '',
            name: resource.ref.name,
            group: resource.ref.group,
          }),
      }
    },
    loadRawYaml: enabled => {
      const rawResource = useResource<Record<string, unknown>>(
        capi ? 'clusters' : 'sveltosclusters',
        namespace,
        name,
        target.group,
        { enabled },
      )
      return {
        data: rawResource.data,
        loading: rawResource.isLoading,
        error: rawResource.error?.message,
      }
    },
    useClusterApplied: enabled => {
      const appliedQuery = useSveltosClusterApplied(clusterType, namespace, name, { enabled })
      return {
        data: appliedQuery.data,
        loading: appliedQuery.isLoading,
        error: appliedQuery.error?.message,
        support: appliedQuery.support,
        unsupportedNote: sveltosUpgradeNote(
          appliedQuery.support,
          appliedQuery.error,
          appliedQuery.upgrade,
          'Upgrade Radar on this cluster to view applied Sveltos objects.',
        ),
      }
    },
    useTargetEvidence: (profile, targetRef, { enabled, dryRun }) => {
      const evidenceQuery = useSveltosTargetEvidence(profile.kind, profile.namespace, profile.name, sveltosTargetUrlParam(targetRef), {
        enabled,
      })
      return {
        target: evidenceQuery.target,
        loading: evidenceQuery.isLoading,
        error: evidenceQuery.error?.message,
        unsupportedNote: sveltosUpgradeNote(
          evidenceQuery.support,
          evidenceQuery.error,
          evidenceQuery.upgrade,
          dryRun
            ? 'this cluster runs a Radar that predates dry-run plans.'
            : 'this cluster runs a Radar that predates applied-object details.',
        ),
      }
    },
    useExplainTarget: (profile, targetApiKey, enabled) => {
      const explainQuery = useSveltosProfileExplain(profile.kind, profile.namespace, profile.name, [targetApiKey], {
        enabled,
      })
      return {
        explanation: explainQuery.data?.targeting?.items[0],
        loading: explainQuery.isLoading,
        error: explainQuery.error?.message,
        support: explainQuery.support,
        unsupportedNote: sveltosUpgradeNote(
          explainQuery.support,
          explainQuery.error,
          explainQuery.upgrade,
          'Targeting explanations need a newer Radar.',
        ),
      }
    },
    useClusterNonTargeting: (query, enabled) => {
      const nonTargetingQuery = useSveltosClusterNonTargeting(clusterType, namespace, name, { q: query }, { enabled })
      const pages = nonTargetingQuery.data?.pages
      const lastPage = pages?.[pages.length - 1]
      const items = useMemo(() => {
        if (!pages?.length) return []
        const seen = new Set<string>()
        const merged: SveltosClusterProfileRow[] = []
        for (const page of pages) {
          for (const item of page.nonTargeting?.items ?? []) {
            const key = `${item.profile.kind}/${item.profile.namespace}/${item.profile.name}`
            if (seen.has(key)) continue
            seen.add(key)
            merged.push(item)
          }
        }
        return merged
      }, [pages])
      const setGaps = useMemo(() => {
        const cov = lastPage?.coverage ?? {}
        return [
          hasCoverageGap(cov.clustersets) && 'ClusterSets',
          hasCoverageGap(cov.sets) && `Sets in ${namespace}`,
        ].filter(Boolean) as string[]
      }, [lastPage?.coverage])

      return {
        items,
        total: lastPage?.nonTargeting?.total ?? items.length,
        loaded: lastPage !== undefined,
        limit: 50,
        nextOffset: lastPage?.nonTargeting?.nextCursor === undefined ? undefined : Number(lastPage.nonTargeting.nextCursor),
        hasMore: Boolean(nonTargetingQuery.hasNextPage),
        loading: nonTargetingQuery.isLoading && !pages,
        loadingMore: nonTargetingQuery.isFetchingNextPage,
        onLoadMore: () => { void nonTargetingQuery.fetchNextPage() },
        error: nonTargetingQuery.error?.message,
        support: nonTargetingQuery.support,
        unsupportedNote: sveltosUpgradeNote(
          nonTargetingQuery.support,
          nonTargetingQuery.error,
          nonTargetingQuery.upgrade,
          'Targeting explanations need a newer Radar.',
        ),
        setGaps,
      }
    },
  }

  return (
    <SveltosClusterDetailView
      target={target}
      detail={detailQuery.data}
      loading={detailQuery.isLoading}
      error={detailQuery.error?.message}
      unsupportedNote={sveltosUpgradeNote(
        detailQuery.support,
        detailQuery.error,
        detailQuery.upgrade,
        'Upgrade Radar on this cluster to view Sveltos managed cluster details.',
      )}
      tooLarge={isListTooLargeError(detailQuery.error)}
      tooLargeMessage={detailQuery.error?.message}
      host={host}
    />
  )
}
