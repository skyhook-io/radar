export type ArchLayer = 'entry' | 'service' | 'worker' | 'data' | 'external' | 'platform'

export type ArchEdgeKind = 'observed' | 'config' | 'inferred'

export interface ArchMemberRef {
  group?: string
  kind: string
  namespace?: string
  name: string
  version?: string
  status?: string
}

export interface ArchProvenance {
  managedBy?: string
  helmChart?: string
  gitRepo?: string
  image?: string
  registry?: string
}

export type ArchLens = 'structure' | 'health' | 'policy' | 'traffic'

export interface ArchExternalHint {
  provider: string
  category?: string
  envName: string
}

export interface ArchRecentChange {
  timestamp: string
  summary: string
  eventType?: string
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
  firstParty?: boolean
  readyReplicas?: number
  desiredReplicas?: number
  members?: ArchMemberRef[]
  badges?: string[]
  provenance?: ArchProvenance
  exposed?: boolean
  sharedBackbone?: boolean
  callerCount?: number
  externalHints?: ArchExternalHint[]
  signals?: ArchNodeSignals
}

export interface ArchObservedMetrics {
  connections?: number
  flowCount?: number
  requestRate?: number
  errorRate?: number
  bytesSent?: number
  bytesRecv?: number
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
  external: number
  platform: number
}

export interface ArchDomain {
  id: string
  name: string
  source:
    | 'declaration'
    | 'part-of'
    | 'gitops'
    | 'helm'
    | 'namespace-prefix'
    | 'traffic-community'
    | 'namespace'
    | 'infrastructure'
  reason: string
  namespaces?: string[]
  nodeIds: string[]
  counts: ArchLayerCounts
  status: 'healthy' | 'degraded' | 'unhealthy' | 'neutral'
}

export interface ArchPlatformGroup {
  name: string
  count: number
  nodeIds: string[]
  reason: string
}

export interface ArchPlatformSummary {
  totalNodes: number
  groups: ArchPlatformGroup[]
}

export interface ArchGraphStats {
  businessNodes: number
  platformNodes: number
  externalNodes: number
  domainCount: number
  observedEdges: number
  configEdges: number
  inferredEdges: number
  rawWorkloads: number
  collapsedCount: number
}

export interface ArchDomainEdge {
  id: string
  source: string
  target: string
  linkCount: number
  observedCount?: number
  configCount?: number
  inferredCount?: number
  protocols?: string[]
  requestRate?: number
  connections?: number
  health?: 'ok' | 'warning' | 'error'
  directionUnknown?: boolean
}

export interface ArchCoverage {
  servicesComplete: boolean
  workloadsComplete: boolean
  trafficStatus: 'active' | 'none' | 'not_connected' | 'error' | 'truncated' | string
  truncatedFlows?: boolean
  partialReasons?: string[]
  signalsIncluded?: boolean
  podsComplete?: boolean
  networkPoliciesComplete?: boolean
  cniPoliciesPresent?: boolean
  changesAvailable?: boolean
  changesSaturated?: boolean
  changesCapped?: boolean
  changesHistoryIncomplete?: boolean
}

export interface ArchGraph {
  nodes: ArchNode[]
  edges: ArchEdge[]
  domains: ArchDomain[]
  domainEdges?: ArchDomainEdge[]
  platformSummary: ArchPlatformSummary
  trafficSource?: string
  trafficActive: boolean
  coverage?: ArchCoverage
  stats: ArchGraphStats
  generatedAt: string
}

export interface ArchUserOverrides {
  /** nodeId -> forced layer */
  layers: Record<string, ArchLayer>
  /** explicitly hidden nodeIds (contracted transitively) */
  hiddenIds: string[]
}
