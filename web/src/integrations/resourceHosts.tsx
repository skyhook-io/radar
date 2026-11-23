import { useMemo } from 'react'
import { useLocation } from 'react-router-dom'
import { PaneLoader, type WorkloadExtraTab } from '@skyhook-io/k8s-ui'
import { useRadarFeature } from '../api/client'
import type { RenderDiagnoseAction } from '../context/DiagnoseCustomization'
import { apiVersionToGroup } from '../utils/navigation'
import type { SelectedResource } from '../types'
import { cnpgResourceHost } from '../components/cnpg/host'
import { veleroResourceHost } from '../components/velero/host'
import { substrateResourceHost } from '../components/substrate/host'
import { agentSandboxResourceHost } from '../components/agentsandbox/host'
import { kagentResourceHost } from '../components/kagent/host'
import { crdResourceHost } from '../components/resources/crd/host'
import {
  composeDetailSlots, composeResourceHosts, hostsForResource, hostSupport, resourceHostForSlot,
  type DetailSlots, type HostResource, type HostFeatures, type HostKind, type KindListProps,
  type ResourceHost,
} from './resourceHost'
import { RayJobRenderer } from '../components/resources/renderers/RayJobRenderer'
import { JobRenderer, JobSetRenderer } from '../components/resources/renderers/JobAdmissionRenderers'
import { RayClusterRenderer } from '../components/resources/renderers/RayClusterRenderer'
import { OpenTelemetryCollectorRenderer } from '../components/resources/renderers/OpenTelemetryCollectorRenderer'
import { RayServiceRenderer } from '../components/resources/renderers/RayServiceRenderer'
import { KueueWorkloadRenderer } from '../components/resources/renderers/KueueWorkloadRenderer'
import { ClusterQueueRenderer, LocalQueueRenderer, LocalQueueStatusBadge } from '../components/resources/renderers/KueueQueueRenderers'
import { PodRenderer } from '../components/resources/renderers/PodRenderer'
import { KarpenterNodePoolRenderer } from '../components/resources/renderers/KarpenterNodePoolRenderer'
import { NodeRenderer } from '../components/resources/renderers/NodeRenderer'
import { ServiceRenderer } from '../components/resources/renderers/ServiceRenderer'
import { WorkloadRenderer } from '../components/resources/renderers/WorkloadRenderer'
import { CompositeRenderer } from '../components/resources/CompositeRenderer'
import { ServiceAccountRenderer } from '../components/resources/renderers/ServiceAccountRenderer'
import { RoleRenderer } from '../components/resources/renderers/RoleRenderer'
import { RoleBindingRenderer } from '../components/resources/renderers/RoleBindingRenderer'
import { NamespaceRenderer } from '../components/resources/renderers/NamespaceRenderer'
import { CAPIClusterRenderer } from '../components/resources/renderers/CAPIClusterRenderer'
import { HPARenderer } from '../components/resources/renderers/HPARenderer'
import { PVCRenderer } from '../components/resources/renderers/PVCRenderer'
import { HTTPRouteRenderer } from '../components/resources/renderers/HTTPRouteRenderer'
import { RolloutRenderer } from '../components/resources/renderers/RolloutRenderer'
import { KyvernoPolicyCoverage } from '../components/resources/renderers/KyvernoPolicyCoverage'
import { KyvernoPolicyQueued } from '../components/resources/renderers/KyvernoPolicyQueued'
import { LonghornVolumeRenderer } from '../components/resources/renderers/LonghornVolumeRenderer'
import { FluxHelmReleaseRenderer } from '../components/resources/renderers/FluxHelmReleaseRenderer'
import { SecretProviderClassRenderer } from '../components/resources/renderers/SecretProviderClassRenderer'
import { SealedSecretRenderer } from '../components/resources/renderers/SealedSecretRenderer'
import { TraefikIngressRouteRenderer } from '../components/resources/renderers/TraefikIngressRouteRenderer'
import { TraefikMiddlewareRenderer } from '../components/resources/renderers/TraefikMiddlewareRenderer'
import { K3sHelmChartRenderer } from '../components/resources/renderers/K3sHelmChartRenderer'
import { UpgradePlanRenderer } from '../components/resources/renderers/UpgradePlanRenderer'
import {
  MutatingAdmissionPolicyBindingRenderer,
  MutatingAdmissionPolicyRenderer,
  ValidatingAdmissionPolicyBindingRenderer,
  ValidatingAdmissionPolicyRenderer,
} from '../components/resources/renderers/AdmissionPolicyRenderers'

