import type { SveltosResourceFacts } from './sveltos'
import type { Issue, IssueResourceRef } from '../components/issues/types'
import type { CapacityIntegrationState } from './capacity'
import type { ReadGap, ReadGapSet, ReadKindRef, SearchCoverage } from './read-coverage'
import type { ResourceReadCoverage } from './resource-coverage'
import type { ReviewedActionsCapability } from './resource-actions'

export type { SveltosResourceFacts } from './sveltos'

// Topology types matching the Go backend

// Per-resource-type RBAC permissions. Field names must match the JSON keys
// produced by ResourcePermissions in internal/k8s/capabilities.go — there
// is no automated check across the Go/TS boundary.
export interface ResourcePermissions {
  pods: boolean
  services: boolean
  deployments: boolean
  daemonSets: boolean
  statefulSets: boolean
  replicaSets: boolean
  ingresses: boolean
  ingressClasses: boolean
  configMaps: boolean
  secrets: boolean
  events: boolean
  persistentVolumeClaims: boolean
  nodes: boolean
  namespaces: boolean
  jobs: boolean
  cronJobs: boolean
  horizontalPodAutoscalers: boolean
  persistentVolumes: boolean
  storageClasses: boolean
  podDisruptionBudgets: boolean
  networkPolicies: boolean
  serviceAccounts: boolean
  roles: boolean
  clusterRoles: boolean
  roleBindings: boolean
  clusterRoleBindings: boolean
  limitRanges: boolean
  gateways: boolean
  httpRoutes: boolean
  verticalPodAutoscalers: boolean
}

// Keys in ResourcePermissions that represent optional CRDs Radar can monitor
// when they're installed in the cluster. A `false` here means "CRD not
// installed (or RBAC denied)" — NOT "Radar is missing data the user expects",
// so banners about RBAC restrictions should ignore these keys.
//
// Keep in sync with dynamicCapabilityKinds in internal/k8s/capabilities_alignment_test.go.
export const OPTIONAL_RESOURCE_KINDS: ReadonlyArray<keyof ResourcePermissions> = [
  'gateways',
  'httpRoutes',
  'verticalPodAutoscalers',
]

// Per-workload write permissions. Field names must match
// WorkloadWritePermissions in internal/k8s/capabilities.go.
export interface WorkloadWritePermissions {
  deployments: boolean
  daemonSets: boolean
  statefulSets: boolean
  rollouts: boolean
  /** Absent from a Radar older than Workflow Stop; treat absence as not allowed. */
  workflows?: boolean
  /** Can create Argo Workflows (submit a WorkflowTemplate). Absent from an older Radar; treat absence as not allowed. */
  createWorkflows?: boolean
  /** Can patch CronJobs (Suspend, Resume). Absent from an older Radar, which showed the actions to everyone. */
  cronJobs?: boolean
  /** Can create Jobs (Trigger a CronJob). Absent from an older Radar, which showed the action to everyone. */
  createJobs?: boolean
}

export type WorkloadContainerType = 'container' | 'initContainer'

export interface WorkloadContainerImage {
  type: WorkloadContainerType
  name: string
  image: string
}

export interface WorkloadImageTarget {
  group: string
  resource: string
  kind: string
  namespace: string
  name: string
}

export type WorkloadUpdateBehaviorType =
  | 'rolling'
  | 'recreate'
  | 'paused'
  | 'onDelete'
  | 'partitioned'
  | 'canary'
  | 'blueGreen'

export interface WorkloadUpdateBehavior {
  type: WorkloadUpdateBehaviorType
  partition?: number
  /** The lowest pod number a partitioned rolling update changes: spec.ordinals.start + partition. When partition >= replicas no pod has a number that high. Absent for other types and from older Radar. */
  firstUpdatedOrdinal?: number
  autoPromote?: boolean
  gated?: boolean
}

export interface WorkloadImageInventory {
  target: WorkloadImageTarget
  containers: WorkloadContainerImage[]
  behavior: WorkloadUpdateBehavior
}

export interface WorkloadImageUpdate {
  type: WorkloadContainerType
  name: string
  previousImage: string
  image: string
}

export interface SetWorkloadImagesResult extends WorkloadImageInventory {
  object: Record<string, unknown>
}

export interface IntegrationCapability {
  state: CapacityIntegrationState
  reasonCode?: string
  cacheUnavailable?: boolean
}

// Feature capabilities based on RBAC permissions
export interface Capabilities {
  configManagement?: 'local' | 'operator' | 'cloud'
  substrateLocalConnection?: boolean
  podExecUID?: boolean
  podDebugImage?: string
  podDebug?: boolean
  exec: boolean           // Terminal feature (pods/exec)
  /** Node terminal permission. False for Cloud non-owners and shared installs without sign-in. When absent, follow exec. */
  nodeDebug?: boolean
  localTerminal: boolean  // Local terminal available (not in-cluster, not disabled)
  clusterProxy?: boolean  // A per-context proxy can be saved; absent on older Radar
  /** Shell family where a hand-off command runs; absent from older Radars. */
  localShell?: 'powershell' | 'posix'
  logs: boolean           // Log viewer (pods/log)
  portForward: boolean    // Port forwarding (pods/portforward)
  secrets: boolean        // List secrets
  secretsUpdate: boolean  // Update secrets (inline editing)
  /** Whether Radar collects Secrets with its own identity. Absent from older Radars: read as 'enabled'. */
  secretCollection?: 'enabled' | 'manual' | 'disabled-by-policy'
  helmWrite: boolean      // Helm write operations (install, upgrade, rollback, uninstall, apply values)
  nodeWrite: boolean      // Node write operations (cordon, uncordon, drain)
  workloadWrites?: WorkloadWritePermissions
  mcpExecTools?: boolean // Full MCP registration; does not grant the caller exec permission
  mcpHelmTools?: boolean // Native Helm MCP tool registered; target Kubernetes permissions still required
  mcpHttpTools?: boolean // Effective in-cluster HTTP registration; services/proxy permission is still required
  mcpReadOnly?: boolean  // Full MCP endpoint is disabled; read-only endpoints remain available
  mcpEnabled: boolean     // MCP server is running
  mcpApplicationEvidence?: boolean
  // Karpenter discovery and NodePool read state. Optional on the wire for the
  // same newer-frontend/older-backend reason as `deployment` below — consumers
  // must treat absence as "unknown" and fall back to discovery signals.
  karpenter?: IntegrationCapability
  // How / where this Radar binary is running. Optional on the wire so a
  // newer frontend (e.g. radar-hub-web bundling a fresher @skyhook-io/radar-app)
  // doesn't crash against an older backend that hasn't shipped the field yet —
  // consumers should default to { mode: 'local' } when absent.
  deployment?: Deployment
  // Optional because Radar Hub can embed a newer frontend against an older
  // in-cluster Radar agent. Features require an explicit server advertisement.
  features?: FeatureCapabilities
  /** Live review-capable action IDs and contract version advertised by Radar. Absent from older Radars. */
  reviewedActions?: ReviewedActionsCapability
  resources?: ResourcePermissions // Per-resource-type permissions
  authEnabled?: boolean   // Auth is enabled on the backend
  username?: string       // Authenticated user's username (when auth enabled)
  /** Integration permissions this install's Helm chart lets Radar Cloud Owners have. Radar Cloud only. */
  ownerAccess?: string[]
  /** Who decides Owners' access, and why the chart leaves out each integration it knows. An older chart leaves out newer integrations, or reports nothing. */
  ownerAccessSetup?: { mode: 'standard' | 'custom-owner' | 'kubernetes' | 'owner-disabled'; blocked?: Record<string, string>; namespaceScoped?: boolean }
  // Which Cloud-connect lane this deployment gets. Optional on the wire:
  // older backends don't advertise it — consumers fall back to wizard links.
  cloudConnect?: CloudConnectCapability
  /** Always true on current Radar; kept for older Hub clients alongside features.gpuAdvisory. */
  gpuAdvisory?: boolean
  // An access check errored, so a false above may be unanswered rather than
  // denied. Older Radars never send it.
  checksIncomplete?: boolean
  /** How Radar impersonates users. Absent without sign-in, in user-token mode, and from older Radars. */
  impersonation?: ImpersonationCapability
  /** Why each false capability is false, keyed by its JSON name ("exec", "workloadWrites.deployments"). Constrained impersonation only. */
  reasons?: Record<string, AccessReason>
  /** What the operator would grant to allow each capability the Radar ceiling refused, keyed like reasons. */
  needs?: Record<string, CeilingNeed>
}

/** Capabilities Radar's ceiling must grant, in namespace when set ("operate in shop"). */
export interface CeilingNeed {
  capabilities: string[]
  namespace?: string
}

/** Why an action isn't available through Radar. */
export type AccessReason =
  | 'user_denied'
  | 'radar_ceiling'
  | 'identity_unsupported'
  | 'check_failed'
  | 'impersonation_unavailable'
  | 'radar_disabled'
  | 'radar_namespace_protected'

export interface ImpersonationCapability {
  mode: 'legacy' | 'constrained'
  /** Constrained only; null until Radar's startup check has answered. */
  available?: boolean | null
  checkedAt?: string
  message?: string
}

/** One permission answer; allowed null means it couldn't be checked. */
export interface AccessAnswer {
  allowed: boolean | null
  reasonCode?: AccessReason
}

/** GET /api/resources/{kind}/{namespace}/{name}/delete-access */
export interface DeleteAccess {
  delete?: AccessAnswer
  forceDelete?: AccessAnswer
}

// CloudConnectCapability picks the Cloud funnel's connect lane: 'driver'
// means the in-product connect flow can run on this server (local, no auth,
// no existing tunnel); 'wizard' routes to the Hub's connect wizard at appUrl.
export interface CloudConnectCapability {
  lane: 'driver' | 'wizard'
  appUrl: string
  // Hub API origin the connect dialog reads its live copy from. Absent means
  // the server decided this deployment must not fetch — consumers render their
  // compiled-in copy instead.
  apiUrl?: string
  // Hide the in-app Radar Cloud hints; the Radar Cloud button stays.
  hintsOff?: boolean
}

