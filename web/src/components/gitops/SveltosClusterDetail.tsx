import { useNavigate, useSearchParams } from 'react-router-dom'
import {
  SveltosClusterDetailView,
  sveltosClusterType,
  type SelectedResource,
  type SveltosClusterDetailHost,
  type SveltosRef,
} from '@skyhook-io/k8s-ui'
import { isListTooLargeError, useResource } from '../../api/client'
import {
  useSveltosClusterApplied,
  useSveltosClusterDetail,
} from '../../api/sveltos'
import { useOptionalTheme } from '../../context/ThemeContext'
import { withCrossViewParams } from '../../utils/navigation'
import { sveltosClustersLocation, useGitOpsDetailNav } from './gitops-navigation'
import { sveltosDetailHost } from './sveltos-detail-host'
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
  const { detailLink, navigateToDetail } = useGitOpsDetailNav()
  const { namespace = '', name } = target
  const capi = target.kind === 'Cluster'
  const clusterType = sveltosClusterType(target)

  const detailQuery = useSveltosClusterDetail(clusterType, namespace, name)
  const backHref = withCrossViewParams('/gitops', searchParams.toString())
  const clustersBackHref = sveltosClustersLocation(searchParams)

  const host: SveltosClusterDetailHost = {
    ...sveltosDetailHost(onOpenResource),
    backHref,
    onNavigateBack: () => navigate(backHref),
    clustersBackHref,
    onNavigateClustersBack: () => navigate(clustersBackHref),
    codeTheme: theme,
    onOpenResource,
    resolveDetailLink: detailLink,
    onNavigateDetail: navigateToDetail,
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