export const resourceHosts: readonly ResourceHost[] = [
  { id: 'kubernetes', renderers: { PodRenderer, NodeRenderer, ServiceRenderer, WorkloadRenderer, HPARenderer, PVCRenderer } },
  { id: 'gateway-api', renderers: { HTTPRouteRenderer } },
  { id: 'rbac', renderers: { ServiceAccountRenderer, RoleRenderer, RoleBindingRenderer, NamespaceRenderer } },
  { id: 'sealed-secrets', renderers: { SealedSecretRenderer } },
  { id: 'traefik', renderers: { TraefikIngressRouteRenderer, TraefikMiddlewareRenderer } },
  { id: 'k3s-helm', renderers: { K3sHelmChartRenderer } },
  { id: 'system-upgrade', renderers: { UpgradePlanRenderer } },
  { id: 'batch-and-admission', renderers: { JobRenderer, JobSetRenderer, KueueWorkloadRenderer } },
  {
    id: 'kueue-queues',
    renderers: { LocalQueueRenderer, ClusterQueueRenderer },
    // The header badge reads the LocalQueue's ClusterQueue like its detail does, so header and detail agree; the table keeps the LocalQueue's own report.
    resources: [{ name: 'localqueues', group: 'kueue.x-k8s.io' }],
    detailSlots: () => ({ renderStatusBadge: (resource: any) => <LocalQueueStatusBadge data={resource} /> }),
  },
  { id: 'opentelemetry', renderers: { OpenTelemetryCollectorRenderer } },
  { id: 'ray', renderers: { RayJobRenderer, RayServiceRenderer, RayClusterRenderer } },
  { id: 'capacity', renderers: { KarpenterNodePoolRenderer } },
  { id: 'capi', renderers: { CAPIClusterRenderer } },
  { id: 'crossplane', renderers: { CompositeRenderer } },
  { id: 'rollouts', renderers: { RolloutRenderer } },
  { id: 'kyverno', renderers: { KyvernoPolicyCoverage, KyvernoPolicyQueued } },
  veleroResourceHost,
  { id: 'longhorn', renderers: { LonghornVolumeRenderer } },
  substrateResourceHost,
  agentSandboxResourceHost,
  kagentResourceHost,
  { id: 'flux', renderers: { FluxHelmReleaseRenderer } },
  { id: 'secrets-store-csi', renderers: { SecretProviderClassRenderer } },
  { id: 'admission-policy', renderers: { ValidatingAdmissionPolicyRenderer, ValidatingAdmissionPolicyBindingRenderer, MutatingAdmissionPolicyRenderer, MutatingAdmissionPolicyBindingRenderer } },
  cnpgResourceHost,
  crdResourceHost,
]

export const resourceRendererOverrides = composeResourceHosts(resourceHosts)

export function resourceExpandedPath(resource: HostResource, context?: string, tab?: 'yaml', features?: HostFeatures): string | null {
  return resourceHostForSlot(resourceHosts, resource, 'destination', features)?.expandedPath?.(resource, context, tab) ?? null
}

export function resourceDetailRedirect(resource: HostResource, search: URLSearchParams, features?: HostFeatures): string | null {
  return resourceHostForSlot(resourceHosts, resource, 'destination', features)?.detailRedirect?.(resource, search) ?? null
}

export function resourceIssueDetail(resource: HostResource, props: { issue: { kind?: string; reason?: string }; resource: any }) {
  for (const host of hostsForResource(resourceHosts, resource)) {
    const detail = host.issueDetail?.(props)
    if (detail) return detail
  }
  return null
}