export interface FeatureCapabilities {
  /** GET /api/architecture — heuristic business-architecture view in Topology. */
  architecture?: boolean
  /** GET /api/architecture?signals=1 — opt-in Health & Changes and Entry & Policy lens signals. */
  architectureSignals?: boolean
  /** GET /api/architecture/endpoints — compact structured ingress/outbound/cloud-identity inventory. */
  architectureEndpoints?: boolean
  gitopsActionCapabilities?: boolean
  ownerAccessGrantReview?: boolean
  cloudClusterAccess?: boolean
 helmSourceIdentity?: boolean
  helmInventory?: boolean
  /** With secretCollection 'disabled-by-policy', a signed-in person's Secrets list and Secret page are read live as them. */
  secretLiveRead?: boolean
  secretReveal?: boolean
  datadogRightsizing?: boolean
  datadogAgentPresence?: boolean
  openobserveCollectorPresence?: boolean
  openobserveLocalSetup?: boolean
  openobserveLinks?: boolean
  sveltosInventory?: boolean
  resourceReadCoverage?: boolean
  searchCoverage?: boolean
 applicationEvidence?: boolean
  searchEventContent?: boolean
  yamlReview?: boolean
  yamlSchemas?: boolean
  workloadImages?: boolean
  deploymentPause?: boolean
  substrateHealthMetrics?: boolean
  /** GET /api/substrate/* and PUT /api/substrate/connection. */
  substrateWorkspace?: boolean
  /** kagent Agent attribution on Substrate's actors, the actors list's agent and kagent filters, and the per-Agent sessions summary. */
  kagentAttribution?: boolean
  kagentWorkspace?: boolean
  resourceIssues?: boolean
  resourceIssueCoverage?: boolean
  resourceActiveChaos?: boolean
  // GET /api/issues/resource/... with ?correlate=<issueID>
  issueCorrelation?: boolean
  podDebugAccess?: boolean
  /** POST /api/pods/{namespace}/{name}/debug accepts {profile} */
  podDebugProfiles?: boolean
  podDebugStop?: boolean
  podEnvironment?: boolean
  policyResource?: boolean
  workloadHistory?: boolean
  workloadSource?: boolean
  /** This Radar records running-code changes (RunningCodeChanged timeline rows). */
  runningCodeHistory?: boolean
  cnpgWorkspace?: boolean
  cnpgProtectionSetup?: boolean
  cnpgPostureChecks?: boolean
  /** GET /api/agentsandbox/workspace */
  agentSandboxWorkspace?: boolean
  veleroWorkspace?: boolean
  /** POST /api/velero/schedules/{namespace}/{name}/backup */
  veleroBackupNow?: boolean
  /** POST /api/velero/schedules/{namespace}/{name}/{pause|resume} */
  veleroSchedulePause?: boolean
  /** GET /api/velero/runs/{backups|restores} */
  veleroRuns?: boolean
  /** POST /api/velero/backups/{namespace}/{name}/delete and GET .../deletion */
  veleroDeleteBackup?: boolean
  veleroRunArtifacts?: boolean
  veleroRunVolumes?: boolean
  /** POST /api/velero/{backups|restores}/{namespace}/{name}/log/download */
  veleroLogDownload?: boolean
  /** DELETE /api/resources/... honours ?uid=&resourceVersion= preconditions */
  resourceDeletePreconditions?: boolean
  /** POST /api/workloads/{kind}/{ns}/{name}/restart accepts {uid, resourceVersion}; an older Radar ignores the body and restarts unconditionally. */
  workloadRestartPreconditions?: boolean
  rolloutPromoteGate?: boolean
  /** /api/resource-actions/{group}/{kind}/{verb}/{access,preview,execute,observe} */
  resourceActions?: boolean
  gitopsWriteEvidence?: boolean
  agentSigninCheck?: boolean
  serviceEndpointSlices?: boolean
  metalLBAnnouncements?: boolean // GET /api/services/{namespace}/{name}/metallb-announcements
  gatewayRoutes?: boolean // GET /api/gateways/{namespace}/{name}/routes
  trafficRecords?: boolean
  argoRollbackSync?: boolean
  argoSyncInheritance?: boolean
  argoEnableSelfHealOff?: boolean
  clusterScopedPlaceholder?: boolean
  kueuePendingPosition?: boolean
  // GET /api/workloads/rayclusters/{namespace}/{name}/pods. Older Radars that
  // serve the route omit the flag; radarFeatures falls back to v1.15.0.
  rayClusterPods?: boolean
  replicaSetLogs?: boolean
  // Workload Pod info marks native sidecars (containerStatuses[].sidecar).
  podSidecarMarks?: boolean
  kueueQueueWorkloads?: boolean
  capacityKueueAdmission?: boolean
  podFileUpload?: boolean
  loggingPodShipping?: boolean
  loggingPipeline?: boolean
  podFileEdit?: boolean
  vulnerabilities?: boolean
  vulnerabilitiesExport?: boolean // GET /api/vulnerabilities/export
  runtimeAdvisoryChecks?: boolean
  runtimeAdvisoryProgress?: boolean
  vulnerabilityIntel?: boolean // KEV and EPSS on /api/vulnerabilities when Radar Cloud provides them; kev=1
  sealedSecretsController?: boolean // GET /api/sealedsecrets/controller
  traefikRoutes?: boolean // GET /api/traefik/routes
  cronJobTriggerJobName?: boolean
  sealedSecretsCert?: boolean // GET /api/sealedsecrets/cert
  jobRerun?: boolean // POST /api/jobs/{namespace}/{name}/rerun
  workflowStop?: boolean // POST /api/workflows/{namespace}/{name}/stop
  workflowTemplateSubmit?: boolean // POST /api/workflowtemplates/{namespace}/{name}/submit
  kedaPause?: boolean // POST /api/resource-actions/keda.sh/{ScaledObject,ScaledJob}/{pause,resume}/...
  constrainedImpersonation?: boolean // capabilities.impersonation and capabilities.reasons
  resourceDeleteAccess?: boolean // GET /api/resources/{kind}/{namespace}/{name}/delete-access
  nodeAllocatedResources?: boolean // GET /api/nodes/{name}/allocated
  managedWorkloadHealth?: boolean // GET /api/workloads/managed-health
  managedWorkloadHealthSveltos?: boolean
  sveltosDestinations?: boolean // GET /api/sveltos/destinations
  topNodesCoverage?: boolean // GET /api/metrics/top/nodes?coverage=1
  nodeLimits?: boolean // Pod limits in GET /api/nodes/{name}/allocated and /api/metrics/top/nodes?coverage=1
  gpuTelemetry?: boolean // GET /api/prometheus/gpu/{cluster,nodes/{name},workloads/{kind}/{namespace}/{name}}
  gpuWorkspace?: boolean // GET /api/gpus/workspace, /api/gpus/devices, /api/gpus/workloads
  gpuAdvisory?: boolean // GET /api/prometheus/gpu/{workloads/{kind}/{namespace}/{name},nodes/{name}}/advisory
  gpuAdvisoryFleet?: boolean // GET /api/gpus/advisories
  gpuHistory?: boolean // ?range= on the GPU telemetry routes, for charts over time
  gpuFleetTelemetry?: boolean // GET /api/gpus/telemetry
  gpuTelemetrySort?: boolean // ?sort=compute|memory on GET /api/gpus/{devices,workloads}
  servingMetrics?: boolean // GET /api/prometheus/serving/workloads/{kind}/{namespace}/{name}
}

// DeploymentMode is the closed set of topologies Radar can run in.
// `local` is a developer's machine with a kubeconfig (most OSS use).
// `in-cluster` is a Radar pod inside the cluster, no kubeconfig.
// `cloud` is in-cluster + tunneled to Radar Cloud's hub — UI suppresses
// chrome the hub already renders (cluster headline, local-MCP card).
export type DeploymentMode = 'local' | 'in-cluster' | 'cloud'

export interface Deployment {
  mode: DeploymentMode
}

// Core node kinds that have specific UI handling
//
// When adding a new kind here, also update:
// - ALL_NODE_KINDS in App.tsx
// - TopologyFilterSidebar.tsx RESOURCE_KINDS array
// - K8sResourceNode.tsx NODE_DIMENSIONS
// - resource-icons.ts KIND_ICON_MAP
// - kindToPlural in navigation.ts (if irregular plural)
// - badge-colors.ts KIND_BADGE_COLORS + KIND_BADGE_BORDERED
// - layout.ts kindPriority in pickGroupName()
// - resource-hierarchy.ts kindPriority maps + appLabelEligibleKinds
export type CoreNodeKind =
  | 'Internet'
  | 'Ingress'
  | 'Gateway'
  | 'ListenerSet'
  | 'HTTPRoute'
  | 'GRPCRoute'
  | 'TCPRoute'
  | 'UDPRoute'
  | 'TLSRoute'
  | 'Service'
  | 'Deployment'
  | 'Rollout'
  | 'Application' // ArgoCD Application
  | 'Kustomization' // FluxCD Kustomization
  | 'HelmRelease' // FluxCD HelmRelease
  | 'GitRepository' // FluxCD GitRepository
  | 'DaemonSet'
  | 'StatefulSet'
  | 'ReplicaSet'
  | 'Pod'
  | 'PodGroup'
  | 'RunGroup' // folded runs of one Job or Workflow definition, added in the browser
  | 'ConfigMap'
  | 'Secret'
  | 'ServiceAccount'
  | 'SealedSecret'
  | 'ServiceMonitor'
  | 'PodMonitor'
  | 'HorizontalPodAutoscaler'
  | 'Job'
  | 'CronJob'
  | 'JobSet' // jobset.x-k8s.io JobSet
  | 'Workflow'
  | 'CronWorkflow'
  | 'WorkflowTemplate'
  | 'ClusterWorkflowTemplate'
  | 'PersistentVolumeClaim'
  | 'Node'
  | 'Namespace'
  | 'KnativeService'
  | 'KnativeConfiguration'
  | 'KnativeRevision'
  | 'KnativeRoute'
  | 'Broker'
  | 'Trigger'
  | 'PingSource'
  | 'ApiServerSource'
  | 'ContainerSource'
  | 'SinkBinding'
  | 'Channel'
  | 'IngressRoute'       // Traefik IngressRoute
  | 'IngressRouteTCP'    // Traefik IngressRouteTCP
  | 'IngressRouteUDP'    // Traefik IngressRouteUDP
  | 'Middleware'          // Traefik Middleware
  | 'MiddlewareTCP'      // Traefik MiddlewareTCP
  | 'TraefikService'     // Traefik TraefikService
  | 'ServersTransport'   // Traefik ServersTransport
  | 'ServersTransportTCP' // Traefik ServersTransportTCP
  | 'TLSOption'          // Traefik TLSOption
  | 'TLSStore'           // Traefik TLSStore
  | 'HTTPProxy'          // Contour HTTPProxy
  | 'CAPICluster'        // Cluster API Cluster
  | 'MachineDeployment'  // Cluster API MachineDeployment
  | 'MachineSet'         // Cluster API MachineSet
  | 'Machine'            // Cluster API Machine
  | 'MachinePool'        // Cluster API MachinePool
  | 'KubeadmControlPlane' // Cluster API KubeadmControlPlane
  | 'ClusterClass'       // Cluster API ClusterClass
  | 'MachineHealthCheck' // Cluster API MachineHealthCheck
  | 'CalicoNetworkPolicy'
  | 'CalicoGlobalNetworkPolicy'
  | 'CalicoStagedNetworkPolicy'
  | 'CalicoStagedGlobalNetworkPolicy'
  | 'CalicoStagedKubernetesNetworkPolicy'

