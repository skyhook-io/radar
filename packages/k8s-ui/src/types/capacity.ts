import type { Issue } from "../components/issues/types";
import type { Certainty } from "../components/facts/certainty";
import type { NodeLifecycleObservation } from "../utils/node-lifecycle";
import type { ReadGapSet } from "./read-coverage";
import type { ResourceReadCoverage, ResourceReadErrorBody } from "./resource-coverage";
import type { KueueAdmissionState } from "./scheduling";

export const CAPACITY_SCHEMA_VERSION = "v1alpha1" as const;

export interface CapacitySubjectRef {
  group?: string;
  kind: string;
  namespace?: string;
  name: string;
}

export interface CapacityResourceIdentity {
  ref: CapacitySubjectRef;
  apiVersion?: string;
  uid?: string;
}

export type CapacityCertainty = Certainty;
export type CapacityGranularity =
  "aggregate" | "aggregate_not_binpacked" | "per_node";
export type CapacityResourceVector = Record<string, string>;

export interface CapacityQuantityObservation {
  resources: CapacityResourceVector;
  certainty: CapacityCertainty;
  sources: string[];
  asOf: string;
  granularity: CapacityGranularity;
}

export interface CapacityResourceUtilization {
  resource: string;
  usage: string;
  allocatable: string;
  percent: number;
}

export interface CapacityUsageObservation {
  quantity: CapacityQuantityObservation;
  coveredNodes: number;
  totalNodes: number;
  coveredAllocatable: CapacityQuantityObservation;
  utilization: CapacityResourceUtilization[];
}

export type CapacityConfidence = "high" | "medium" | "low";
export type CapacityConditionStatus = "True" | "False" | "Unknown";

export interface CapacityCondition {
  type: string;
  status: CapacityConditionStatus;
  reason?: string;
  message?: string;
  observedGeneration?: number;
  lastTransitionTime?: string;
}

export interface CapacityBoundedResultMeta {
  total: number;
  returned: number;
  truncated: boolean;
}

export interface CapacityPageInfo {
  hasMore: boolean;
  nextCursor?: string;
}

export type CapacityIntegrationState =
  "available" | "not_detected" | "denied" | "syncing";

export interface CapacityClusterContext {
  contextName: string;
  clusterName?: string;
}

export type CapacityProviderType = "karpenter";
export type CapacityControllerMode = "self_managed" | "eks_auto" | "unknown";

export interface CapacityProviderFeatures {
  staticCapacity?: boolean;
  metrics?: boolean;
}

export interface CapacityAPIKind {
  group: string;
  kind: string;
  resource: string;
  versions: string[];
}

export interface CapacityProvider {
  type: CapacityProviderType;
  controllerMode: CapacityControllerMode;
  apiVersionsByKind: Record<string, string[]>;
  nodeClassKinds: CapacityAPIKind[];
  features: CapacityProviderFeatures;
}

export type CapacityCoverageSource =
  | "nodePools"
  | "nodeClaims"
  | "nodeClasses"
  | "nodes"
  | "pods"
  | "workloads"
  | "karpenterObjectEvents"
  | "nodeMetrics"
  | "timeline"
  | "autoscalerStatus";

export type CapacityCoverageStatus =
  "available" | "partial" | "denied" | "syncing" | "unavailable" | "error";
export type CapacityCoverageScope =
  "cluster" | "all_authorized_namespaces" | "explicit_namespaces";

export interface CapacitySourceCoverage {
  status: CapacityCoverageStatus;
  reasonCode?: string;
  reason?: string;
  scope: CapacityCoverageScope;
  namespaces?: string[];
  observedAt?: string;
  observationStart?: string;
  itemCount?: number;
  impactFields: string[];
}

export type CapacityCoverageBySource = Partial<
  Record<CapacityCoverageSource, CapacitySourceCoverage>
>;

export interface CapacityResponseMeta {
  schemaVersion: typeof CAPACITY_SCHEMA_VERSION;
  generatedAt: string;
  clusterContext: CapacityClusterContext;
  provider: CapacityProvider;
  coverage: CapacityCoverageBySource;
}

export type CapacityPoolMode = "dynamic" | "static" | "unknown";

export interface CapacityNodeClassReference {
  group: string;
  kind: string;
  name: string;
  apiVersion?: string;
}