export function resourceDetailSlots(resource: HostResource, inheritedTabs?: WorkloadExtraTab[], features?: HostFeatures): DetailSlots {
  const slots = hostsForResource(resourceHosts, resource, features)
    .map(host => {
      const support = features && host.feature === 'kagentWorkspace' ? hostSupport(host, features) : 'supported'
      const slots = support === 'unsupported' ? undefined : host.detailSlots?.(resource)
      return { id: host.id, slots: support === 'unknown' ? { showYamlTab: slots?.showYamlTab } : slots }
    })
  return composeDetailSlots(slots, inheritedTabs)
}

export function resourceLogs(resource: HostResource, data: { apiVersion?: string } | null | undefined) {
  const observed = { ...resource, group: data?.apiVersion ? apiVersionToGroup(data.apiVersion) : resource.group }
  const host = resourceHostForSlot(resourceHosts, observed, 'logs')
  return host?.logs?.(observed, data) ?? null
}

export function ResourceDrawerNavigation({ resource }: { resource: SelectedResource }) {
  const { pathname } = useLocation()
  return <>{resourceHosts.map(host => {
    const navigation = host.drawerNavigation
    if (!navigation?.ownsPath(pathname)) return null
    const Component = navigation.Component
    return <Component key={host.id} resource={resource} />
  })}</>
}

export function useResourceHostFeatures(): HostFeatures {
  // Hook order is fixed here; selected adapters mount components that own their data hooks.
  const { support: cnpgWorkspace } = useRadarFeature('cnpgWorkspace')
  const { support: veleroWorkspace } = useRadarFeature('veleroWorkspace')
  const { support: substrateWorkspace } = useRadarFeature('substrateWorkspace')
  const { support: kagentWorkspace } = useRadarFeature('kagentWorkspace')
  return useMemo(() => ({ cnpgWorkspace, veleroWorkspace, substrateWorkspace, kagentWorkspace }), [cnpgWorkspace, veleroWorkspace, substrateWorkspace, kagentWorkspace])
}


export function decorateResourceDiagnose(render: RenderDiagnoseAction | undefined): RenderDiagnoseAction | undefined {
  return resourceHosts.reduce((current, host) => host.diagnoseAction?.(current) ?? current, render)
}


function kindListHost(kind: Pick<HostKind, 'name' | 'group'> | null) {
  return kind ? resourceHosts.flatMap(host => (host.kindLists ?? []).map(list => ({ host, list })))
    .find(({ list }) => list.kind.name === kind.name && list.kind.group === kind.group) : undefined
}

export function resourceKindListMode(kind: Pick<HostKind, 'name' | 'group'> | null, features: HostFeatures, pending: boolean) {
  const contribution = kindListHost(kind)
  return contribution?.list.mode(hostSupport(contribution.host, features), pending) ?? 'table'
}

/** The disabled picker's tooltip while a kind's own list, which ignores the namespace filter, is on screen. */
export function resourceKindListNamespaceFilterTooltip(kind: Pick<HostKind, 'name' | 'group'> | null, features: HostFeatures, pending: boolean): string | undefined {
  const contribution = kindListHost(kind)
  if (!contribution?.list.namespaceFilterTooltip) return undefined
  return contribution.list.mode(hostSupport(contribution.host, features), pending) === 'view' ? contribution.list.namespaceFilterTooltip : undefined
}

export function resourceKindListTitle(kind: Pick<HostKind, 'name' | 'group'>): string | null {
  return kindListHost(kind)?.list.title ?? null
}

export function renderResourceKindList(kind: Pick<HostKind, 'name' | 'group'> | null, features: HostFeatures, pending: boolean, props: KindListProps) {
  const contribution = kindListHost(kind)
  if (!contribution) return null
  const mode = contribution.list.mode(hostSupport(contribution.host, features), pending)
  if (mode === 'wait') return <PaneLoader label="Loading…" className="flex-1" />
  if (mode === 'table') return null
  const Component = contribution.list.Component
  return <Component {...props} />
}