// NodeKind can be a core kind or any arbitrary CRD kind string
export type NodeKind = CoreNodeKind | (string & {})

/** Short display names for verbose K8s kind names */
export function displayKind(kind: string): string {
  const shortNames: Record<string, string> = {
    HorizontalPodAutoscaler: 'HPA',
    PersistentVolumeClaim: 'PVC',
    ServiceAccount: 'Service Account',
    SealedSecret: 'Sealed Secret',
    ServiceMonitor: 'Service Monitor',
    PodMonitor: 'Pod Monitor',
    EC2NodeClass: 'NodeClass',
    KnativeService: 'Knative Svc',
    KnativeConfiguration: 'Knative Config',
    KnativeRevision: 'Revision',
    KnativeRoute: 'Route',
    ApiServerSource: 'ApiSrc',
    ContainerSource: 'ContainerSrc',
    IngressRouteTCP: 'TCP Route',
    IngressRouteUDP: 'UDP Route',
    MiddlewareTCP: 'MW TCP',
    TraefikService: 'Traefik Svc',
    ServersTransport: 'Transport',
    ServersTransportTCP: 'Transport TCP',
    CAPICluster: 'Cluster',
    MachineDeployment: 'Machine Deploy',
    MachineSet: 'MachineSet',
    Machine: 'Machine',
    MachinePool: 'MachinePool',
    KubeadmControlPlane: 'Control Plane',
    ClusterClass: 'ClusterClass',
    MachineHealthCheck: 'Health Check',
    CalicoNetworkPolicy: 'Calico NetworkPolicy',
    CalicoGlobalNetworkPolicy: 'Calico GlobalNetworkPolicy',
    CalicoStagedNetworkPolicy: 'Calico StagedNetworkPolicy',
    CalicoStagedGlobalNetworkPolicy: 'Calico StagedGlobalNetworkPolicy',
    CalicoStagedKubernetesNetworkPolicy: 'Calico StagedKubernetesNetworkPolicy',
  }
  return shortNames[kind] || kind
}

export type HealthStatus = 'healthy' | 'degraded' | 'unhealthy' | 'neutral' | 'unknown'

export type EdgeType = 'routes-to' | 'exposes' | 'manages' | 'uses' | 'configures' | 'protects' | 'references'

export interface TopologyNode {
  id: string
  kind: NodeKind
  name: string
  status: HealthStatus
  data: Record<string, unknown>
}

export interface TopologyEdge {
  id: string
  source: string
  target: string
  type: EdgeType
  label?: string
  partial?: boolean
  /** Hover tooltip for the edge label. Used by the Reachability view to keep the
   *  DECLARED route path available when the label shows an overridden tested path. */
  labelTitle?: string
  skipIfKindVisible?: string // Hide this edge if this kind is visible (for shortcut edges)
  policyEffect?: 'allowed' | 'blocked' | 'unprotected'
  /** Reachability outcome for THIS route/hop edge (distinct from policyEffect, a
   *  NetworkPolicy concept). When set, the topology renderer colors the edge by
   *  reachability: verified/reached = green, unreachable = red, blocked (downstream
   *  of a break) = dashed gray, not-tested = neutral. Used by the Reachability view. */
  reachOutcome?: 'verified' | 'reached' | 'unreachable' | 'blocked' | 'not-tested'
}

export interface Topology {
  nodes: TopologyNode[]
  edges: TopologyEdge[]
  warnings?: string[] // Warnings about resources that failed to load
  largeCluster?: boolean // True if cluster exceeds large cluster threshold
  hiddenKinds?: string[] // Resource kinds auto-hidden for performance
  requiresNamespaceFilter?: boolean // True if cluster is too large for all-namespace topology
  estimatedNodes?: number // Pre-build node count estimate
  summaryMode?: boolean // True when the pod tier was collapsed into per-workload/service counts
  crdDiscoveryStatus?: 'idle' | 'discovering' | 'ready' // CRD discovery status
}

// PodSummary is stamped onto a workload or service node's data in summary mode.
export interface PodSummary {
  total: number
  healthy: number
  degraded: number
  unhealthy: number
}

// K8s Event (from SSE stream)
export interface K8sEvent {
  kind: string
  group?: string
  namespace: string
  name: string
  operation: 'add' | 'update' | 'delete'
  timestamp?: number
  diff?: DiffInfo
}

// Diff information for resource changes
export interface DiffInfo {
  fields: FieldChange[]
  summary: string
}

export interface FieldChange {
  path: string
  oldValue: unknown
  newValue: unknown
}

// Owner information for managed resources
export interface OwnerInfo {
  kind: string
  name: string
  apiVersion?: string
}

// Event source types for the new timeline API
export type EventSource = 'informer' | 'k8s_event' | 'historical'

// Event types for the new timeline API
export type EventType = 'add' | 'update' | 'delete' | 'Normal' | 'Warning'

// Unified timeline event (from /api/changes and /api/timeline)
// Uses the canonical format from timeline.TimelineEvent in the backend
export interface TimelineEvent {
  id: string
  timestamp: string // ISO date string
  source: EventSource // Where event originated: 'informer', 'k8s_event', 'historical'
  // Store-assigned arrival number (monotonic per store instance). The delta
  // cursor keys on it — arrival order, not event time, so late-arriving
  // events can't slip behind a client's cursor.
  seq?: number

  // Resource identity
  kind: string
  apiVersion?: string // e.g. "apps/v1", "cluster.x-k8s.io/v1beta1"
  namespace: string
  name: string
  uid?: string

  // Resource metadata - when the resource was actually created in K8s
  // This is different from timestamp which is when we observed the event
  createdAt?: string // ISO date string

  // Event details
  eventType: EventType // 'add', 'update', 'delete', 'Normal', 'Warning'
  reason?: string
  message?: string

  // Rich context
  diff?: DiffInfo
  healthState?: HealthStatus
  owner?: OwnerInfo
  labels?: Record<string, string> // For app-label grouping

  // K8s Event specific
  count?: number

  // Correlation
  correlationId?: string
}

// Helper to check if event is a change (vs K8s event)
export function isChangeEvent(event: TimelineEvent): boolean {
  return event.source === 'informer' || event.source === 'historical'
}

// Helper to check if event is a K8s Event object
export function isK8sEvent(event: TimelineEvent): boolean {
  return event.source === 'k8s_event'
}

// Helper to check if event is historical (reconstructed from metadata)
export function isHistoricalEvent(event: TimelineEvent): boolean {
  return event.source === 'historical'
}

// Helper to check if event is an add/update/delete operation
export function isOperation(eventType: EventType): eventType is 'add' | 'update' | 'delete' {
  return eventType === 'add' || eventType === 'update' || eventType === 'delete'
}

// Check if a resource kind is a top-level workload (representative in timeline)
// These are the "root" resources that own/manage others
export function isWorkloadKind(kind: string): boolean {
  return [
    'Deployment', 'Rollout', 'DaemonSet', 'StatefulSet',
    'Service', 'Job', 'CronJob',
    'Workflow', 'CronWorkflow', // Argo Workflows
    'Application', // ArgoCD Application
    'Kustomization', 'HelmRelease', // FluxCD controllers
    'GitRepository', 'OCIRepository', 'HelmRepository', // FluxCD sources
    'KnativeService', // Knative Serving
  ].includes(kind)
}

export function isDeploymentLikeWorkloadKind(kind: string, group = ''): boolean {
  switch (kind) {
    case 'Deployment':
    case 'ReplicaSet':
    case 'StatefulSet':
    case 'DaemonSet':
      return group === '' || group === 'apps'
    case 'Rollout':
      return group === '' || group === 'argoproj.io'
    default:
      return false
  }
}

// Check if a resource kind is typically managed by another
export function isManagedKind(kind: string): boolean {
  return ['ReplicaSet', 'Pod', 'Event'].includes(kind)
}

// Timeline filter options
export interface TimelineFilters {
  namespace: string
  kinds: string[]
  eventTypes: ('change' | 'k8s_event')[]
  healthStates: string[]
  timeRange: TimeRange
}

export type TimeRange = '5m' | '30m' | '1h' | '6h' | '24h' | '7d' | '30d' | 'all'

// Cluster info
export interface ClusterInfo {
  context: string
  cluster: string
  platform: string
  kubernetesVersion: string
  nodeCount: number
  podCount: number
  namespaceCount: number
  inCluster: boolean
  crdDiscoveryStatus?: 'idle' | 'discovering' | 'ready'
}

// Context info for context switching
export interface ContextInfo {
  name: string
  /** Original context name inside its source file. Set for isolated sources
   *  so display code need not infer backend-added collision qualifiers. */
  originalName?: string
  cluster: string
  user: string
  namespace: string
  isCurrent: boolean
  /** Source kubeconfig label (e.g. "kube-cluster-paris"). Set by the backend
   *  for contexts loaded through the isolated source registry. */
  source?: string
  /** AWS profile extracted from the exec plugin's --profile arg or AWS_PROFILE
   *  env var. Present only for EKS contexts that pin a profile. */
  awsProfile?: string
  /** Proxy saved for this context in Radar, without credentials. */
  proxyUrl?: string
  /** Why Radar can't read its saved proxies; it then connects without one. */
  proxyError?: string
  /** Why Radar doesn't use the proxy saved for this context; it connects without it. */
  proxyIssue?: 'invalid' | 'server_changed' | 'insecure_tls'
  /** The connection to this context doesn't use what is saved now: reconnecting applies it. */
  proxyPending?: boolean
}

// Namespace
export interface Namespace {
  name: string
  status: string
}

// Main view type (which screen we're on)
export type MainView = 'home' | 'topology' | 'resources' | 'timeline' | 'helm'

// Topology view mode (for backwards compatibility, also exported as ViewMode)
// NOTE: 'resources' matches Go backend constant in pkg/topology/types.go;
// 'architecture' is backed by /api/architecture.
// 'traffic' is deprecated (removed in Radar) and retained in the union only so
// older @skyhook-io/radar-app consumers remain type-compatible with newer k8s-ui
// minor/patch builds; TopologyGraph treats it identically to 'resources'.
export type TopologyMode = 'architecture' | 'resources' | 'fleet' | 'traffic'
export type ViewMode = 'architecture' | 'resources' | 'fleet' | 'traffic'

// Grouping mode
export type GroupingMode = 'none' | 'namespace' | 'app' | 'label'

// Group info for topology
export interface TopologyGroup {
  id: string
  type: 'namespace' | 'app' | 'label'
  name: string
  label?: string // for label-based grouping
  nodeCount: number
  collapsed?: boolean
}