export interface CapacityNodeClassObservation {
  reference: CapacityNodeClassReference;
  resource?: CapacityResourceIdentity;
  ready?: boolean;
  conditions: CapacityCondition[];
}

export interface CapacityRequirement {
  key: string;
  operator: string;
  values: string[];
  minValues?: number;
}

export interface CapacityTaint {
  key: string;
  value?: string;
  effect: string;
}

export interface CapacityToleration {
  key?: string;
  operator?: string;
  value?: string;
  effect?: string;
  tolerationSeconds?: number;
}

export interface CapacityPoolConfiguration {
  weight?: number;
  replicas?: number;
  labels: Record<string, string>;
  requirements: CapacityRequirement[];
  taints: CapacityTaint[];
  startupTaints: CapacityTaint[];
  expireAfter?: string;
  terminationGracePeriod?: string;
}

export interface CapacityLimitPressure {
  resource: string;
  provisioned: string;
  limit: string;
  percent?: number;
  overLimit: boolean;
}

export interface CapacityLedger {
  configuredLimit?: CapacityQuantityObservation;
  provisioned?: CapacityQuantityObservation;
  allocatable?: CapacityQuantityObservation;
  scheduledRequests?: CapacityQuantityObservation;
  inFlightCapacity?: CapacityQuantityObservation;
  actualUsage?: CapacityUsageObservation;
  aggregateUnallocatedRequests?: CapacityQuantityObservation;
  limitHeadroom?: CapacityQuantityObservation;
  limitPressure: CapacityLimitPressure[];
}

export interface CapacityDisruptionBudget {
  nodes: string;
  reasons: string[];
  schedule?: string;
  duration?: string;
}

export interface CapacityDisruptionPolicy {
  consolidationPolicy?: string;
  consolidateAfter?: string;
  budgets: CapacityDisruptionBudget[];
}

export interface CapacityClaimLifecycleSummary {
  total: number;
  pending: number;
  launched: number;
  registered: number;
  initialized: number;
  ready: number;
  failed: number;
  terminating: number;
}

export interface CapacityNodeLifecycleSummary {
  operational?: {
    total: number;
    ready: number;
    notReady: number;
    cordoned: number;
    removing: number;
    removingUnhealthy: number;
  };
  total: number;
  ready: number;
  notReady: number;
  cordoned: number;
  terminating: number;
}

export interface CapacityCompositionBucket {
  value: string;
  count: number;
  resources?: CapacityQuantityObservation;
}

export interface CapacityPoolComposition {
  capacityTypes: CapacityCompositionBucket[];
  capacityTypesMeta: CapacityBoundedResultMeta;
  instanceTypes: CapacityCompositionBucket[];
  instanceTypesMeta: CapacityBoundedResultMeta;
  zones: CapacityCompositionBucket[];
  zonesMeta: CapacityBoundedResultMeta;
  architectures: CapacityCompositionBucket[];
  architecturesMeta: CapacityBoundedResultMeta;
  images: CapacityCompositionBucket[];
  imagesMeta: CapacityBoundedResultMeta;
}

export interface CapacityWorkloadAttribution {
  owner: CapacitySubjectRef;
  podCount: number;
  requests?: CapacityQuantityObservation;
}

export interface CapacityWorkloadSummary {
  scheduledPodCount: number;
  workloadCount: number;
  topScheduled: CapacityWorkloadAttribution[];
  topScheduledMeta: CapacityBoundedResultMeta;
  pendingEligibleGroupCount: number;
}

export interface CapacityPostureFact {
  code: string;
  summary: string;
  detail?: string;
  sourcePaths: string[];
}

export interface CapacityPoolObservation {
  resource: CapacityResourceIdentity;
  generation: number;
  observedGeneration?: number;
  createdAt?: string;
  updatedAt?: string;
  mode: CapacityPoolMode;
  ready?: boolean;
  conditions: CapacityCondition[];
  nodeClass?: CapacityNodeClassObservation;
  configuration: CapacityPoolConfiguration;
  ledger: CapacityLedger;
  disruption: CapacityDisruptionPolicy;
  claims?: CapacityClaimLifecycleSummary;
  nodes?: CapacityNodeLifecycleSummary;
  composition?: CapacityPoolComposition;
  workloads?: CapacityWorkloadSummary;
  issues: Issue[];
  facts: CapacityPostureFact[];
  coverage: CapacityCoverageBySource;
}

