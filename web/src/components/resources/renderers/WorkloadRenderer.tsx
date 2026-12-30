import type { ReactNode } from 'react'
import { WorkloadRenderer as BaseWorkloadRenderer } from '@skyhook-io/k8s-ui/components/resources/renderers/WorkloadRenderer'
import { useNavigate } from 'react-router-dom'
import { useScaleWorkload, fetchJSON, goneRecheckInterval, isForbiddenError } from '../../../api/client'
import { useResourceActionAdapter } from '../../../api/resourceActions'
import { useRBACSubject } from '../../../api/rbac'
import { usePolicyResource } from '../../../api/policy'
import { podLimitRangeNames, useNamespaceLimitRanges } from '../../../api/quotas'
import { useQueries, useQueryClient } from '@tanstack/react-query'
import { canPatchWorkloadKind } from '@skyhook-io/k8s-ui/utils/bulk-workload-actions'
import { useNamespacedCapabilities } from '../../../contexts/CapabilitiesContext'
import { apiVersionToGroup, kindToPlural, kindToPluralWithGroup } from '@skyhook-io/k8s-ui/utils/navigation'
import type { Relationships, ResourceRef, ResourceWithRelationships, WorkloadPodInfo } from '../../../types'
import type { ScalerDiagnosis } from '@skyhook-io/k8s-ui/components/resources/renderers/WorkloadRenderer'
import { WorkloadVulnerabilitiesSection } from '../../vulnerabilities/WorkloadVulnerabilitiesSection'
import { offeredWorkloadWrites, radarCapabilityCopy } from '@skyhook-io/k8s-ui/utils/access-reason'

// Map plural lowercase kind to singular PascalCase for ownerReferences matching
function getOwnerKind(kind: string): string {
  const kindMap: Record<string, string> = {
    'daemonsets': 'DaemonSet',
    'deployments': 'Deployment',
    'statefulsets': 'StatefulSet',
    'replicasets': 'ReplicaSet',
    'jobs': 'Job',
  }
  return kindMap[kind] || kind
}

// The workloads the vulnerability rollup names: a ReplicaSet's Pods are
// named by their Deployment, so a ReplicaSet drawer has no section.
const VULNERABILITY_KINDS = new Set(['Deployment', 'StatefulSet', 'DaemonSet'])

const SCALE_WRITE_KEYS: Record<string, string> = {
  deployments: 'workloadWrites.deployments',
  statefulsets: 'workloadWrites.statefulSets',
}

interface WorkloadRendererProps {
  kind: string
  data: any
  onNavigate?: (ref: ResourceRef) => void
  relationships?: Relationships
  scaleBlockedBy?: ResourceRef[]
  workloadPods?: WorkloadPodInfo[]
  sourceSection?: ReactNode
}

