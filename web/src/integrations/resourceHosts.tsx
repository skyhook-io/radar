import { useLocation } from 'react-router-dom'
import { type WorkloadExtraTab } from '@skyhook-io/k8s-ui'
import type { RenderDiagnoseAction } from '../context/DiagnoseCustomization'
import { apiVersionToGroup } from '../utils/navigation'
import type { SelectedResource } from '../types'
import { certManagerResourceHost } from '../components/cert-manager/host'
import { cnpgResourceHost } from '../components/cnpg/host'
import { veleroResourceHost } from '../components/velero/host'
import { substrateResourceHost } from '../components/substrate/host'
import { agentSandboxResourceHost } from '../components/agentsandbox/host'
import { kagentResourceHost } from '../components/kagent/host'
import { crdResourceHost } from '../components/resources/crd/host'
import { externalSecretsResourceHost } from '../components/external-secrets/host'
import {
  composeDetailSlots, composeResourceHosts, hostsForResource, resourceHostForSlot,
  type DetailSlots, type HostResource, type HostFeatures,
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
import { LoggingFlowHostRenderer } from '../components/resources/renderers/LoggingFlowHostRenderer'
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
import { SveltosRenderer } from '../components/resources/renderers/SveltosRenderer'
import { HPARenderer } from '../components/resources/renderers/HPARenderer'
import { VPARenderer } from '../components/resources/renderers/VPARenderer'
import { PVCRenderer } from '../components/resources/renderers/PVCRenderer'
import { HTTPRouteRenderer } from '../components/resources/renderers/HTTPRouteRenderer'
import { GatewayRenderer } from '../components/resources/renderers/GatewayRenderer'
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
  { id: 'sveltos', renderers: { SveltosRenderer } },
  { id: 'kubernetes', renderers: { PodRenderer, NodeRenderer, ServiceRenderer, WorkloadRenderer, HPARenderer, VPARenderer, PVCRenderer } },
  { id: 'gateway-api', renderers: { GatewayRenderer, HTTPRouteRenderer } },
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
  certManagerResourceHost,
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
  externalSecretsResourceHost,
  { id: 'secrets-store-csi', renderers: { SecretProviderClassRenderer } },
  { id: 'logging', renderers: { LoggingFlowHostRenderer } },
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
    .map(host => ({ id: host.id, slots: host.detailSlots?.(resource) }))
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

export function decorateResourceDiagnose(render: RenderDiagnoseAction | undefined): RenderDiagnoseAction | undefined {
  return resourceHosts.reduce((current, host) => host.diagnoseAction?.(current) ?? current, render)
}