// Selected resource (for resources view drawer)
// What installs and reconciles a Helm release. Tool is "flux", "k3s", or a
// tool a newer Radar knows; consumers show Kind and the object for any tool.
export interface HelmReleaseController {
  tool: string
  kind: string
  group: string
  namespace: string
  name: string
  // Where values are changed when that is a separate object. exists: true
  // it was read, false a complete read found none (create it), absent unknown.
  valuesRef?: { kind: string; group: string; namespace: string; name: string; exists?: boolean }
  // k3s: the Addon (server manifest) that applies and re-applies the HelmChart.
  addon?: string
}

export interface SelectedResource {
  kind: string
  namespace: string
  name: string
  group?: string  // API group for CRDs (e.g., 'metrics.k8s.io')
}

// Resolved envFrom ConfigMap/Secret data for pod env var expansion
export interface ResolvedEnvFromEntry {
  keys: string[]
  values: Record<string, string>
  isSecret: boolean
}
export type ResolvedEnvFromKey = `configmap:${string}` | `secret:${string}`
export type ResolvedEnvFrom = Partial<Record<ResolvedEnvFromKey, ResolvedEnvFromEntry>>

export type PodEnvironmentValueState = 'resolved' | 'masked' | 'unavailable' | 'missing' | 'denied'

export interface PodEnvironmentSource {
  kind: string
  name?: string
  key?: string
  variable?: string
}

export interface PodEnvironmentEvidence {
  kind: 'modified' | 'removed' | 'added'
  changedAt: string
  message?: string
}

export interface PodEnvironmentRow {
  name: string
  value?: string
  state: PodEnvironmentValueState
  sensitive?: boolean
  source: PodEnvironmentSource
  dependencies?: PodEnvironmentSource[]
  shadowedSources?: PodEnvironmentSource[]
  message?: string
  optional?: boolean
  missingImpact?: 'startupBlocked' | 'restartBlocked'
  runtimeDependent?: boolean
  currentPodValue?: boolean
  placeholder?: boolean
  evidence?: PodEnvironmentEvidence
}

export interface PodEnvironmentContainer {
  name: string
  role: 'container' | 'init' | 'sidecar'
  rows: PodEnvironmentRow[]
  truncated?: boolean
}

export interface PodEnvironmentResponse {
  containers: PodEnvironmentContainer[]
  coverage: {
    observedSince?: string
    degraded?: boolean
    degradedReason?: string
    saturated?: boolean
  }
  partial?: boolean
  truncated?: boolean
}

export interface PodEnvironmentRevealResponse {
  value: string
  encoding: 'utf8' | 'base64'
}

// Resource reference (for relationships)
export interface ResourceRef {
  kind: string
  namespace: string
  name: string
  group?: string  // API group for CRDs (e.g., 'cert-manager.io')
  /**
   * Set when the subject's own spec names this object but the viewer may not
   * read it ('denied'), or Radar couldn't check the viewer's access
   * ('access_unverified'). Only the name
   * is known: not whether it exists, nor its state. Absent means no qualifier
   * was recorded, not that the object exists.
   */
  state?: 'denied' | 'access_unverified'
  /** What the relationship rule that linked this object says the link means; only on references and referencedBy. */
  label?: string
}

// Computed relationships for a resource
export interface Relationships {
  /** Istio registry domain supplied by the producer; omitted when unknown. */
  istioServiceDomain?: string
  reflection?: {
    source?: ResourceRef
    sourceResourceVersion?: string
    mirrors?: ResourceRef[]
  }
  owner?: ResourceRef        // The owner Kubernetes acts through: the controller reference, else the only reference
  owners?: ResourceRef[]     // Every owner reference that resolves to an existing owner
  deployment?: ResourceRef   // Grandparent Deployment (for Pods owned by ReplicaSets)
  managedBy?: ResourceRef[]  // Topmost meaningful manager(s): GitOps controller (ArgoCD Application / Flux Kustomization / Flux HelmRelease), Helm release, or the topmost K8s owner. Synthesized server-side; replaces client-side detectGitOpsOwner.
  children?: ResourceRef[]   // Objects whose owner references name this one, less olderRevisions
  // Children kept apart because they only keep history: ReplicaSets that run
  // no Pods and aren't their owner's current revision. ownership.children
  // covers both lists together.
  olderRevisions?: ResourceRef[]
  // Management without an owner reference: GitOps member lists, class
  // bindings, spec and status references. Never ownership or garbage collection.
  managers?: ResourceRef[]
  manages?: ResourceRef[]
  /** How complete the owner-reference and recorded-membership answers are.
   * Absent: no completeness is claimed, whether because the server answers
   * Owner and Children from graph edges or because the resource is an Event. */
  ownership?: OwnershipCoverage
  services?: ResourceRef[]
  ingresses?: ResourceRef[]
  gateways?: ResourceRef[]
  routes?: ResourceRef[]
  configRefs?: ResourceRef[]
  consumers?: ResourceRef[]
  scalers?: ResourceRef[]
  storageRefs?: ResourceRef[]
  dependencies?: ResourceRef[]
  dependents?: ResourceRef[]
  // Links the org's relationship rules declare: what this object names, and
  // what names it. A rule says only that a field names an object.
  references?: ResourceRef[]
  referencedBy?: ResourceRef[]
  monitors?: ResourceRef[]
  monitorTargets?: ResourceRef[]
  backends?: ResourceRef[]
  routedFrom?: ResourceRef[]
  protects?: ResourceRef[]
  healthChecks?: ResourceRef[]
  stagedPolicies?: ResourceRef[]
  scaleTarget?: ResourceRef
  pdbs?: ResourceRef[]              // PodDisruptionBudgets protecting this workload
  networkPolicies?: ResourceRef[]   // NetworkPolicy / CiliumNetworkPolicy / ClusterNetworkPolicy variants selecting this workload
  pods?: ResourceRef[]
  serviceAccount?: ResourceRef      // For Pods: derived from pod.spec.serviceAccountName
  node?: ResourceRef                // For scheduled Pods: derived from pod.spec.nodeName
  resourceClaims?: ResourceRef[]    // For Pods: DRA ResourceClaims (direct + template-generated)
}

/** A kind Radar couldn't read, in namespace or (without one) in several or all of them, or the cluster for a cluster-scoped kind; reason is a readreason code. No kind stands for kinds discovery didn't list; no group is the core group. */
export interface OwnershipGap {
  group?: string
  kind?: string
  namespace?: string
  reason: string
}

export interface OwnershipCoverage {
  /** The owner reference's state when no owner is named: gone, replaced, withheld, unknown, unresolvable, excluded (it names an Event) or several. */
  primaryOwnerState?: string
  /** The owner the reference names when it is gone, replaced or unknown. */
  ownerRef?: ResourceRef
  /** A readreason code saying why an unknown owner couldn't be checked. */
  ownerReason?: string
  children: {
    /** Children are every child the viewer may read. */
    complete: boolean
    notChecked?: OwnershipGap[]
    truncated?: boolean
    /** The viewer may read only some of the places children could be. */
    narrowed?: boolean
  }
  /** For a GitOps manager whose status lists its members. */
  manages?: {
    membership: 'recorded' | 'remote' | 'unreadable'
    /** A readreason code when the member list couldn't be read, as opposed to the status recording none. */
    unavailableReason?: string
    missing?: number
    withheld?: number
    unknown?: number
    truncated?: boolean
  }
  /** Set when the search for the GitOps managers whose status lists this resource, for `managers`, couldn't settle every one the viewer may read. */
  managers?: {
    /** Managers with a member list Radar can't read, any of which may list this resource. */
    unreadable?: number
    /** Managers listing this resource's coordinates for a cluster Radar can't confirm is this one. */
    remote?: number
    notChecked?: OwnershipGap[]
  }
  /** What manages this resource, from its own evidence or its nearest controller ancestor's. Absent means no answer (a Radar that predates it, or unavailableReason), never "none". */
  manager?: ManagerAnswer
  /** A readreason code when Radar couldn't answer at all. */
  unavailableReason?: string
}

/** What manages a resource: the managers whose status lists name it and what its metadata claims. It names no winner the evidence doesn't support. */
export interface ManagerAnswer {
  /** none: no evidence in what Radar collects and the viewer may read, never "unmanaged". */
  state: 'shared' | 'disagree' | 'agree' | 'listed' | 'claimed' | 'unknown' | 'none'
  /** The manager to show first, never a verdict: the recorder for agree/listed; for shared, the one recorder a claim names, if exactly one; for claimed, the manager every claim names, if they agree. Its namespace is "" when it comes from a claim that names none. */
  lead?: ResourceRef
  /** The evidence on the resource itself. */
  direct: ManagerEvidence
  /** The nearest controller ancestor's evidence that settles it when the resource's own doesn't, or, when nothing does and the resource makes no claim that isn't copied, the nearest ancestor that makes one; state and lead then come from it. */
  via?: ManagerEvidence
  /** Other objects the walk passed that make claims, in chain order. When via is a fallback to the nearest claim, claims farther up stay here. */
  between?: ManagerEvidence[]
  /** Why a walk that found no settling evidence stopped short. Absent when evidence settled it first, or the walk reached the chain's top. */
  chainEnd?: 'unfollowed' | 'cycle' | 'truncated'
  /** The controller reference the walk couldn't follow, when chainEnd is unfollowed. */
  stop?: {
    at: ResourceRef
    /** As primaryOwnerState: gone, replaced, withheld, unknown, unresolvable or excluded. */
    state: string
    /** The owner the reference names when it is gone, replaced or unknown. */
    owner?: ResourceRef
    /** A readreason code when the owner is unknown. */
    reason?: string
  }
  /** The viewer's access is restricted, so the evidence is the part it may read. */
  narrowed?: boolean
}

export interface ManagerEvidence {
  object: ResourceRef
  /** Local managers whose status lists name it. */
  recorders?: ResourceRef[]
  /** Managers its own metadata names. */
  claims?: ManagerClaim[]
}

/** source, check, and the answer's state and chainEnd may gain values in newer Radars: show an unfamiliar one generically and never treat it as confirming. */
export interface ManagerClaim {
  /** Its namespace is "" when the metadata doesn't say. */
  manager: ResourceRef
  source: 'flux-helm-labels' | 'flux-kustomize-labels' | 'flux-resourceset-labels' | 'argo-tracking-id' | 'argo-instance-label' | 'helm-release' | 'sveltos-profile'
  check: 'recorded' | 'omitted' | 'unreadable' | 'remote' | 'missing' | 'not-recording' | 'unresolved' | 'withheld' | 'unchecked'
  /** An Argo CD tracking ID naming another object. */
  copied?: boolean
  /** Copied, or an instance label or Helm or Sveltos annotations on an object a controller owns: it doesn't stop the walk. One that isn't copied can still answer when nothing on the chain settles it. */
  weak?: boolean
}

// Parsed X.509 certificate metadata (from backend cert parsing)
export interface CertificateInfo {
  subject: string
  organizations?: string[]
  sans?: string[]
  issuer: string
  selfSigned?: boolean
  keyType: string
  serialNumber: string
  notBefore: string
  notAfter: string
  daysLeft: number
  expired?: boolean
}