export interface CapacityPoolSummary {
  resource: CapacityResourceIdentity;
  mode: CapacityPoolMode;
  ready?: boolean;
  nodeClass?: CapacityNodeClassReference;
  ledger: CapacityLedger;
  claims?: CapacityClaimLifecycleSummary;
  nodes?: CapacityNodeLifecycleSummary;
  issueCount: number;
  factCount: number;
}

export type CapacityMemberType = "node" | "claim" | "workload";
export type CapacityClaimStage =
  | "pending"
  | "launched"
  | "registered"
  | "initialized"
  | "ready"
  | "failed"
  | "terminating"
  | "unknown";

export interface CapacityNodeMember {
  lifecycle?: NodeLifecycleObservation;
  ready?: boolean;
  cordoned: boolean;
  conditions: CapacityCondition[];
  instanceType?: string;
  capacityType?: string;
  zone?: string;
  architecture?: string;
  image?: string;
  allocatable?: CapacityQuantityObservation;
  scheduledRequests?: CapacityQuantityObservation;
  actualUsage?: CapacityUsageObservation;
  podCount?: number;
}

export interface CapacityClaimMember {
  stage: CapacityClaimStage;
  conditions: CapacityCondition[];
  nodeName?: string;
  node?: CapacityResourceIdentity;
  capacity?: CapacityQuantityObservation;
}

export interface CapacityWorkloadMember {
  owner: CapacitySubjectRef;
  podCount: number;
  requests?: CapacityQuantityObservation;
  nodes: CapacityResourceIdentity[];
  nodesMeta: CapacityBoundedResultMeta;
}

export interface CapacityPoolMember {
  type: CapacityMemberType;
  resource: CapacityResourceIdentity;
  node?: CapacityNodeMember;
  claim?: CapacityClaimMember;
  workload?: CapacityWorkloadMember;
}

export interface CapacityActionReasonCount {
  reason: string;
  count: number;
}

export interface CapacityActionSummary {
  code: string;
  count: number;
  highestSeverity?: string;
  reasons?: CapacityActionReasonCount[];
  pools: CapacityResourceIdentity[];
  truncated: boolean;
}

export interface CapacityOverviewSummary {
  actions: CapacityActionSummary[];
  aggregateDemand?: CapacityQuantityObservation;
  scheduling?: CapacitySchedulingCapacity;
  claimStages?: CapacityClaimLifecycleSummary;
  /** Absent when NodePools were not observed — never render that as zero. */
  poolCount?: number;
  claimCount?: number;
  nodeCount?: number;
  pendingPodCount?: number;
  orphanedClaimCount?: number;
  unpooledNodeCount?: number;
  /** All observed nodes, every manager included; `scheduling` above stays Karpenter-scoped forever. */
  clusterScheduling?: CapacitySchedulingCapacity;
  /** Detected capacity managers; interpretation is coverage-gated. */
  managers: CapacityManagerSummary[];
  /** Nodes with no group-identity evidence — a presentation bucket, never "static". */
  unattributedNodeCount?: number;
}

export type CapacityManager =
  "karpenter" | "cluster_autoscaler" | "gke_autoscaler" | "aks_autoscaler";

export type CapacityManagerRollupStatus = "healthy" | "degraded" | "unknown";

export interface CapacityManagerSummary {
  manager: CapacityManager;
  groupCount: number;
  status: CapacityManagerRollupStatus;
  detail?: string;
}

export interface CapacityScalingFact {
  code: string;
  summary: string;
}

/** Published scale-down observations; candidates do not imply a removal ETA. */
export interface CapacityAutoscalerScaleDown {
  status?: string;
  candidates?: number;
  lastTransitionTime?: string;
  asOf?: string;
}

export interface CapacityAutoscalerBackoff {
  errorClass?: string;
  errorCode?: string;
  errorMessage?: string;
}

/**
 * One node group as the autoscaler itself reports it (zonal MIG / VMSS).
 * ID is the published name's basename and never changes when the child gains
 * or loses a parent group. `asOf` nil means the payload published null —
 * "not probed", never zero and never now.
 */
