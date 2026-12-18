import { useQuery } from '@tanstack/react-query'
import type { Relationships } from '@skyhook-io/k8s-ui'
import { vpaRecommendedTargets, type ContainerRequests } from '@skyhook-io/k8s-ui/utils/vpa'
import { kindToPluralWithGroup } from '../utils/navigation'
import { resourceQueryOptions } from './client'
import { useAPIResources } from './apiResources'
import type { ResourceRef } from '../types'

const VPA_GROUP = 'autoscaling.k8s.io'

/** The recommendation of the one VPA that targets a Pod's owner (its
 * Deployment, else its direct owner). Reads the owner and the VPA through
 * their drawers' queries, and only on clusters that serve VPAs. Several VPAs
 * on one owner is a conflict VPA itself refuses, so none is shown. */
export function usePodVPARecommendation(relationships?: Relationships): { vpa: ResourceRef; targets: ContainerRequests } | undefined {
  const { data: apiResources } = useAPIResources()
  const served = apiResources?.some(r => r.group === VPA_GROUP && r.kind === 'VerticalPodAutoscaler') ?? false
  const owner = served ? (relationships?.deployment ?? relationships?.owner) : undefined
  const ownerQuery = useQuery(resourceQueryOptions<unknown>(
    owner ? kindToPluralWithGroup(owner.kind, owner.group ?? '') : '', owner?.namespace ?? '', owner?.name ?? '', owner?.group,
  ))
  const vpas = (ownerQuery.data?.relationships?.scalers ?? []).filter(r => r.kind === 'VerticalPodAutoscaler' && r.group === VPA_GROUP)
  const vpa = vpas.length === 1 ? vpas[0] : undefined
  const vpaQuery = useQuery(resourceQueryOptions<unknown>(vpa ? 'verticalpodautoscalers' : '', vpa?.namespace ?? '', vpa?.name ?? '', VPA_GROUP))
  if (!vpa || !vpaQuery.data?.resource) return undefined
  return { vpa, targets: vpaRecommendedTargets(vpaQuery.data.resource) }
}
