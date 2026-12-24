import { useNavigate, useSearchParams } from 'react-router-dom'
import {
  SveltosClusterDetailView,
  sveltosClusterType,
  type SelectedResource,
  type SveltosClusterDetailHost,
} from '@skyhook-io/k8s-ui'
import type { SveltosRef } from '@skyhook-io/k8s-ui/types/sveltos'
import { isForbiddenError, isListTooLargeError, isNotFoundError, useResource } from '../../api/client'
import {
  useSveltosClusterApplied,
  useSveltosClusterDetail,
} from '../../api/sveltos'
import { useOptionalTheme } from '../../context/ThemeContext'
import { withCrossViewParams } from '../../utils/navigation'
import { sveltosClustersLocation, useGitOpsDetailNav } from './gitops-navigation'
import { sveltosDetailHost, sveltosReadError, sveltosReadRetry } from './sveltos-detail-host'
import { sveltosUpgradeNote } from './SveltosUpgradeNote'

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
  const { detailLink } = useGitOpsDetailNav()
  const { namespace = '', name } = target
  const capi = target.kind === 'Cluster'
  const clusterType = sveltosClusterType(target)

  const detailQuery = useSveltosClusterDetail(clusterType, namespace, name)
  const backHref = withCrossViewParams('/gitops', searchParams.toString())
  const clustersBackHref = sveltosClustersLocation(searchParams)

  const host: SveltosClusterDetailHost = {
    ...sveltosDetailHost(onOpenResource),
    onNavigateBack: () => navigate(backHref),
    onNavigateClustersBack: () => navigate(clustersBackHref),
    codeTheme: theme,
    onOpenResource,
    resolveDetailLink: detailLink,
    useRawYaml: enabled => {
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
        error: sveltosReadError(rawResource.error, 'Cluster registration YAML', [namespace, name].filter(Boolean).join('/')),
        onRetry: sveltosReadRetry(rawResource.error, rawResource.refetch),
      }
    },
    useClusterApplied: enabled => {
      const appliedQuery = useSveltosClusterApplied(clusterType, namespace, name, { enabled })
      return {
        data: appliedQuery.data,
        loading: appliedQuery.isLoading,
        error: sveltosReadError(appliedQuery.error, 'Applied inventory', [namespace, name].filter(Boolean).join('/')),
        onRetry: sveltosReadRetry(appliedQuery.error, appliedQuery.refetch),
      }
    },
  }

  return (
    <SveltosClusterDetailView
      target={target}
      detail={detailQuery.data}
      loading={detailQuery.isLoading}
      error={sveltosReadError(detailQuery.error, 'Cluster registration', [namespace, name].filter(Boolean).join('/'))}
      readErrorTitle={isNotFoundError(detailQuery.error) ? 'Cluster registration not found'
        : isForbiddenError(detailQuery.error) ? 'Access denied'
        : 'Cluster registration temporarily unavailable'}
      onReadRetry={sveltosReadRetry(detailQuery.error, detailQuery.refetch)}
      refreshError={detailQuery.error ? {
        message: sveltosReadError(detailQuery.error, 'Cluster registration', [namespace, name].filter(Boolean).join('/')) ?? 'Read unavailable',
        lastUpdatedAt: detailQuery.dataUpdatedAt,
        onRetry: sveltosReadRetry(detailQuery.error, detailQuery.refetch),
      } : undefined}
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
