export type ArchLayer = 'entry' | 'service' | 'worker' | 'data' | 'external' | 'platform'

export type ArchEdgeKind = 'observed' | 'config' | 'inferred'

export interface ArchMemberRef {
  group?: string
  kind: string
  namespace?: string
  name: string
  /** Release variant label/suffix when siblings collapse (e.g. "v2", "canary"). */
  variant?: string
  status?: string
}

export interface ArchProvenance {
  managedBy?: string
  helmChart?: string
  image?: string
}

export type ArchLens = 'structure' | 'health' | 'policy' | 'traffic'

export interface ArchExternalHint {
  provider: string
  envName: string
}

export interface ArchRecentChange {
  timestamp: string
  summary: string
}

export interface ArchNetPolPosture {
  ingressIsolated?: boolean
  egressIsolated?: boolean
  mixedReplicas?: boolean
  policyNames?: string[]
}

export interface ArchNodeSignals {
  unhealthyPods?: number
  degradedPods?: number
  recentChange?: ArchRecentChange
  networkPolicy?: ArchNetPolPosture
  privileged?: boolean
  hostNetwork?: boolean
}

export interface ArchNode {
  id: string
  name: string
  namespace?: string
  kind: string
  layer: ArchLayer
  domainId?: string
  status: 'healthy' | 'degraded' | 'unhealthy' | 'neutral'
  tech?: string
  reason: string
  readyReplicas?: number
  desiredReplicas?: number
  members?: ArchMemberRef[]
  badges?: string[]
  provenance?: ArchProvenance
  sharedBackbone?: boolean
  callerCount?: number
  externalHints?: ArchExternalHint[]
  signals?: ArchNodeSignals
}

export interface ArchObservedMetrics {
  connections?: number
  requestRate?: number
  errorRate?: number
  latencyP95Ms?: number
  health?: 'ok' | 'warning' | 'error'
}

export interface ArchEdge {
  id: string
  source: string
  target: string
  kind: ArchEdgeKind
  protocol?: string
  port?: number
  evidence?: string[]
  via?: string[]
  contracted?: boolean
  directionUnknown?: boolean
  routeRejected?: boolean
  observed?: ArchObservedMetrics
}

export interface ArchLayerCounts {
  entry: number
  service: number
  worker: number
  data: number
  external?: number
  platform?: number
}

/** Domain grouping sources emitted by GET /api/architecture. */
export type ArchWireDomainSource =
  | 'declaration'
  | 'part-of'
  | 'gitops'
  | 'helm'
  | 'namespace-prefix'
  | 'dependency-community'
  | 'namespace'

/** Includes client-synthesized 'infrastructure' groups for revealed platform namespaces. */
export type ArchDomainSource = ArchWireDomainSource | 'infrastructure'

export interface ArchDomain {
  id: string
  name: string
  source: ArchDomainSource
  reason: string
  namespaces?: string[]
  nodeIds: string[]
  counts: ArchLayerCounts
  status: 'healthy' | 'degraded' | 'unhealthy' | 'neutral'
}

export interface ArchGraphStats {
  businessNodes: number
  platformNodes: number
  externalNodes: number
  domainCount: number
  observedEdges: number
  configEdges: number
  inferredEdges: number
  collapsedCount: number
}

export type ArchTrafficStatus =
  | 'active'
  | 'truncated'
  | 'none'
  | 'not_connected'
  | 'not_requested'
  | 'error'

export interface ArchCoverage {
  servicesComplete: boolean
  workloadsComplete: boolean
  trafficStatus: ArchTrafficStatus
  partialReasons?: string[]
  signalsIncluded?: boolean
  podsComplete?: boolean
  networkPoliciesComplete?: boolean
  cniPolicyCRDsDetected?: boolean
  changesAvailable?: boolean
  changesComplete?: boolean
}

export interface ArchGraph {
  nodes: ArchNode[]
  edges: ArchEdge[]
  domains: ArchDomain[]
  trafficSource?: string
  trafficActive: boolean
  coverage?: ArchCoverage
  stats: ArchGraphStats
  generatedAt: string
}