export interface SecretCertificateInfo {
  certificates: CertificateInfo[]
  additionalKeys?: Record<string, CertificateInfo[]>
}

/** How much of a CertificateSigningRequest payload Radar could read (pkg/csr). */
export type CSRDecodeStatus = 'absent' | 'decoded' | 'partial' | 'invalid'

/** The PKCS#10 request: the identity its creator asked for, not what was approved or issued. */
export interface CSRRequestDetails {
  status: CSRDecodeStatus
  error?: string
  subject?: string
  commonName?: string
  organizations?: string[]
  dnsNames?: string[]
  ipAddresses?: string[]
  emailAddresses?: string[]
  uris?: string[]
  /** Set when the request has a SAN extension but none of its names is a type Radar reads. */
  unreadableSANs?: boolean
  publicKey?: string
  signatureAlgorithm?: string
  /** Set when the request parses but is not signed by its own key. */
  signatureError?: string
}

export interface CSRIssuedCertificate extends CertificateInfo {
  /** The whole subject; CertificateInfo.subject keeps only the common name. */
  subjectDN?: string
  emailAddresses?: string[]
  uris?: string[]
}

export interface CSRCertificateDetails {
  status: CSRDecodeStatus
  certificates?: CSRIssuedCertificate[]
  /** Each part of status.certificate that is not a readable certificate. */
  problems?: string[]
}

/** Decoded spec.request and status.certificate of a CertificateSigningRequest. */
export interface CertificateSigningRequestDetails {
  request: CSRRequestDetails
  certificate: CSRCertificateDetails
}

export type HPADiagnosisState =
  | 'ok'
  | 'scaling_up'
  | 'scaling_down'
  | 'limited_max'
  | 'limited_min'
  | 'metrics_unavailable'
  | 'metrics_incomplete'
  | 'unable_to_scale'
  | 'scaled_to_zero'
  | 'disabled'
  | 'pinned'
  | 'stale'
  | 'stabilized'
  | 'scale_up_stabilized'
  | 'unknown'

export interface HPABounds {
  min: number
  max: number
  current: number
  desired: number
  observedGeneration?: number
  generation?: number
}

// The subset of an HPA diagnosis that HPADiagnosisSummary presents. Producers
// that carry a richer or looser envelope (Radar's own HPADiagnosis, the
// investigation evidence projection) extend this so the presentation rules —
// state severity, state label, reason redundancy — cannot drift per surface.
export interface HPADiagnosisView {
  state: HPADiagnosisState
  summary: string
  bounds?: HPABounds
  reasons?: HPAReasonSummary[]
}

export interface HPADiagnosis extends HPADiagnosisView {
  target: {
    apiVersion?: string
    kind?: string
    name?: string
  }
  bounds: HPABounds
  /** Spec order keeps source references paired with values; unmatched status entries follow. */
  metrics?: HPAMetricSummary[]
}

export interface HPAReasonSummary {
  id: string
  message: string
  detail?: string
  conditionType?: string
  conditionReason?: string
}

export interface HPAMetricSummary {
  type: string
  name: string
  current?: string
  target?: string
  status: string
  /** Resource metrics: the target beside the scale target's pod requests and limits. Absent from older Radar. */
  sizing?: HPAMetricSizing
}

/** One pod's effective requests and limits. Per pod for a Resource metric, for `container` alone for a ContainerResource metric. */
export interface HPAMetricSizing {
  /** The scale target's newest live pod, or its pod template when it has no live pod. */
  source: 'pod' | 'template'
  container?: string
  /** Absent when nothing sets a request, or when only some containers do and the total is unknown (requestPartial). Same for limit. */
  request?: string
  requestPartial?: boolean
  limit?: string
  limitPartial?: boolean
  /** A percentage target is rounded. Absent when it has no request to apply to. */
  targetAmount?: string
  requestMultiple?: number
  /** Absent also when the limit is unknown. */
  targetAtOrAboveLimit?: boolean
}

/** Current findings from one bounded local inventory, independent of parent health.
 * No groups or no findings never establishes absence of associations or recovery. */
export interface RelatedFindingsGroup {
  /** Association anchor; each finding identifies its own subject. */
  associatedVia: IssueResourceRef
  /** Nonempty finite set of resource kinds selected for assessment; names, when present, lists all. */
  kinds: { count: number; names?: ReadKindRef[] }
  /** Authorized candidate resource snapshots, not findings or API calls. */
  checked: number
  /** Checked snapshots the producer could not assess, not known inactive states.
   * checked - unknown is not a healthy count. */
  unknown: number
  findings?: Issue[]
  /** Inventory-read limitations; always an array, including when empty. */
  gaps: ReadGap[]
  /** Findings were omitted from output; inventory read failures use gaps. */
  truncated?: boolean
}

// Resource with computed relationships and optional certificate info (API response wrapper)
export interface ResourceWithRelationships<T = unknown> {
  /** Optional association bundle; absence is not an all-clear. */
  relatedFindings?: RelatedFindingsGroup[]
  resource: T
  relationships?: Relationships
  certificateInfo?: SecretCertificateInfo
  hpaDiagnosis?: HPADiagnosis
  /** Absent from Radar versions that predate CertificateSigningRequest decoding. */
  certificateSigningRequest?: CertificateSigningRequestDetails
  sveltos?: SveltosResourceFacts
  /** Explains why policy blocks an explicit Secret reveal. */
  secretValuesWithheld?: SecretValuesWithheld
}

export interface SecretValuesWithheld {
  error_code: string
  error: string
  ceiling?: CeilingNeed
}

export type GatewayRouteState = 'accepted' | 'rejected' | 'unresolved' | 'unknown' | 'pending' | 'unreported'

export interface GatewayRouteVerdict {
  route: ResourceRef
  listener?: string
  port?: number
  state: GatewayRouteState
  reason?: string
  message?: string
}

export interface GatewayRoutesCoverage {
  restricted?: boolean
  permissionCheckFailed?: boolean
  unsyncedKinds?: string[]
  unavailableKinds?: string[]
}

export interface GatewayRoutesSummary {
  routes: GatewayRouteVerdict[]
  total: number
  truncated?: boolean
  coverage?: GatewayRoutesCoverage
}

// API Resource (from discovery endpoint)
export type DynamicObservationState =
  | 'unwatched'
  | 'deferred'
  | 'syncing'
  | 'synced'
  | 'denied'
  | 'unsupported'

export type DynamicObservationScope = 'cluster' | 'explicit_namespaces'

/** Initial sync and viewer-visible scope, not watch health or authorization.
 * Origin/start time and projection flags are omitted; none proves freshness. */
export interface DynamicResourceObservation {
  /** Time of a retained probe decision, not resource freshness. */
  observedAt?: string
  state: DynamicObservationState
  scope?: DynamicObservationScope
  namespaces?: string[]
  truncated?: boolean
  reasonCode?: string
}

export interface APIResource {
  group: string
  version: string
  kind: string
  name: string // Plural name (e.g., "deployments")
  namespaced: boolean
  isCrd: boolean
  /** Confirmed, readable cached CRD identity; never inferred from isCrd. */
  definitionName?: string
  featured?: boolean
  verbs: string[]
  /** kubectl short names from API discovery (e.g. "pdb"). Absent on older Radar. */
  shortNames?: string[]
  observation?: DynamicResourceObservation
}

// Helm release types
export interface HelmRelease {
  name: string
  namespace: string
  // Empty means Helm stores release metadata in namespace.
  storageNamespace?: string
  chart: string
  chartVersion: string
  appVersion: string
  status: string
  revision: number
  updated: string // ISO date string
  lastOperation?: HelmOperation
  operations?: HelmOperation[]
  // Health summary from owned resources
  resourceHealth?: 'healthy' | 'degraded' | 'unhealthy' | 'neutral' | 'unknown'
  healthIssue?: string    // Primary issue if unhealthy (e.g., "OOMKilled")
  healthSummary?: string  // Brief summary like "2/3 pods ready"
  /** Workloads and Pods whose live status wasn't read; other unread objects keep per-resource markers. */
  statusUnreadCount?: number
  // Flux ownership remains visible when the controller reference is withheld.
  managedByFlux?: boolean
  // Readable controller reference, in namespace/name form.
  managedByFluxHelmRelease?: string
  // k3s/RKE2 ownership, kept when the controller (its HelmChart) is withheld.
  managedByK3s?: boolean
  // The controller that installs this release from its own definition (Flux,
  // k3s, …); a Helm change made here can be overwritten by it. Older Radar sends only
  // managedByFluxHelmRelease.
  controller?: HelmReleaseController
}

export interface HelmRevision {
  revision: number
  status: string
  chart: string
  appVersion: string
  description: string
  updated: string // ISO date string
  deleted?: string
}

export type HelmOperationKind = 'release_failed' | 'upgrade_failed' | 'upgrade_rolled_back' | 'rollback' | 'pending'
export type HelmOperationStatus = 'failed' | 'rolled_back' | 'completed' | 'stuck_pending'
export type HelmOperationConfidence = 'high' | 'medium' | 'low'
export type HelmOperationSource = 'helm_status' | 'helm_history'

export interface HelmOperation {
  kind: HelmOperationKind
  status: HelmOperationStatus
  source: HelmOperationSource
  confidence: HelmOperationConfidence
  message: string
  rawMessage?: string
  evidence?: string
  failureDescription?: string
  revision?: number
  failedRevision?: number
  rollbackRevision?: number
  targetRevision?: number
  pendingStatus?: string
  updated?: string
}

export type HelmOperationInsightState = 'active' | 'recovered'

export interface HelmSuggestedCompare {
  revision1: number
  revision2: number
  reason?: string
}

export interface HelmOperationInsight {
  state: HelmOperationInsightState
  primaryResource?: HelmOwnedResource
  relatedResources?: HelmOwnedResource[]
  signalCount?: number
  suggestedCompare?: HelmSuggestedCompare
}

export interface HelmReleaseDetail {
  name: string
  namespace: string
  // Empty means Helm stores release metadata in namespace.
  storageNamespace?: string
  chart: string
  chartVersion: string
  appVersion: string
  status: string
  revision: number
  updated: string
  description: string
  notes: string
  history: HelmRevision[]
  resources: HelmOwnedResource[]
  resourceHealth?: 'healthy' | 'degraded' | 'unhealthy' | 'neutral' | 'unknown'
  healthIssue?: string
  healthSummary?: string
  /** See HelmRelease.statusUnreadCount. */
  statusUnreadCount?: number
  hooks?: HelmHook[]
  hookDiagnostics?: HookDiagnostic[]
  readme?: string
  dependencies?: ChartDependency[]
  lastOperation?: HelmOperation
  operations?: HelmOperation[]
  operationInsight?: HelmOperationInsight
  suggestedRollbackRevision?: number
  // Ownership is retained even when the controller reference is withheld.
  managedByFlux?: boolean
  managedByFluxHelmRelease?: string
  // k3s/RKE2 ownership, kept when the controller (its HelmChart) is withheld.
  managedByK3s?: boolean
  // The controller that installs this release from its own definition (Flux,
  // k3s, …); a Helm change made here can be overwritten by it. Older Radar sends only
  // managedByFluxHelmRelease.
  controller?: HelmReleaseController
}