export function WorkloadRenderer({ kind, data, onNavigate, scaleBlockedBy, workloadPods, sourceSection }: WorkloadRendererProps) {
  const navigate = useNavigate()
  const queryClient = useQueryClient()
  const scaleMutation = useScaleWorkload()
  const resourceActionAdapter = useResourceActionAdapter()

  const metadata = data.metadata || {}
  const viewPodsUrl = `/resources/pods?ownerGroup=${encodeURIComponent(apiVersionToGroup(data.apiVersion))}&ownerKind=${encodeURIComponent(getOwnerKind(kind))}&ownerName=${encodeURIComponent(metadata.name || '')}&ownerNamespace=${encodeURIComponent(metadata.namespace || '')}&namespace=${encodeURIComponent(metadata.namespace || '')}`

  // SA reverse-lookup for the workload's pod template. "default" when unset
  // (matches PodRenderer's semantics — the SA every Pod uses by default).
  const saName = data?.spec?.template?.spec?.serviceAccountName || 'default'
  const namespace = metadata.namespace ?? ''
  const nsCaps = useNamespacedCapabilities(namespace)
  // Scale patches the workload, the verb workloadWrites checks. A write the
  // Radar ceiling refuses stays offered, so Scale shows disabled with the
  // reason instead of hiding like the user's own denial.
  const canScale = !nsCaps.workloadWritesPending &&
    canPatchWorkloadKind({ name: kind, group: apiVersionToGroup(data?.apiVersion) }, offeredWorkloadWrites(nsCaps.workloadWrites, nsCaps))
  // Until the namespace answer arrives, the cluster-wide reasons would wrongly
  // disable a Scale the namespace allows.
  const scaleDeniedReason = nsCaps.workloadWritesPending || !SCALE_WRITE_KEYS[kind]
    ? undefined
    : radarCapabilityCopy(nsCaps, SCALE_WRITE_KEYS[kind])
  const { data: rbacData, isLoading: rbacLoading, error: rbacError } = useRBACSubject(
    'ServiceAccount', namespace, saName, !!namespace,
  )
  // Plural form: the endpoint resolves URL plurals to kinds the same way the
  // audit drill-down does, so "deployments" and "Deployment" both work.
  const { data: policyData, isLoading: policyLoading, error: policyError } = usePolicyResource(
    kindToPlural(kind), namespace, metadata.name || '', !!namespace && !!metadata.name,
  )
  const { data: limitRanges, isSuccess: limitRangesReady } = useNamespaceLimitRanges(namespace, !!namespace)
  const hpaRefs = (scaleBlockedBy ?? []).filter(ref => {
    const refKind = ref.kind.toLowerCase()
    return refKind === 'horizontalpodautoscaler' || refKind === 'hpa'
  })
  const hpaQueries = useQueries({
    queries: hpaRefs.map(ref => ({
      queryKey: [
        'resource',
        kindToPluralWithGroup(ref.kind, ref.group ?? ''),
        ref.namespace,
        ref.name,
        ref.group,
      ],
      queryFn: () => {
        const ns = ref.namespace || '_'
        const params = new URLSearchParams()
        if (ref.group) params.set('group', ref.group)
        const query = params.toString()
        return fetchJSON<ResourceWithRelationships<any>>(`/resources/${kindToPluralWithGroup(ref.kind, ref.group ?? '')}/${ns}/${ref.name}${query ? `?${query}` : ''}`)
      },
      enabled: Boolean(ref.kind && ref.name),
      staleTime: 10000,
      // A stabilization wait can start or end without an SSE change event.
      refetchInterval: (query: { state: { data?: unknown; error: unknown } }) =>
        goneRecheckInterval(query, isForbiddenError(query.state.error) || !query.state.data ? undefined : 15_000),
      retry: false,
    })),
  })
  const scalerDiagnostics: ScalerDiagnosis[] = hpaRefs.map((ref, index) => {
    const query = hpaQueries[index]
    return {
      ref,
      diagnosis: query.data?.hpaDiagnosis,
      loading: query.isLoading,
      error: query.isError ? (query.error instanceof Error ? query.error.message : 'Failed to fetch HPA') : undefined,
    }
  })

  return (
    <BaseWorkloadRenderer
      kind={kind}
      data={data}
      onNavigate={onNavigate}
      onViewPods={() => navigate(viewPodsUrl)}
      rbacData={rbacData ?? null}
      rbacLoading={rbacLoading}
      rbacError={rbacError as Error | null}
      sourceSection={sourceSection}
      policyData={policyData ?? null}
      policyLoading={policyLoading}
      policyError={policyError as Error | null}
      namespaceLimitRangeNames={limitRangesReady ? podLimitRangeNames(limitRanges) : undefined}
      vulnerabilitySection={VULNERABILITY_KINDS.has(getOwnerKind(kind)) && metadata.name ? (
        <WorkloadVulnerabilitiesSection kind={getOwnerKind(kind)} namespace={namespace} name={metadata.name} />
      ) : undefined}
      scaleBlockedBy={scaleBlockedBy}
      workloadPods={workloadPods}
      scalerDiagnostics={scalerDiagnostics}
      onScale={canScale ? async (replicas) => {
        await scaleMutation.mutateAsync({
          kind,
          namespace: metadata.namespace,
          name: metadata.name,
          replicas,
        })
      } : undefined}
      isScalePending={scaleMutation.isPending}
      scaleDeniedReason={scaleDeniedReason}
      resourceActionAdapter={resourceActionAdapter}
      onRequestRefresh={() => {
        queryClient.invalidateQueries({ queryKey: ['resource', kind, metadata.namespace, metadata.name] })
      }}
    />
  )
}