export interface CapacityAutoscalerChildObservation {
  id: string;
  name: string;
  minSize?: number;
  maxSize?: number;
  target?: number;
  health?: string;
  readyNodes?: number;
  totalNodes?: number;
  backoff?: CapacityAutoscalerBackoff;
  scaleDown?: CapacityAutoscalerScaleDown;
  asOf?: string;
}

/**
 * A logical node group a user recognizes (Karpenter NodePool, GKE node pool,
 * EKS managed node group, AKS agent pool). Identity comes from node labels or
 * CRD evidence, never from parsing provider group names.
 */
export type CapacityGroupPlatform =
  | "karpenter" | "gke" | "eks" | "aks"
  | "kops" | "doks" | "ack" | "lke" | "scaleway";

export interface CapacityGroupSummary {
  id: string;
  name: string;
  /** The identity domain the row exists BY (node label / CRD family) — always
   *  present and distinct from manager: a static EKS managed node group has a
   *  platform and no manager. Render unknown future values via a humanized
   *  fallback, never crash. */
  platform: CapacityGroupPlatform | (string & {});
  manager?: CapacityManager;
  managerValidated: boolean;
  nodeCount: number;
  readyNodeCount: number;
  allocatable?: CapacityQuantityObservation;
  scheduledRequests?: CapacityQuantityObservation;
  scaling: CapacityScalingFact[];
  children: CapacityAutoscalerChildObservation[];
  childrenMeta: CapacityBoundedResultMeta;
}

/**
 * Cluster-level scheduling ledger across Karpenter-pooled nodes only. Each
 * value carries its own certainty; an absent value means the source was not
 * observed (unavailable ≠ zero).
 */
export interface CapacitySchedulingCapacity {
  scheduledRequests?: CapacityQuantityObservation;
  allocatable?: CapacityQuantityObservation;
  inFlightCapacity?: CapacityQuantityObservation;
  /** SUBSET of scheduledRequests from pods with spec.priority < 0 (potential preemption victims). Never additive with scheduledRequests. */
  negativePriorityRequests?: CapacityQuantityObservation;
}

export interface CapacityOverviewResponse extends CapacityResponseMeta {
  state: CapacityIntegrationState;
  summary: CapacityOverviewSummary;
  pools: CapacityPoolSummary[];
  poolsTruncated: boolean;
  /** Logical-group inventory across every manager; empty is a true zero only under observed node coverage. */
  groups: CapacityGroupSummary[];
  /** Autoscaler-known groups with no joinable nodes (scale-to-zero included) — never counted as logical groups. */
  orphanAutoscalerGroups: CapacityAutoscalerChildObservation[];
  orphanAutoscalerGroupsMeta: CapacityBoundedResultMeta;
  /** Kueue Workloads awaiting admission, separated from rejected, deactivated, and admitted-with-pending-pods Workloads. Omitted on non-Kueue clusters. */
  kueueAdmission?: CapacityKueueAdmissionOverview;
  /** Kueue ResourceFlavor configured nominal quotas compared against matching nodes' observed allocatable capacity. Omitted on non-Kueue clusters. */
  kueueFlavorCapacity?: CapacityKueueFlavorCapacityOverview;
}

/**
 * Groups Kueue Workloads sharing the same classified admission state,
 * attention level, and staleness flag.
 */
export interface CapacityKueueReasonBucket {
  state: string;
  attention: string;
  /** True when the verdict came from an earlier Workload generation before a spec edit. Stale unreserved buckets omit newly-edited spec queues from `queues`. */
  stale?: boolean;
  count: number;
  /** Deterministic representative controller message. Omitted when none reported. */
  sampleMessage?: string;
  /** Sum of `spec.podSets` requests across unreserved Workloads in this bucket. Omitted when none contribute demand (with complete parsing). */
  declaredDemand?: CapacityQuantityObservation;
  /** Sum of effective reserved Kueue quota across quota-reserved Workloads in this bucket. Omitted when none contribute quota (with complete parsing). */
  reservedQuota?: CapacityQuantityObservation;
  /** Up to 3 ClusterQueues (or LocalQueues when ClusterQueue is unresolved) affected by this reason, sorted by count descending. */
  queues: CapacityResourceIdentity[];
  queuesMeta: CapacityBoundedResultMeta;
}

