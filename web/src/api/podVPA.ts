import { useQuery } from '@tanstack/react-query'
import type { Relationships } from '@skyhook-io/k8s-ui'
import { vpaRecommendedTargets, type ContainerRequests } from '@skyhook-io/k8s-ui/utils/vpa'
import { kindToPluralWithGroup } from '../utils/navigation'
import { resourceQueryOptions } from './client'
import { useAPIResources } from './apiResources'
import type { ResourceRef } from '../types'

const VPA_GROUP = 'autoscaling.k8s.io'

export interface VPARecommendation {
  vpa: ResourceRef
  targets: ContainerRequests
  updateMode?: string
}

/** The recommendation for a Pod's owner: its Deployment, else its direct owner. */
export function usePodVPARecommendation(relationships?: Relationships): VPARecommendation | undefined {
  return useVPARecommendation(relationships?.deployment ?? relationships?.owner)
}

/** The recommendation of the one VPA that targets a workload. Reads the
 * workload and the VPA through their drawers' queries, and only on clusters
 * that serve VPAs. Several VPAs on one workload is a conflict VPA itself
 * refuses, so none is shown. */
export function useVPARecommendation(workload?: ResourceRef): VPARecommendation | undefined {
  const { data: apiResources } = useAPIResources()
  const served = apiResources?.some(r => r.group === VPA_GROUP && r.kind === 'VerticalPodAutoscaler') ?? false
  const owner = served ? workload : undefined
  const ownerQuery = useQuery(resourceQueryOptions<unknown>(
    owner ? kindToPluralWithGroup(owner.kind, owner.group ?? '') : '', owner?.namespace ?? '', owner?.name ?? '', owner?.group,
  ))
  const vpas = (ownerQuery.data?.relationships?.scalers ?? []).filter(r => r.kind === 'VerticalPodAutoscaler' && r.group === VPA_GROUP)
  const vpa = vpas.length === 1 ? vpas[0] : undefined
  const vpaQuery = useQuery(resourceQueryOptions<{ spec?: { updatePolicy?: { updateMode?: string } } }>(vpa ? 'verticalpodautoscalers' : '', vpa?.namespace ?? '', vpa?.name ?? '', VPA_GROUP))
  const resource = vpaQuery.data?.resource
  if (!vpa || !resource) return undefined
  return { vpa, targets: vpaRecommendedTargets(resource), updateMode: resource.spec?.updatePolicy?.updateMode }
}