export interface HelmHook {
  name: string
  namespace?: string
  kind: string
  path?: string
  manifestChanged?: boolean
  events: string[]
  weight: number
  status?: string
  startedAt?: string
  completedAt?: string
  deletePolicies?: string[]
  outputLogPolicies?: string[]
}

export interface HookDiagnostic {
  name: string
  namespace?: string
  kind: string
  events?: string[]
  phase: string
  message: string
  evidence?: HookEvidence
  evidenceUnavailable?: boolean
  evidenceUnavailableReason?: string
}

export interface HookEvidence {
  summary?: string
  jobs?: HookJobEvidence[]
  pods?: HookPodEvidence[]
  events?: HookEventEvidence[]
  logs?: HookLogEvidence[]
  errors?: string[]
}

export interface HookJobEvidence {
  name: string
  namespace?: string
  status?: string
  active?: number
  succeeded?: number
  failed?: number
  conditions?: string[]
}

export interface HookPodEvidence {
  name: string
  namespace?: string
  phase?: string
  ready?: string
  restartCount?: number
  reason?: string
  message?: string
}

export interface HookEventEvidence {
  involvedKind: string
  involvedName: string
  type?: string
  reason?: string
  message?: string
  count?: number
  lastSeen?: string
}

export interface HookLogEvidence {
  pod: string
  container: string
  previous?: boolean
  lines?: string[]
  totalLines?: number
  matchedLines?: number
  fallback?: boolean
  error?: string
}

export interface ChartDependency {
  name: string
  version: string
  repository?: string
  condition?: string
  enabled: boolean
}

export interface HelmOwnedResource {
  kind: string
  apiVersion?: string // e.g. "apps/v1", "cluster.x-k8s.io/v1beta1"
  name: string
  namespace: string
  status?: string   // Running, Pending, Failed, Active, etc.
  ready?: string    // e.g., "3/3" for deployments
  message?: string  // Status message or reason
  summary?: string  // Brief status like "0/3 OOMKilled"
  issue?: string    // Primary issue if unhealthy (e.g., "OOMKilled")
  /** Why the caller isn't shown this object's live status (a read code such as user_forbidden); release health doesn't count it. */
  statusUnread?: string
}

export interface HelmValues {
  userSupplied: Record<string, unknown>
  computed?: Record<string, unknown>
}

export interface ValuesDiff {
  revision1: number
  revision2: number
  allValues: boolean
  diff: string
}

export interface ManifestDiff {
  revision1: number
  revision2: number
  diff: string
}

export interface NotesDiff {
  revision1: number
  revision2: number
  diff: string
}

export interface HooksDiff {
  revision1: number
  revision2: number
  added: HelmHook[]
  removed: HelmHook[]
  modified: HelmHook[]
  unchanged: HelmHook[]
}

export interface HelmResourceRef {
  kind: string
  apiVersion?: string
  name: string
  namespace: string
}

export interface HelmResourceFieldChange {
  path: string
  oldValue: unknown
  newValue: unknown
}

export interface HelmResourceChange extends HelmResourceRef {
  summary?: string
  fieldCount: number
  fields: HelmResourceFieldChange[]
}

export interface ResourceDiff {
  revision1: number
  revision2: number
  added: HelmResourceRef[]
  removed: HelmResourceRef[]
  modified: HelmResourceChange[]
  unchanged: HelmResourceRef[]
  parseErrorCount?: number
}

// A release as its deployed objects describe it, built without Helm's release
// Secrets. It has no status, revision or update time because only those Secrets
// record them. An absent chart, chartVersion or appVersion is unknown.
export interface ObservedHelmRelease {
  name: string
  namespace: string
  // Set when a readable Flux HelmRelease records another storage namespace.
  // Absent doesn't say where it's stored.
  storageNamespace?: string
  chart?: string
  chartVersion?: string
  appVersion?: string
  // Other helm.sh/chart labels on its objects. With no chart, these are the
  // candidates Radar wouldn't choose between.
  otherCharts?: string[]
  // The distinct versions, sorted, found when the chart's objects disagree, as
  // after an interrupted upgrade; chartVersion or appVersion is then absent.
  // From object labels only: when a readable Flux HelmRelease names the chart
  // in its history, its versions replace them. Absent doesn't prove the
  // objects agree.
  chartVersions?: string[]
  appVersions?: string[]
  // Objects the caller can read, which can be fewer than the release has.
  resourceCount: number
  // 'unknown' when the object read had gaps, even beside a summary of what was read.
  resourceHealth?: 'healthy' | 'degraded' | 'unhealthy' | 'neutral' | 'unknown'
  healthIssue?: string
  healthSummary?: string
  // Absent doesn't mean Flux isn't managing it: its HelmRelease may be unreadable.
  managedByFluxHelmRelease?: string
  // From objects the caller can read; absent doesn't mean none.
  controller?: HelmReleaseController
}

// One entry of a Flux HelmRelease's status.history.
export interface FluxHelmRevision {
  revision: number
  status?: string
  chartName?: string
  chartVersion?: string
  appVersion?: string
  // Flux's checksum of the stored Helm release, not an image digest.
  digest?: string
  lastDeployed?: string
}

export interface ObservedHelmReleaseDetail extends ObservedHelmRelease {
  resources?: HelmOwnedResource[]
  // Newest first. Absent means no Flux record was read, not that there are no revisions.
  fluxHistory?: FluxHelmRevision[]
  objectCoverage: SearchCoverage
}

// The Helm list as far as the caller's access reaches. storageDenied is absent
// when nothing was denied; objectCoverage is present when objects were read.
export interface HelmInventory {
  releases: HelmRelease[]
  observed: ObservedHelmRelease[]
  storageDenied?: ReadGapSet<string>
  // True when Helm's storage went unread because Radar's Secret collection is
  // turned off, not because the caller was refused; storageDenied is then
  // every namespace. Older Radars never send it.
  storageNotCollected?: boolean
  objectCoverage?: SearchCoverage
}

// Selected Helm release (for drawer state)
export interface SelectedHelmRelease {
  namespace: string
  name: string
  storageNamespace?: string
  // Opened from a row built without Helm's release Secrets, so the full release
  // read would only be refused. A shared link has no such hint.
  observed?: boolean
  // That row's list said Radar doesn't collect Helm's storage (Secret
  // collection is off), not that the caller was refused.
  storageNotCollected?: boolean
}

// Upgrade availability info
export interface UpgradeInfo {
  currentVersion: string
  latestVersion?: string
  updateAvailable: boolean
  repositoryName?: string
  // 'repository' for classic HTTP-repo matches, 'oci' when discovered via a
  // registered OCI chart source. Absent when the source couldn't be determined.
  sourceType?: 'repository' | 'oci'
  // oci:// chart reference an OCI-sourced upgrade lives at (display only).
  chartRef?: string
  error?: string
  // Machine-readable source-resolution failure, used to make the Helm drawer
  // explain whether tracking an OCI source can help.
  sourceIssue?: 'source_confirmation_required' | 'source_change_required' | 'release_changing' | 'untracked' | 'repo_index_error' | 'ambiguous_repository' | 'ambiguous_source' | 'source_unavailable'
  // True only when the error is a genuinely untracked source (registering a
  // chart source could fix it). Kept for compatibility; prefer sourceIssue.
  untracked?: boolean
}

export type ChartSourceCandidate =
  | { type: 'repository'; reference: string; url: string }
  | { type: 'oci'; reference: string; url?: never }

export interface SourceUpgradeSelection {
 source: ChartSourceCandidate
 expectedRevision: number
 expectedSource: ChartSourceCandidate | null
 previewDigest?: string
}

export interface ChartSourceSuggestion {
 source: ChartSourceCandidate
 current: boolean
 hasInstalledVersion: boolean
 state: 'available' | 'index_unavailable' | 'unchecked'
}

export interface ChartSourceStatus {
 changing?: boolean
 revision?: number
 confirmed?: boolean
 sourceChangeRequired?: boolean
 suggestions?: ChartSourceSuggestion[]
  recorded?: ChartSourceCandidate
  configured: boolean
  available: boolean
  candidates?: ChartSourceCandidate[]
}

// Batch upgrade info keyed by "storageNamespace/name".
export interface BatchUpgradeInfo {
  releases: Record<string, UpgradeInfo>
}

// Request body for applying new values to a release
export interface ApplyValuesRequest {
  values: Record<string, unknown>
  version?: string
  repository?: string
}

// Response for previewing values changes
export interface ValuesPreviewResponse {
	baselineSource?: ChartSourceCandidate
 previewDigest?: string
 baselineRevision?: number
  currentValues: Record<string, unknown>
  newValues: Record<string, unknown>
  manifestDiff: string
}

// ============================================================================
// Chart Browser Types
// ============================================================================

// Configured Helm repository
export interface HelmRepository {
  name: string
  url: string
  lastUpdated?: string // ISO date string
}

// Basic chart information
export interface ChartInfo {
  name: string
  version: string
  appVersion?: string
  description?: string
  icon?: string
  repository: string
  home?: string
  deprecated?: boolean
}

// Detailed chart information
export interface ChartDetail extends ChartInfo {
  readme?: string
  values?: Record<string, unknown>
  valuesSchema?: string
  maintainers?: ChartMaintainer[]
  sources?: string[]
  keywords?: string[]
}

// Chart maintainer
export interface ChartMaintainer {
  name: string
  email?: string
  url?: string
}

// Chart search result
export interface ChartSearchResult {
  charts: ChartInfo[]
  total: number
}

// Request body for installing a new chart
export interface InstallChartRequest {
  releaseName: string
  namespace: string
  chartName: string
  version: string
  repository: string
  values?: Record<string, unknown>
  createNamespace?: boolean
}

// ============================================================================
// ArtifactHub Types
// ============================================================================

// ArtifactHub chart with rich metadata
export interface ArtifactHubChart {
  official?: boolean
  packageId: string
  name: string
  version: string
  appVersion?: string
  description?: string
  logoUrl?: string
  homeUrl?: string
  deprecated?: boolean
  repository: ArtifactHubRepository
  stars: number
  license?: string
  createdAt?: number // Unix timestamp
  updatedAt?: number // Unix timestamp
  signed?: boolean
  security?: ArtifactHubSecurity
  productionOrgsCount?: number
  hasValuesSchema?: boolean
  keywords?: string[]
}