/** Bounded preview row for an awaiting, rejected, or deactivated Kueue Workload. */
export interface CapacityKueueAdmissionWorkload {
  workload: CapacityResourceIdentity;
  phase: "pending" | "quota_reserved" | "admitted" | "finished" | (string & {});
  admission: KueueAdmissionState;
  /** `spec.queueName` reference. `uid` and `apiVersion` are populated when the LocalQueue was observed to exist; both are omitted when LocalQueues were unread or the LocalQueue does not exist. Omitted when `spec.queueName` is empty. */
  localQueue?: CapacityResourceIdentity;
  /** Reserved ClusterQueue (`status.admission.clusterQueue`) or target of `LocalQueue.spec.clusterQueue`. Omitted when unresolved/missing and unreserved. */
  clusterQueue?: CapacityResourceIdentity;
  /** True when `clusterQueue` could not be determined because LocalQueues were not read in this Workload's namespace. */
  clusterQueueUnresolved?: boolean;
  /** Workload's controller OwnerReference, when present. */
  owner?: CapacityResourceIdentity;
  /** Set for unreserved awaiting Workloads from `spec.podSets` (including an empty `lower_bound` observation when parsing was incomplete). Omitted for quota-reserved or separated Workloads. */
  declaredDemand?: CapacityQuantityObservation;
  /** Set for quota-reserved awaiting Workloads from `status.admission.podSetAssignments` (including an empty `lower_bound` observation when parsing was incomplete). Omitted for unreserved or separated Workloads. */
  reservedQuota?: CapacityQuantityObservation;
  /** `metadata.creationTimestamp` in UTC. Omitted if unset. */
  createdAt?: string;
}

/** Aggregates Workloads actively awaiting Kueue admission. */
export interface CapacityKueueAwaitingSummary {
  /** Certainty of `count` and `quotaReservedCount` (`exact` when all cluster namespaces were read without narrowing; `lower_bound` otherwise). */
  certainty: CapacityCertainty;
  /** Total actively awaiting Workloads (unreserved + quota-reserved). Unreserved count is `count - quotaReservedCount`. */
  count: number;
  /** Subset of `count` already holding reserved quota (awaiting AdmissionChecks or topology). */
  quotaReservedCount: number;
  /** Sum of `spec.podSets` requests across unreserved awaiting Workloads only. Omitted when there are no unreserved awaiting Workloads or none declare requests (with complete parsing). */
  declaredDemand?: CapacityQuantityObservation;
  /** Sum of effective reserved Kueue quota across quota-reserved awaiting Workloads only. Omitted when `quotaReservedCount` is 0 or none report quota (with complete parsing). */
  reservedQuota?: CapacityQuantityObservation;
  byReason: CapacityKueueReasonBucket[];
  workloads: CapacityKueueAdmissionWorkload[];
  workloadsMeta: CapacityBoundedResultMeta;
}

/** Aggregates a non-waiting Kueue Workload population (Rejected or Deactivated) kept separate from Awaiting demand. */
export interface CapacityKueueSeparatedWorkloadsSummary {
  /** Certainty of `count` (`exact` when all cluster namespaces were read without narrowing; `lower_bound` otherwise). */
  certainty: CapacityCertainty;
  count: number;
  byReason: CapacityKueueReasonBucket[];
  workloads: CapacityKueueAdmissionWorkload[];
  workloadsMeta: CapacityBoundedResultMeta;
}

/** Bounded preview row for an admitted Workload with one or more matched Pending Pods. */
export interface CapacityKueueAdmittedPendingWorkload {
  workload: CapacityResourceIdentity;
  localQueue?: CapacityResourceIdentity;
  clusterQueue?: CapacityResourceIdentity;
  owner?: CapacityResourceIdentity;
  pendingPodCount: number;
  /** Effective requests of this Workload's matched Pending Pods. Omitted if matched Pods declare no requests. */
  pendingPodRequests?: CapacityQuantityObservation;
  /** Effective reserved Kueue quota of this Workload (including an empty `lower_bound` observation when parsing was incomplete). Omitted when empty and complete. */
  reservedQuota?: CapacityQuantityObservation;
  /** Status of Kueue's `PodsReady` condition. Omitted when absent. */
  podsReadyStatus?: "True" | "False" | "Unknown" | (string & {});
}

