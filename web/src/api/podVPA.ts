import { useMemo } from 'react'
import { useQuery } from '@tanstack/react-query'
import type { Relationships } from '@skyhook-io/k8s-ui'
import { vpaRecommendedTargets, vpaTargetRef, type ContainerRequests } from '@skyhook-io/k8s-ui/utils/vpa'
import { namespaceWasRead } from '@skyhook-io/k8s-ui/utils/resource-coverage'
import { kindToPluralWithGroup } from '../utils/navigation'
import { resourceQueryOptions, useResources } from './client'
import { useAPIResources } from './apiResources'
import type { ResourceRef } from '../types'

const VPA_GROUP = 'autoscaling.k8s.io'

interface VPA {
  metadata?: { namespace?: string; name?: string }
  spec?: { updatePolicy?: { updateMode?: string } }
}

export interface VPARecommendation {
  vpa: ResourceRef
  targets: ContainerRequests
  updateMode?: string
}

/** The recommendation for a Pod's owner: its Deployment, else its direct owner. */
export function usePodVPARecommendation(relationships?: Relationships): VPARecommendation | undefined {
  return useVPARecommendation(relationships?.deployment ?? relationships?.owner)
}

function useVPAServed(): boolean {
  const { data: apiResources } = useAPIResources()
  return apiResources?.some(r => r.group === VPA_GROUP && r.kind === 'VerticalPodAutoscaler') ?? false
}

/** The recommendation of the one VPA that targets a workload. Reads the
 * workload and the VPA through their drawers' queries, and only on clusters
 * that serve VPAs. Several VPAs on one workload is a conflict VPA itself
 * refuses, so none is shown. */
export function useVPARecommendation(workload?: ResourceRef): VPARecommendation | undefined {
  const owner = useVPAServed() ? workload : undefined
  const ownerQuery = useQuery(resourceQueryOptions<unknown>(
    owner ? kindToPluralWithGroup(owner.kind, owner.group ?? '') : '', owner?.namespace ?? '', owner?.name ?? '', owner?.group,
  ))
  const vpas = (ownerQuery.data?.relationships?.scalers ?? []).filter(r => r.kind === 'VerticalPodAutoscaler' && r.group === VPA_GROUP)
  const vpa = vpas.length === 1 ? vpas[0] : undefined
  const vpaQuery = useQuery(resourceQueryOptions<VPA>(vpa ? 'verticalpodautoscalers' : '', vpa?.namespace ?? '', vpa?.name ?? '', VPA_GROUP))
  const resource = vpaQuery.data?.resource
  if (!vpa || !resource) return undefined
  return { vpa, targets: vpaRecommendedTargets(resource), updateMode: resource.spec?.updatePolicy?.updateMode }
}

type AppsWorkload = { kind: string; namespace: string; name: string }

/** Looks up the VPA on each apps workload of a scan, in one list read.
 * 'several' when more than one targets it, 'unknown' when the read doesn't show
 * whether one does. No lookup when there is no VPA to show. */
export function useWorkloadVPAs(namespaces: string[], enabled: boolean): ((workload: AppsWorkload) => VPARecommendation | 'several' | 'unknown' | undefined) | undefined {
  const served = useVPAServed()
  const { data, coverage, error } = useResources<VPA>('verticalpodautoscalers', namespaces, VPA_GROUP, { enabled: enabled && served })
  return useMemo(() => {
    if (!served || error || !data?.length) return undefined
    // Past 64 namespaces an answer only counts them; one that nothing narrowed
    // still covers every namespace asked for, and so every row of the scan.
    const readAll = coverage?.status === 'complete' && !coverage.narrowedBy?.length
    const byTarget = new Map<string, VPA | 'several'>()
    for (const vpa of data) {
      const target = vpaTargetRef(vpa)
      if (target?.group !== 'apps') continue
      const key = `${target.kind}/${target.namespace}/${target.name}`
      byTarget.set(key, byTarget.has(key) ? 'several' : vpa)
    }
    return ({ kind, namespace, name }) => {
      const vpa = byTarget.get(`${kind}/${namespace}/${name}`)
      if (!vpa) return readAll || namespaceWasRead(coverage, namespace) ? undefined : 'unknown'
      if (vpa === 'several') return vpa
      return {
        vpa: { kind: 'VerticalPodAutoscaler', group: VPA_GROUP, namespace, name: vpa.metadata?.name ?? '' },
        targets: vpaRecommendedTargets(vpa),
        updateMode: vpa.spec?.updatePolicy?.updateMode,
      }
    }
  }, [served, data, coverage, error])
}