// ArtifactHub repository info
export interface ArtifactHubRepository {
  organizationDisplayName?: string
  userAlias?: string
  displayName?: string
  name: string
  url: string
  official?: boolean
  verifiedPublisher?: boolean
  organizationName?: string
}

// ArtifactHub security report summary
export interface ArtifactHubSecurity {
  critical?: number
  high?: number
  medium?: number
  low?: number
  unknown?: number
}

// ArtifactHub search result
export interface ArtifactHubSearchResult {
  charts: ArtifactHubChart[]
  total: number
}

// ArtifactHub chart detail (extended)
export interface ArtifactHubChartDetail extends ArtifactHubChart {
  readme?: string
  values?: string // Default values as YAML string
  valuesSchema?: string
  maintainers?: ArtifactHubMaintainer[]
  links?: ArtifactHubLink[]
  availableVersions?: ArtifactHubVersionSummary[]
  install?: string // Install instructions
}

// ArtifactHub maintainer
export interface ArtifactHubMaintainer {
  name: string
  email?: string
}

// ArtifactHub link
export interface ArtifactHubLink {
  name: string
  url: string
}

// ArtifactHub version summary
export interface ArtifactHubVersionSummary {
  version: string
  ts?: number // Unix timestamp
}

// Chart source type for UI toggling
export type ChartSource = 'local' | 'artifacthub'

// ============================================================================
// Metrics Types
// ============================================================================

// Top metrics types (bulk, for resource table view)
export interface ContainerResourceMetrics {
  name: string
  cpu: number           // nanocores (usage)
  cpuRequest: number    // nanocores
  cpuLimit: number      // nanocores
  memory: number        // bytes (usage)
  memoryRequest: number // bytes
  memoryLimit: number   // bytes
}

export interface TopPodMetrics {
  namespace: string
  name: string
  cpu: number           // nanocores (usage)
  memory: number        // bytes (usage)
  cpuRequest: number    // nanocores (sum across running containers)
  cpuLimit: number      // nanocores (sum across running containers)
  memoryRequest: number // bytes (sum across running containers)
  memoryLimit: number   // bytes (sum across running containers)
  // Per-container breakdown; present only for pods with more than one running
  // container (regular + native sidecars). Absent for single-container pods.
  containers?: ContainerResourceMetrics[]
}

export interface TopNodeMetrics {
  name: string
  cpu: number              // nanocores (usage)
  memory: number           // bytes (usage)
  observedAt?: string      // exact metrics sample time; absent when no sample exists
  podCount?: number        // non-terminal pods on this node; absent when they were not added up
  cpuRequest?: number      // nanocores those pods request; absent as podCount, and always when the answer carries no coverage
  memoryRequest?: number   // bytes, likewise
  cpuLimit?: number        // nanocores those pods are limited to; present exactly when cpuRequest is
  memoryLimit?: number     // bytes, likewise
  cpuUnlimitedPods?: number    // pods with no CPU limit, counted like podCount
  memoryUnlimitedPods?: number // pods with no memory limit, likewise
  cpuAllocatable: number   // nanocores
  memoryAllocatable: number // bytes
}

/** How complete the per-node Pod sums on a set of TopNodeMetrics are. */
export interface NodePodSumCoverage {
  certainty: 'exact' | 'lower_bound' | 'unknown'
  podCoverage: ResourceReadCoverage
}

export interface MetricsDataPoint {
  timestamp: string
  cpu: number      // CPU in nanocores
  memory: number   // Memory in bytes
}

// ============================================================================
// Traffic Types
// ============================================================================

// Traffic endpoint (source or destination in a flow)
export interface TrafficEndpoint {
  name: string
  namespace: string
  kind: string // Pod, Workload, Service, External, Host, Unknown
  ip?: string
  labels?: Record<string, string>
  workload?: string
  /** Deployment, StatefulSet, CronJob, … when resolved from the pod's owners. */
  workloadKind?: string
  port?: number
  /** Set when the plugin classifies an outside address. Absent when it did not. */
  network?: 'public' | 'private'
}

// Traffic flow between two endpoints
/** Set when a port was not observed but taken from the destination's Services:
 *  `service` for their one port, `serviceMultiple` (port 0) for several. */
export type TrafficPortSource = 'service' | 'serviceMultiple'

export interface TrafficFlow {
  source: TrafficEndpoint
  destination: TrafficEndpoint
  protocol: string // tcp, udp, http, grpc
  port: number
  portSource?: TrafficPortSource
  l7Protocol?: string // HTTP, gRPC, DNS
  httpMethod?: string
  httpPath?: string
  httpStatus?: number
  latencyNs?: number
  l7Type?: string // REQUEST, RESPONSE, SAMPLE
  httpProtocol?: string // HTTP/1.1, HTTP/2
  httpHeaders?: string[] // allowlisted headers as "key: value"
  dnsQuery?: string
  dnsIPs?: string[]
  dnsTTL?: number
  dnsRCode?: number
  dnsQTypes?: string[]
  trafficDirection?: string // ingress, egress
  dropReasonDesc?: string
  sourceService?: string
  destService?: string
  bytesSent: number
  bytesRecv: number
  connections: number
  /** The conversation's initiator could not be established, so source and
   *  destination are ordered arbitrarily rather than describing a caller. */
  directionUnknown?: boolean
  /** Node-to-node UDP, likely CNI overlay carrying pod traffic already on the
   *  map. A guess unless the source reports the overlay port. */
  likelyOverlay?: boolean
  /** 5xx responses per second. How a rate-based source reports failures: it
   *  measures a rate rather than observing individual responses, so it has a
   *  status code for no single flow. */
  errorRate?: number
  verdict: string // forwarded, dropped, error; empty when the source reports none
  /** The network plugin's own account of which policies decided this flow
   *  (Hubble and Calico report it). Absent when the plugin said nothing. */
  policyVerdict?: {
    allowedBy?: TrafficPolicyRef[]
    deniedBy?: TrafficPolicyRef[]
    /** Denying references removed before delivery because the viewer may not
     *  read policies of that kind there; the plugin still named a policy. */
    withheld?: number
  }
  lastSeen: string // ISO date string
}

/** A policy a network plugin names as having decided a flow. */
export interface TrafficPolicyRef {
  /** API group; absent for Kubernetes NetworkPolicy and Cilium kinds.
   *  `projectcalico.org` for Calico's own policies. */
  group?: string
  kind: string
  namespace?: string
  name: string
  /** Calico: the deny came from the end of the policy's tier, where no rule
   *  matched, rather than from one of its rules. */
  tierDefault?: boolean
}

// HTTP path statistics for aggregated flows
export interface HTTPPathStat {
  method: string
  path: string
  count: number
  avgMs?: number
  errorPct?: number // 4xx+5xx percentage
}

// DNS query statistics for aggregated flows
export interface DNSQueryStat {
  query: string
  count: number
  nxCount?: number // NXDOMAIN responses
  avgTTL?: number
}

// Aggregated flow by service pair
export interface AggregatedFlow {
  source: TrafficEndpoint
  destination: TrafficEndpoint
  protocol: string
  port: number
  portSource?: TrafficPortSource
  flowCount: number
  bytesByProtocol?: Record<string, { bytesSent: number; bytesRecv: number }>
  /** Cross-protocol sums kept for compatibility; display the breakdown when present. */
  bytesSent: number
  bytesRecv: number
  connections: number
  lastSeen: string
  /** The conversation's initiator could not be established, so the endpoints are
   *  ordered arbitrarily and the edge is drawn without an arrowhead. */
  directionUnknown?: boolean
  /** Node-to-node UDP, likely CNI overlay carrying pod traffic already on the
   *  map. A guess unless the source reports the overlay port. */
  likelyOverlay?: boolean
  l7Protocol?: string // HTTP, gRPC, DNS
  requestCount?: number
  errorCount?: number
  /** Per-second rates from a metric-based source, unrounded. requestCount and
   *  errorCount carry the same figures rounded with a floor of one, so their
   *  ratio is meaningless at low rates. */
  requestRate?: number
  errorRate?: number
  avgLatencyMs?: number
  /** How many measured responses the latency figures come from (sources that
   *  report individual responses). Weights averages when edges are combined. */
  latencySamples?: number
  latencyP50Ms?: number
  latencyP95Ms?: number
  latencyP99Ms?: number
  httpStatusCounts?: Record<string, number> // "2xx": 150, "5xx": 3
  topHTTPPaths?: HTTPPathStat[]
  topDNSQueries?: DNSQueryStat[]
  verdictCounts?: Record<string, number> // "forwarded": 500, "dropped": 3
  dropReasons?: Record<string, number>
}

// Cluster info for traffic detection
export interface TrafficClusterInfo {
  platform: string // nkp, rke2, gke, eks, aks, nutanix, minikube, kind, docker-desktop, openshift, rancher, generic
  cni: string // cilium, canal, calico, flannel, vpc-cni, azure-cni, gke-native, unknown
  dataplaneV2: boolean
  clusterName?: string
  k8sVersion?: string
}

// Traffic source status
export interface TrafficSourceStatus {
  name: string
  status: 'available' | 'not_found' | 'error'
  version?: string
  native: boolean
  message?: string
  docsUrl?: string
}

// Helm chart info for one-click install
export interface TrafficHelmChartInfo {
  repo: string
  repoUrl: string
  chartName: string
  version?: string
  defaultValues?: Record<string, unknown>
}

// Recommendation for installing a traffic source
export interface TrafficRecommendation {
  name: string
  reason: string
  installCommand?: string // For non-Helm installs (e.g., gcloud commands)
  docsUrl?: string
  // Helm chart info (for one-click install via Helm view)
  helmChart?: TrafficHelmChartInfo
  // Alternative option (for cases with two good choices)
  alternativeName?: string
  alternativeReason?: string
  alternativeDocsUrl?: string
}

// Response from GET /api/traffic/sources
export interface TrafficSourcesResponse {
  cluster: TrafficClusterInfo
  active: string
  detected: TrafficSourceStatus[]
  notDetected: string[]
  recommended?: TrafficRecommendation
}