/** Summarizes admitted Workloads with observed unscheduled ungated Pending Pods (already counted in Capacity's Pending pods). */
export interface CapacityKueueAdmittedPendingPodsSummary {
  /** `exact` only when Workload coverage, Pod coverage, and every Pod-to-Workload ownership check in admitted namespaces completed without ambiguity; otherwise `lower_bound`. */
  certainty: CapacityCertainty;
  workloadCount: number;
  pendingPodCount: number;
  /** Sum of effective requests of matched Pending Pods (subset of Capacity's `aggregateDemand`, never additive). Omitted when `workloadCount` is 0 or matched Pods declare no requests. */
  pendingPodRequests?: CapacityQuantityObservation;
  /** Sum of effective reserved Kueue quota of matched admitted Workloads. Omitted when `workloadCount` is 0 or none report quota (with complete parsing). */
  reservedQuota?: CapacityQuantityObservation;
  workloads: CapacityKueueAdmittedPendingWorkload[];
  workloadsMeta: CapacityBoundedResultMeta;
}

/**
 * Kueue admission overview on Capacity Overview. Omitted entirely on non-Kueue
 * clusters (except when Kueue group discovery was partial, in which case
 * `workloadsError` is populated).
 */
export interface CapacityKueueAdmissionOverview {
  /** Namespace coverage for the Kueue Workload read. Mutually exclusive with `workloadsError`. */
  workloadsCoverage?: ResourceReadCoverage;
  /** Set when Workloads could not be read at all (RBAC denial, sync pending, or partial discovery). When present, `workloadsCoverage` and all four population summaries are omitted — absence of data is never zero. */
  workloadsError?: ResourceReadErrorBody;
  /** Set when LocalQueues could not be read at all. Workload counts and demand remain populated; only unreserved ClusterQueue attribution is unavailable. */
  localQueuesError?: ResourceReadErrorBody;
  /** Namespaces where Workloads were read but LocalQueues were not read. Affects ClusterQueue attribution only — Workload counts and demand totals are unaffected. Omitted when every read Workload namespace also had LocalQueues read. */
  submissionUnresolved?: ReadGapSet<string>;
  /** Actively awaiting Workloads. Omitted when `workloadsError` is set. */
  awaiting?: CapacityKueueAwaitingSummary;
  /** AdmissionCheck-rejected Workloads not yet deactivated. Omitted when `workloadsError` is set. */
  rejected?: CapacityKueueSeparatedWorkloadsSummary;
  /** Deactivated and on-hold Workloads. Omitted when `workloadsError` is set. */
  deactivated?: CapacityKueueSeparatedWorkloadsSummary;
  /** Admitted Workloads with unscheduled ungated Pending Pods. Omitted whenever `workloadsError` is set OR Pods were not observed for the request. */
  admittedWithPendingPods?: CapacityKueueAdmittedPendingPodsSummary;
}

/**
 * Slim count-only Kueue summary on Capacity Demand. Always cluster-wide (scoped
 * only by the caller's namespace/RBAC visibility): independent of Demand's
 * `pool`, `state`, `owner`, and `pod` filters and populated even when Karpenter
 * is not detected. Note that `/api/capacity/demand` still enforces Capacity's
 * cluster-wide NodePool RBAC gate (returning 403 when NodePools exist and the
 * caller is denied). Omitted on non-Kueue clusters.
 */
export interface CapacityKueueAdmissionDemandSummary {
  /** Certainty of `awaitingCount`: `exact`, `lower_bound`, or `unknown` (when `workloadsError` is set). */
  certainty: CapacityCertainty;
  /** Namespace coverage for the Workload read. Mutually exclusive with `workloadsError`. */
  workloadsCoverage?: ResourceReadCoverage;
  /** Set when Workloads could not be read; `awaitingCount` and `workloadsCoverage` are omitted and `certainty` is `unknown`. */
  workloadsError?: ResourceReadErrorBody;
  /** Count of actively awaiting Workloads (same predicate as Overview's `awaiting.count`). Omitted when `workloadsError` is set. */
  awaitingCount?: number;
}

export type CapacityKueueFlavorStatus = "observed" | "missing" | "unreadable";

export type CapacityKueueFlavorAllocatableState =
  | "observed"
  | "not_advertised"
  | "unavailable";

