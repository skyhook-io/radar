import { apiVersionToGroup } from '../../utils/navigation'
import {
  SVELTOS_CAPI_GROUP,
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  isSveltosProfileKind,
  sveltosSyncBucket,
  type SveltosTargetState,
} from './sveltos-display'

export {
  SVELTOS_CONFIG_GROUP,
  SVELTOS_CLUSTER_GROUP,
  isSveltosProfileKind,
  sveltosSyncBucket,
  type SveltosTargetState,
}

// Raw CRD shapes and structural key helpers retained temporarily for remaining Sveltos callers.

interface SveltosMetadata {
  name: string
  namespace?: string
  uid?: string
  resourceVersion?: string
  labels?: Record<string, string>
  annotations?: Record<string, string>
  creationTimestamp?: string
  deletionTimestamp?: string
}

export interface SveltosClusterRef {
  apiVersion: string
  kind: string
  namespace: string
  name: string
  uid?: string
}

export interface SveltosProfileSpec {
  clusterSelector?: { matchLabels?: Record<string, string>; matchExpressions?: { key: string; operator: string; values?: string[] }[] }
  clusterRefs?: SveltosClusterRef[]
  setRefs?: string[]
  dependsOn?: string[]
  syncMode?: string
  maxUpdate?: number | string
  tier?: number
  helmCharts?: {
    chartName?: string
    repositoryURL?: string
    chartVersion?: string
    helmChartAction?: string
    releaseName?: string
    releaseNamespace?: string
  }[]
  policyRefs?: { kind?: string }[]
  kustomizationRefs?: { kind?: string }[]
}

export interface SveltosProfile {
  apiVersion: string
  kind: 'ClusterProfile' | 'Profile'
  metadata: SveltosMetadata
  spec?: SveltosProfileSpec
  status?: {
    matchingClusters?: SveltosClusterRef[]
    failedClusters?: { clusterRef: SveltosClusterRef; failureMessage: string }[]
    reconciliationSuspended?: boolean
    suspensionReason?: string
  }
}

export interface SveltosClusterSummary {
  apiVersion: string
  kind: 'ClusterSummary'
  metadata: SveltosMetadata & { ownerReferences?: { apiVersion: string; kind: string; uid: string }[] }
  spec?: {
    clusterName: string
    clusterNamespace: string
    clusterType: 'Sveltos' | 'Capi'
    clusterProfileSpec?: SveltosProfileSpec
  }
  status?: {
    featureSummaries?: {
      featureID: string
      status?: string
      failureReason?: string
      failureMessage?: string
      consecutiveFailures?: number
      lastAppliedTime?: string
    }[]
    helmReleaseSummaries?: {
      releaseName: string
      releaseNamespace: string
      status: string
      conflictMessage?: string
      failureMessage?: string
      chartVersion?: string
      latestVersion?: string
    }[]
    dependencies?: string
    failureMessage?: string
    deployedGVKs?: { featureID: string; deployedGroupVersionKind?: string[] }[]
    reconciliationSuspended?: boolean
    suspensionReason?: string
  }
}

export interface SveltosCluster {
  apiVersion?: string
  kind?: string
  metadata: SveltosMetadata
  spec?: { paused?: boolean; pullMode?: boolean; kubeconfigName?: string; workloadIdentity?: object }
  status?: {
    ready?: boolean
    connectionStatus?: string
    failureMessage?: string
    version?: string
    agentLastReportTime?: string
  }
}

export function sveltosSummaryTarget(summary: SveltosClusterSummary): SveltosClusterRef | undefined {
  const spec = summary.spec
  if (!spec?.clusterName || !spec.clusterNamespace) return undefined
  if (spec.clusterType === 'Sveltos') {
    return { apiVersion: SVELTOS_CLUSTER_GROUP + '/v1beta1', kind: 'SveltosCluster', namespace: spec.clusterNamespace, name: spec.clusterName }
  }
  if (spec.clusterType === 'Capi') {
    return { apiVersion: SVELTOS_CAPI_GROUP + '/v1beta1', kind: 'Cluster', namespace: spec.clusterNamespace, name: spec.clusterName }
  }
}

export function sveltosTargetKey(ref: { apiVersion?: string; group?: string; kind: string; namespace: string; name: string }): string {
  const group = ref.group ?? (ref.apiVersion ? apiVersionToGroup(ref.apiVersion) : '')
  return JSON.stringify([group, ref.kind, ref.namespace, ref.name])
}