// Response from GET /api/traffic/flows
export interface TrafficFlowsResponse {
  source: string
  timestamp: string
  flows: TrafficFlow[]
  aggregated: AggregatedFlow[]
  /** L7 responses run caller → callee on the server's port, like their request.
   *  Absent from a Radar that sent them server → client. */
  l7ResponsesCallerOriented?: boolean
  /** When the flows start being complete: some node returned its full
   *  nodeFlowLimit, so older traffic in the window did not fit. */
  coveredSince?: string
  nodeFlowLimit?: number
  /** Set when the source kept only its newest flowLimit flows in total; the
   *  window is then complete only from coveredSince. */
  flowLimit?: number
  /** How many records the aggregation covers. `flows` holds only the newest of
   *  them; a Radar that predates the cap omits this and sends every record. */
  flowsTotal?: number
  warning?: string  // Non-fatal warning (e.g., query errors)
  /** 'transient' (or absent) means the condition may clear on its own and a
   *  retry is worthwhile. 'partial' means the flows are correct but some of
   *  their values are missing or wrong, so show the warning next to them and do
   *  not refetch. 'incomplete' means the fetch worked but could not see
   *  everything — events lost, nodes unreachable — so flows may be missing; show
   *  it, with or without flows, and do not retry at once. 'cluster' is about
   *  which cluster the traffic belongs to in a metrics store shared by several:
   *  why none of it could be tied to this cluster, or, beside flows, that they
   *  may include other clusters'. It holds until the configuration changes, so
   *  do not retry. */
  warningKind?: TrafficWarningKind
  /** Set when the warning includes a reason tied to keeping the map to this
   *  cluster in a shared metrics store, so the view links to how that works. */
  warningClusterScope?: boolean
  /** Links to the docs that explain how to fix what the warning describes. */
  warningDocsUrl?: string
}

export type TrafficWarningKind = 'transient' | 'partial' | 'incomplete' | 'cluster' | 'setup'

// Response from GET /api/traffic/flows/records — the newest records behind
// one graph selection.
export interface TrafficRecordsResponse {
  source: string
  timestamp: string
  /** Newest first, at most the server's records limit. */
  flows: TrafficFlow[]
  /** How many records matched; more than flows.length when capped. */
  matched: number
  l7ResponsesCallerOriented?: boolean
  coveredSince?: string
  nodeFlowLimit?: number
  flowLimit?: number
  warning?: string
  warningKind?: TrafficWarningKind
}

// Wizard state for traffic setup
export type TrafficWizardState = 'detecting' | 'not_found' | 'wizard' | 'checking' | 'ready'

// Traffic view filter options
export interface TrafficFilters {
  hideSystem: boolean
  hideExternal: boolean
  minConnections: number
  focusedNamespaces: Set<string>
  showNamespaceGroups: boolean
  aggregateExternal: boolean
  timeRange: string
}

// Main view type now includes 'traffic', 'cost', 'capacity', 'checks', 'gitops'.
// Library consumers (Radar Hub) get all GitOps surfaces — the package
// IS the public surface, so adding new top-level views must extend
// this type rather than rely on app-local extensions.
export type ExtendedMainView = MainView | 'traffic' | 'cost' | 'capacity' | 'checks' | 'gitops' | 'issues' | 'applications'

// ============================================================================
// Image Filesystem Types
// ============================================================================

// File or directory node in image filesystem
export interface FileNode {
  name: string
  path: string
  type: 'file' | 'dir' | 'symlink'
  size?: number
  permissions?: string
  mode?: number
  modTime?: string
  linkTarget?: string
  children?: FileNode[]
}

// Image layer information
export interface LayerInfo {
  digest: string
  size: number
  mediaType: string
}

// Complete image filesystem response
export interface ImageFilesystem {
  image: string
  digest?: string
  platform?: string
  root: FileNode
  totalFiles: number
  totalSize: number
  layers?: LayerInfo[]
  error?: string
}

// Lightweight image metadata (for pre-download check)
export interface ImageMetadata {
  image: string
  digest: string
  platform: string
  totalSize: number    // Total compressed size of all layers
  layerCount: number
  cached: boolean      // Whether filesystem is already cached
  filesystem?: ImageFilesystem  // Included if cached
  authMethod: string   // "anonymous", "google", "credentials", etc.
}

// ============================================================================
// Workload Logs Types
// ============================================================================

// Pod info returned from workload pods endpoint
export interface WorkloadPodContainerInfo {
  name: string
  init?: boolean
  /** An init container with restartPolicy Always. Absent from older Radars. */
  sidecar?: boolean
  ready: boolean
  restartCount: number
  /** Current run's state. Absent from older Radars. */
  state?: 'waiting' | 'running' | 'terminated'
  /** Waiting or terminated reason, e.g. PodInitializing, CrashLoopBackOff, Completed. */
  reason?: string
  /** Past its startup probe; a started native sidecar no longer holds up initialization. */
  started?: boolean
}

export interface WorkloadPodInfo {
  name: string
  containers: string[]
  ready: boolean
  phase?: string
  nodeName?: string
  healthLevel?: HealthStatus
  reason?: string
  message?: string
  restartCount?: number
  lastTerminationReason?: string
  createdAt?: string
  containerStatuses?: WorkloadPodContainerInfo[]
  stepID?: string
  stepName?: string
  stepPhase?: string
  revisionIdentity?: string
  updatedRevision?: boolean
  /** Being deleted; absent from older Radars. */
  terminating?: boolean
  /** No node could take it past the startup grace; absent from older Radars. */
  cannotSchedule?: boolean
}

// SSE event types for workload log streaming
export type WorkloadLogEventType =
  | 'connected'
  | 'log'
  | 'pod_added'
  | 'pod_removed'
  | 'pod_updated'
  | 'end'
  | 'error'

// Workload revision (for rollback)
export interface WorkloadRevision {
  number: number
  createdAt: string
  image: string
  isCurrent: boolean
  replicas: number
  template?: string // Pod template spec as YAML (for revision diff)
  // Rollouts only: isStable identifies the abort target, regardless of traffic weight.
  isStable?: boolean
  podHash?: string
  // This revision's own ready pods. Absent when the kind has no per-revision count.
  readyReplicas?: number
  // For blue-green Rollouts, whether the active Service selects this revision.
  // For native workloads, whether this revision has ready pods. Absent means unknown:
  // a StatefulSet or DaemonSet mid-update has no per-revision split. A canary
  // Rollout leaves it unset because traffic weights are unknown.
  serving?: boolean
  // The kubernetes.io/change-cause note, when the rollout set one.
  changeCause?: string
  // Deployments only: whether the spec asks for this revision's pod template.
  // isCurrent is just the highest number, which isn't it while a change waits.
  matchesDesired?: boolean
}

// Workload log stream event data
export interface WorkloadLogStreamEvent {
  event: WorkloadLogEventType
  // connected event
  workload?: string
  namespace?: string
  kind?: string
  pods?: WorkloadPodInfo[]
  // log event
  pod?: string
  container?: string
  timestamp?: string
  content?: string
  // pod_added/pod_removed events
  reason?: string
  // error event
  message?: string
}

// GET /api/logging/pods/{namespace}/{name}: which routes forward a pod's logs,
// per installed shipper. The wire is provider-neutral; a provider's own words
// (Flow, ClusterOutput) appear only as kind. readErrors non-empty means
// "can't tell", never "not shipped".
export interface LogDestination { kind: string; namespace?: string; name: string; type?: string; found: boolean; active?: boolean; /** Several shipper instances may process the route and resolve this name differently. */ unresolved?: boolean }
export interface LogReadError { group: string; resource: string }
export interface LogRoute {
  provider: string
  kind: string
  group: string
  namespace: string
  name: string
  selected: boolean
  uncertain: boolean
  ignored: boolean
  /** Why the operator can't render the route; empty when valid. */
  invalid?: string
  /** The route's shipper has an invalid route and doesn't skip invalid ones, so it renders none of its configuration: what still runs is unknown. */
  renderBlocked?: boolean
  /** An invalid route would block this one the same way, and Radar couldn't check every route its shipper may take. */
  renderUnverified?: boolean
  /** Receives the containers no other route of its shipper selects (a Logging's defaultFlow). */
  fallback?: boolean
  excluded: boolean
  /** For a selecting route: whether its logs reach a destination; undefined = unknown. */
  delivers?: boolean
  unmet: string[]
  hasFilters: boolean
  active?: boolean
  destinations: LogDestination[]
}
export interface LogShipping {
  /** Installed shippers Radar understands; empty hides the section. */
  providers: string[]
  routes: LogRoute[]
  shipped: boolean
  uncertain: boolean
  readErrors: LogReadError[]
  /** The pod's annotation asking the collector to drop its logs; while set, never "shipped". */
  excludeAnnotation?: string
}

// GET /api/logging/pipeline: per installed shipper, collectors → aggregators →
// routes (with the running pods each selects) → destinations, and the running
// pods nothing routes. Counts with lowerBound may be higher.
export interface LogPodCount { count: number; lowerBound: boolean }
export interface LogWorkload { kind: string; namespace: string; name: string; ready: number; desired: number }
export interface LogInstance {
  name: string
  controlNamespace: string
  /** Where the collectors run (fluentBitAgentNamespace); older Radar omits it. */
  collectorNamespace?: string
  collectors: LogWorkload[]
  aggregators: LogWorkload[]
  /** The kind wasn't read in this Logging's control namespace: an empty list is unknown, not none. */
  collectorsUnread: boolean
  aggregatorsUnread: boolean
  /** The Logging has an invalid route and doesn't skip invalid ones, so the operator renders none of its configuration; its routes' counts are lower bounds. */
  renderBlocked?: boolean
}
export interface LogPipelineRoute {
  provider: string
  kind: string
  group: string
  namespace: string
  name: string
  /** Every Logging that may process the route; empty when none does. */
  instances: string[]
  ignored: boolean
  /** Why the operator can't render the route; empty when valid. */
  invalid?: string
  /** Receives the containers no other route of its instance selects (a Logging's defaultFlow). */
  fallback?: boolean
  hasFilters: boolean
  active?: boolean
  destinations: LogDestination[]
  selectedPods: LogPodCount
}
export interface LogPipelineDestination { kind: string; namespace: string; name: string; type?: string; address?: string; active?: boolean; problems: string[] }
export interface LogPipelineProvider { provider: string; instances: LogInstance[]; routes: LogPipelineRoute[]; destinations: LogPipelineDestination[] }
export interface LogPipeline {
  providers: LogPipelineProvider[]
  unrouted: LogPodCount & { pods: { namespace: string; name: string }[]; truncated: boolean }
  /** gaps: kinds unread or not listable; namespaces: what pod counts cover, null = all. */
  coverage: { gaps: LogReadError[]; namespaces: string[] | null }
}

interface NodeAllocatedResourcesBase {
  node: string
  nodeUid: string
  podCoverage: ResourceReadCoverage
  generatedAt: string
}

/** Per-node scheduled resource requests summed from visible non-terminal Pods. */
export type NodeAllocatedResources =
  | (NodeAllocatedResourcesBase & {
      certainty: 'exact' | 'lower_bound'
      requests: Record<string, string>
      requestingPods?: Record<string, number>
      /** Summed Pod limits (cpu, memory); absent from an older Radar. */
      limits?: Record<string, string>
      /** Pods with no limit for cpu or memory; at least this many under lower_bound. */
      unlimitedPods?: Record<string, number>
    })
  | (NodeAllocatedResourcesBase & {
      certainty: 'unknown'
      requests?: never
      requestingPods?: never
      limits?: never
      unlimitedPods?: never
    })