export interface CapacityKueueFlavorNodeSummary {
  total: number;
  ready: number;
  notReady?: number;
  cordoned?: number;
  removing?: number;
  controlPlaneExcluded?: number;
  nodesWithUndeclaredTaints?: number;
  undeclaredTaintKeys?: string[];
  undeclaredTaintKeysTruncated?: boolean;
}

export interface CapacityKueueFlavorResourceComparison {
  resource: string;
  nominalQuotaTotal: string;
  allocatableState: CapacityKueueFlavorAllocatableState;
  allocatable?: string;
  readyAllocatable?: string;
}

export interface CapacityKueueFlavorQueueResource {
  resource: string;
  nominalQuota: string;
  borrowingLimit?: string;
  lendingLimit?: string;
}

export interface CapacityKueueFlavorQueueEntry {
  clusterQueue: CapacityResourceIdentity;
  cohort?: string;
  stopPolicy?: string;
  resources: CapacityKueueFlavorQueueResource[];
}

export interface CapacityKueueFlavorComparison {
  name: string;
  status: CapacityKueueFlavorStatus;
  flavor?: CapacityResourceIdentity;
  nodeLabels?: Record<string, string>;
  topologyName?: string;
  nodes?: CapacityKueueFlavorNodeSummary;
  overlapsWith?: string[];
  resources?: CapacityKueueFlavorResourceComparison[];
  clusterQueues?: CapacityKueueFlavorQueueEntry[];
}

export interface CapacityKueueFlavorCapacityOverview {
  clusterQueuesCoverage?: ResourceReadCoverage;
  clusterQueuesError?: ResourceReadErrorBody;
  resourceFlavorsCoverage?: ResourceReadCoverage;
  resourceFlavorsError?: ResourceReadErrorBody;
  nodesCertainty: CapacityCertainty;
  flavors?: CapacityKueueFlavorComparison[];
}

export interface CapacityPoolDetailResponse extends CapacityResponseMeta {
  state: CapacityIntegrationState;
  pool?: CapacityPoolObservation;
}

export interface CapacityPoolListResponse extends CapacityResponseMeta {
  state: CapacityIntegrationState;
  items: CapacityPoolSummary[];
  page: CapacityPageInfo;
}

export interface CapacityMemberListResponse extends CapacityResponseMeta {
  state: CapacityIntegrationState;
  pool: CapacityResourceIdentity;
  type: CapacityMemberType;
  items: CapacityPoolMember[];
  page: CapacityPageInfo;
}

export type CapacityDemandState =
  | "waiting_for_scheduler"
  | "held"
  | "awaiting_capacity"
  | "blocked"
  | "unknown";

export interface CapacityDemandCounts {
  podCount: number;
  groupCount: number;
}

export interface CapacityDemandSummary {
  total: CapacityDemandCounts;
  byState: Record<CapacityDemandState, CapacityDemandCounts>;
}

export interface CapacitySchedulingConstraint {
  predicate: string;
  key?: string;
  operator?: string;
  values: string[];
  sourcePath: string;
}

export interface CapacitySchedulingSignature {
  fingerprint: string;
  constraints: CapacitySchedulingConstraint[];
  constraintsMeta: CapacityBoundedResultMeta;
  tolerations: CapacityToleration[];
  tolerationsMeta: CapacityBoundedResultMeta;
}

export interface CapacitySchedulerReason {
  code: string;
  source: string;
  message?: string;
  count: number;
  firstSeen: string;
  lastSeen: string;
}

export type CapacityPoolEvaluationResult =
  "declared_compatible" | "incompatible" | "unknown";

export interface CapacityEvaluationEvidence {
  predicate: string;
  sourcePath: string;
  observedValues: string[];
  expectedValues: string[];
  confidence: CapacityConfidence;
  explanation: string;
}

export interface CapacityPoolEvaluation {
  pool: CapacitySubjectRef;
  result: CapacityPoolEvaluationResult;
  evidence: CapacityEvaluationEvidence[];
  evidenceMeta: CapacityBoundedResultMeta;
  unknownPredicates: string[];
  unknownPredicatesMeta: CapacityBoundedResultMeta;
}

export interface CapacityPoolEvaluationCounts {
  declaredCompatible: number;
  incompatible: number;
  unknown: number;
}

export interface CapacityDemandGroup {
  id: string;
  fingerprint: string;
  owner?: CapacitySubjectRef;
  pods: CapacityResourceIdentity[];
  podsMeta: CapacityBoundedResultMeta;
  namespace: string;
  firstSeen: string;
  lastSeen: string;
  podCount: number;
  /** Pods holding a scheduler node nomination (preemption in progress; best-effort — never changes state or eligibility). */
  nominatedPodCount?: number;
  perPodRequests: CapacityQuantityObservation;
  aggregateRequests: CapacityQuantityObservation;
  schedulingSignature: CapacitySchedulingSignature;
  state: CapacityDemandState;
  schedulerReasons: CapacitySchedulerReason[];
  schedulerReasonsMeta: CapacityBoundedResultMeta;
  poolEvaluations: CapacityPoolEvaluation[];
  poolEvaluationsMeta: CapacityBoundedResultMeta;
  poolEvaluationCounts: CapacityPoolEvaluationCounts;
  issues: Issue[];
}

export interface CapacityDemandResponse extends CapacityResponseMeta {
  state: CapacityIntegrationState;
  summary?: CapacityDemandSummary;
  /** Slim cluster-wide Kueue awaiting-count summary (independent of Demand filters; populated even when `state === "not_detected"`). `/api/capacity/demand` still enforces Capacity's NodePool RBAC gate (403 when NodePools exist and the caller is denied). */
  kueueAdmission?: CapacityKueueAdmissionDemandSummary;
  items: CapacityDemandGroup[];
  page: CapacityPageInfo;
}

export type CapacityActivityType =
  | "provision"
  | "launch_failure"
  | "registration_failure"
  | "initialization_failure"
  | "disruption"
  | "interruption"
  | "termination"
  | "config_change";
/** `ended` terminalizes an episode without asserting a cause — the subject went
 *  away before reaching its goal and no failure evidence was recorded. It is
 *  deliberately neither `completed` nor `failed`. */
export type CapacityActivityState =
  | "open"
  | "completed"
  | "ended"
  | "failed"
  | "observed"
  | "blocked"
  | "unknown";
export type CapacityEvidenceSource =
  "condition" | "k8s_event" | "resource_change";
export type CapacityEvidenceRelationship =
  "direct" | "structural" | "correlated";

export interface CapacityActivityEvidence {
  at: string;
  source: CapacityEvidenceSource;
  reasonCode: string;
  rawReason?: string;
  rawMessage?: string;
  relationship: CapacityEvidenceRelationship;
  confidence: CapacityConfidence;
  refs: CapacityResourceIdentity[];
}

export interface CapacityActivityEpisode {
  id: string;
  type: CapacityActivityType;
  state: CapacityActivityState;
  summary: string;
  primaryReasonCode?: string;
  startedAt: string;
  endedAt?: string;
  durationSeconds?: number;
  pool?: CapacityResourceIdentity;
  claim?: CapacityResourceIdentity;
  node?: CapacityResourceIdentity;
  evidence: CapacityActivityEvidence[];
  evidenceMeta: CapacityBoundedResultMeta;
}

export type CapacityCursorStatus = "valid" | "epoch_changed" | "evicted";

export interface CapacityObservationGap {
  detectedAt: string;
  reason: string;
  previousCursor?: string;
  newEpoch?: string;
}

export interface CapacityRetention {
  mode: string;
  maxEvents?: number;
  maxAgeSeconds?: number;
}

export interface CapacityObservationWindow {
  startedAt: string;
  endedAt: string;
  sources: CapacityEvidenceSource[];
  retention: CapacityRetention;
  gaps: CapacityObservationGap[];
}

export interface CapacityActivityTypeCounts {
  total: number;
  byState: Partial<Record<CapacityActivityState, number>>;
}

export interface CapacityActivityAggregate {
  total: number;
  byType: Partial<Record<CapacityActivityType, CapacityActivityTypeCounts>>;
}

export interface CapacityActivityResponse extends CapacityResponseMeta {
  state: CapacityIntegrationState;
  items: CapacityActivityEpisode[];
  page: CapacityPageInfo;
  cursorStatus: CapacityCursorStatus;
  cursorGap?: CapacityObservationGap;
  observation: CapacityObservationWindow;
  /** Whole-window rollup; present only on first-page responses and never narrowed by the type filter. */
  aggregate?: CapacityActivityAggregate;
}
