import type { Relationships } from '../../types/core'
import type { ResourceCoverage } from '../../types/resource-coverage'
import type { GitOpsRow, MultiTargetDelivery } from './GitOpsTableView'
import type { GitOpsWorkloadHealth } from './workload-health'
import type { BadgeSeverity } from '../ui/Badge'
import type { StatusTone } from '../ui/status-tone'
import { pluralize } from '../../utils/pluralize'
import { formatKubernetesLabelSelector } from '../resources/resource-utils-calico'

export const SVELTOS_CONFIG_GROUP = 'config.projectsveltos.io'
export const SVELTOS_CLUSTER_GROUP = 'lib.projectsveltos.io'
export const SVELTOS_CAPI_GROUP = 'cluster.x-k8s.io'
export const SVELTOS_PAUSE_ANNOTATION = 'profile.projectsveltos.io/paused'

// Wire types mirroring pkg/sveltos/types.go.

export type SveltosTargetState =
  | 'failed'
  | 'conflict'
  | 'wouldConflict'
  | 'blocked'
  | 'provisioning'
  | 'waiting'
  | 'previous'
  | 'notStarted'
  | 'unknown'
  | 'paused'
  | 'dryRun'
  | 'delivered'

export type SveltosRowTargetState = SveltosTargetState | 'cleanup'

export type SveltosPauseState =
  | 'active'
  | 'paused'
  | 'pauseRequested'
  | 'resumeRequested'
  | 'suspended'

export type SveltosRolloutPosition = 'current' | 'previous' | 'waiting'

export type SveltosDeliveryScope = 'all' | 'selectedTargets'

export type SveltosDeliveryBucket =
  | 'failed'
  | 'warning'
  | 'progressing'
  | 'paused'
  | 'dryRun'
  | 'delivered'
  | 'noTargets'
  | 'unknown'

export type SveltosDeliveryUrgency = 'critical' | 'warning' | 'progressing' | 'info' | 'ok'

export type SveltosRollupCertainty = 'exact' | 'lowerBound' | 'unknown'


export type SveltosDeliveryWarning =
  | 'would_conflict'
  | 'rollout_halted'
  | 'drift_active'
  | 'cleanup_active'
  | 'paused_with_pending'

export type SveltosHealthEligibility = 'eligible' | 'dryRun' | 'cleaning' | 'notDeployed' | 'unknown'

export interface SveltosDeliveryRollupCounts {
  total: number
  delivered?: number
  failed?: number
  waiting?: number
  progressing?: number
  wouldConflict?: number
  dryRun?: number
  paused?: number
  cleanup?: number
  removalPreview?: number
  unread?: number
  awaitingStatus?: number
  healthEligible?: number
  healthEligibilityUnknown?: number
}

export interface SveltosDeliveryRollup {
  scope: SveltosDeliveryScope
  bucket: SveltosDeliveryBucket
  state?: SveltosTargetState
  urgency: SveltosDeliveryUrgency
  badgeLabel: string
  badgeSeverity: BadgeSeverity
  breakdown?: string
  reason?: string
  certainty: SveltosRollupCertainty
  counts: SveltosDeliveryRollupCounts
  driftTargets?: number
  rolloutHaltedBy?: SveltosClusterRef[]
  warnings?: SveltosDeliveryWarning[]
  lastApplied?: string
}

export interface SveltosScopedRolloutContext {
  rolloutHalted?: boolean
  rolloutHaltedBy?: SveltosClusterRef[]
  waitingTargets?: number
  totalTargets?: number
  partial?: boolean
}

export interface SveltosModeNote {
  code: string
  text: string
}

export interface SveltosOverviewPage {
  total: number
  limit: number
  hasMore: boolean
  nextCursor?: string
  partial?: boolean
}

export type SveltosTargetMembership =
  | 'active'
  | 'cleanup'
  | 'removalPreview'
  | 'notTargeted'
  | 'unverified'

export interface SveltosTargetPage {
  items: SveltosTargetDetail[]
  total: number
  limit: number
  hasMore: boolean
  pageReset: boolean
  nextCursor?: string
}

export interface SveltosSelectedTarget {
  ref: SveltosClusterRef
  membership: SveltosTargetMembership
  staleRegistration?: boolean
  target?: SveltosTargetDetail
  cleanup?: SveltosCleanupRecord
  removalPreview?: SveltosTargetDetail
  targeting?: SveltosTargetExplanation
  coverage?: Record<string, ResourceCoverage>
}

export type SveltosManagerEvidence =
  | 'provisioned'
  | 'managing'
  | 'failed'
  | 'removing'
  | 'paused'
  | 'dryRun'
  | 'conflict'

export interface SveltosObjectRef {
  group?: string
  kind?: string
  namespace?: string
  name: string
  uid?: string
}

export interface SveltosOwnerRef {
  apiVersion: string
  kind: string
  name: string
  uid?: string
  controller?: boolean
}

export interface SveltosClusterRef {
  group: string
  kind: string
  namespace: string
  name: string
  uid?: string
}

export interface SveltosHelmTarget {
  releaseNamespace: string
  releaseName: string
}

export interface SveltosProfileSource {
  repositoryURL?: string
  chartName?: string
  chartVersion?: string
  referencedCount?: number
  label?: string
}

export interface SveltosSourceSummary {
  count: number
  kinds?: string[]
  label?: string
  primary?: SveltosProfileSource
}

export interface SveltosDestinationIdentity {
  server?: string
  pathHash?: string
  caFingerprints?: string[]
  identitySource?: string
  unresolvedReason?: string
}

export interface SveltosDeliveryCounts {
  total: number
  delivered?: number
  failed?: number
  conflict?: number
  wouldConflict?: number
  blocked?: number
  provisioning?: number
  waiting?: number
  previous?: number
  notStarted?: number
  unknown?: number
  paused?: number
  dryRun?: number
  cleanup?: number
  attention?: number
}

export interface SveltosTargetSummary {
  ref: SveltosClusterRef
  state: SveltosRowTargetState
  healthEligibility?: SveltosHealthEligibility
  cleaning?: boolean
  unmatched?: boolean
  reason?: string
  rolloutPosition?: SveltosRolloutPosition
  hasDrift?: boolean
  driftReconciled?: boolean
  lastApplied?: string
  summaryRef?: SveltosObjectRef
  historical?: boolean
  staleRegistration?: boolean
  helmTargets?: SveltosHelmTarget[]
}

export interface SveltosProfileOverview {
  kind: 'ClusterProfile' | 'Profile'
  namespace: string
  name: string
  uid: string
  resourceVersion?: string
  labels?: Record<string, string>
  creationTimestamp?: string
  deletionTimestamp?: string
  syncMode: string
  modeNote?: SveltosModeNote
  paused: boolean
  pauseAnnotationPresent: boolean
  pauseState: SveltosPauseState
  reconciliationLabel?: string
  targetsNotEvaluated?: boolean
  tier?: number
  maxUpdate?: string
  dependsOn?: string[]
  source: SveltosProfileSource
  sourceSummary?: SveltosSourceSummary
  delivery: SveltosDeliveryRollup
  profileContext?: SveltosScopedRolloutContext
  partial?: boolean
}

export type SveltosRegistrationState = 'unreadable' | 'notRegistered' | 'unknown'

export interface SveltosRegistrationOverview {
  ref: SveltosClusterRef
  apiVersion?: string
  labels?: Record<string, string>
  registered?: boolean
  registrationState?: SveltosRegistrationState
  ready?: boolean
  disconnected?: boolean
  connectionStatus?: string
  reason?: string
  kubernetesVersion?: string
  paused?: boolean
  pullMode?: boolean
  agentLastReportTime?: string
  kubeconfigSecret?: string
  profileCount?: number
  healthEligibleProfiles?: number
  profilesPartial?: boolean
  unevaluatedProfiles?: number
  delivery?: SveltosDeliveryRollup
  partial?: boolean
  destination?: SveltosDestinationIdentity
  /** Optional host-supplied workload health rollup for this managed cluster. */
  workloadHealth?: GitOpsWorkloadHealth
}

export interface SveltosProfileOnCluster {
  kind: 'ClusterProfile' | 'Profile'
  namespace: string
  name: string
  uid?: string
  syncMode?: string
  stopMatchingBehavior?: string
  paused?: boolean
  state: SveltosRowTargetState
  cleaning?: boolean
  reason?: string
  rolloutPosition?: SveltosRolloutPosition
  hasDrift?: boolean
  driftReconciled?: boolean
  lastApplied?: string
  summaryRef?: SveltosObjectRef
  explanation?: SveltosTargetExplanation
  /** Optional host-supplied workload health for this profile on this cluster. */
  workloadHealth?: GitOpsWorkloadHealth
  healthEligibility?: SveltosHealthEligibility
}

export type SveltosTargetingVerdict = 'match' | 'noMatch' | 'unknown'

export type SveltosRecordedTargeting = 'match' | 'noMatch' | 'notEvaluated'

export interface SveltosTargetingCheck {
  result: SveltosTargetingVerdict
  text: string
  kind?: string
  key?: string
  set?: string
  ref?: string
}

export interface SveltosTargetExplanation {
  ref: SveltosClusterRef
  verdict: SveltosTargetingVerdict
  reason: string
  checks: SveltosTargetingCheck[]
  checksTotal?: number
  checksTruncated?: boolean
  recorded: SveltosRecordedTargeting
  disagreement?: boolean
  delivery?: SveltosTargetSummary
  profilePaused?: boolean
  summaryPaused?: boolean
  clusterPaused?: boolean
  disconnected?: boolean
}

export interface SveltosNonTargetingProfile {
  kind: 'ClusterProfile' | 'Profile'
  namespace: string
  name: string
  uid?: string
  syncMode?: string
  paused?: boolean
  explanation: SveltosTargetExplanation
}

export type SveltosAppliedState =
  | 'recorded'
  | 'noConfiguration'
  | 'noProfileGroup'
  | 'ownerMismatch'
  | 'unavailable'

export interface SveltosAppliedResource {
  /** API group (`""` for core resources; always serialized explicitly). */
  group: string
  kind: string
  namespace?: string
  name: string
  /** `"Local"` or `"Remote"` when recorded by Sveltos; omitted when unknown. */
  deploymentType?: 'Local' | 'Remote' | string
  lastAppliedTime?: string
}

export interface SveltosAppliedChart {
  releaseName: string
  releaseNamespace?: string
  chartVersion?: string
  repoURL?: string
  lastAppliedTime?: string
}

export interface SveltosAppliedGroup {
  state?: SveltosAppliedState
  kind: 'ClusterProfile' | 'Profile'
  namespace?: string
  name: string
  uid?: string
  historical?: boolean
  resources?: SveltosAppliedResource[]
  charts?: SveltosAppliedChart[]
  resourcesTotal?: number
  chartsTotal?: number
  truncated?: boolean
  unavailable?: string
  unavailableCode?: string
}

export interface SveltosAppliedEvidence {
  state?: SveltosAppliedState
  uid?: string
  historical?: boolean
  resources?: SveltosAppliedResource[]
  charts?: SveltosAppliedChart[]
  resourcesTotal?: number
  chartsTotal?: number
  truncated?: boolean
  unavailable?: string
  unavailableCode?: string
}

export type SveltosPlanWithheldReason =
  | 'secret_object'
  | 'helm_values'
  | 'secret_source_profile'
  | 'owner_unresolved'

export type SveltosPlanState = 'reported' | 'pending' | 'unavailable'

export type SveltosPlanPreviewState = 'error' | 'wouldConflict' | 'changes' | 'other' | 'clean'

export interface SveltosPlanActionCounts {
  create?: number
  update?: number
  delete?: number
  conflict?: number
  error?: number
  noAction?: number
  other?: number
}

export type SveltosPlanFreshnessStatus = 'unknown' | 'previousSpec'

export type SveltosPlanFreshnessBasis = 'spec_copy_diff'

export interface SveltosPlanFreshness {
  status: SveltosPlanFreshnessStatus
  basis?: SveltosPlanFreshnessBasis
}

export type SveltosPlanEntryCategory = 'resource' | 'helmRelease'

export type SveltosPlanWithheldContent = 'diff' | 'message'

export type SveltosPlanStructureReason = 'owner_unresolved'

export interface SveltosPlanEntryRef {
  group?: string
  kind: string
  namespace?: string
  name: string
  chartName?: string
  releaseName?: string
  releaseNamespace?: string
}

export interface SveltosPlanEntry {
  source: 'helm' | 'resources' | 'kustomize' | string
  category?: SveltosPlanEntryCategory
  action: string
  ref: SveltosPlanEntryRef
  version?: string
  diff?: string
  diffTruncated?: boolean
  note?: string
  withheldReason?: SveltosPlanWithheldReason
  withheldContent?: SveltosPlanWithheldContent
}

export type SveltosPlanDetailLevel = 'structure' | 'full'

export interface SveltosPlan {
  state?: SveltosPlanState
  detail?: SveltosPlanDetailLevel
  structureReason?: SveltosPlanStructureReason
  previewState?: SveltosPlanPreviewState
  summary: string
  actionCounts?: SveltosPlanActionCounts
  freshness?: SveltosPlanFreshness
  pending?: string[]
  failed?: string[]
  entries?: SveltosPlanEntry[]
  entriesTotal?: number
  entriesExcludedNoAction?: number
  withheldReasons?: SveltosPlanWithheldReason[]
  truncated?: boolean
  unavailable?: string
  unavailableCode?: string
}

export type SveltosPlanEvidence = SveltosPlan

export interface SveltosPlanGroup extends SveltosPlan {
  groupingBasis?: 'action_outline' | string
  targets: SveltosClusterRef[]
  targetsTotal?: number
}

export interface SveltosClusterDetail {
  context: string
  registration: SveltosRegistrationOverview
  profiles: SveltosProfileOnCluster[]
  profilesTotal: number
  profilesTruncated?: boolean
  nonTargeting?: {
    items: SveltosNonTargetingProfile[]
    total: number
    offset: number
    limit: number
    nextOffset?: number
    hasMore: boolean
  }
  applied?: SveltosAppliedGroup[]
  appliedOmittedGroups?: number
  appliedState?: SveltosAppliedState
  appliedUnavailableCode?: string
  appliedTruncated?: boolean
  envelopeTruncated?: string[]
  partial?: boolean
  coverage: Record<string, ResourceCoverage>
}

export interface SveltosOverviewCounts {
  clusterProfiles: number
  profiles: number
  registrations: number
  attentionProfiles: number
}

export interface SveltosOverview {
  context: string
  installed?: boolean
  scope?: SveltosDeliveryScope
  truncated?: boolean
  registrationsTruncated?: boolean
  partial?: boolean
  destinationsDisabled?: boolean
  counts: SveltosOverviewCounts
  profiles?: SveltosProfileOverview[]
  profilesPage?: SveltosOverviewPage
  registrations?: SveltosRegistrationOverview[]
  registrationsPage?: SveltosOverviewPage
  coverage: Record<string, ResourceCoverage>
}

export interface SveltosLabelSelectorRequirement {
  key: string
  operator: string
  values?: string[]
}

export interface SveltosLabelSelector {
  matchLabels?: Record<string, string>
  matchLabelsTotal?: number
  matchExpressions?: SveltosLabelSelectorRequirement[]
  matchExpressionsTotal?: number
}

export interface SveltosPolicyRefSummary {
  kind: string
  namespace?: string
  name: string
  deploymentType?: string
}

export interface SveltosHelmChartSummary {
  repositoryURL?: string
  repositoryName?: string
  chartName?: string
  chartVersion?: string
  releaseName?: string
  releaseNamespace?: string
  helmChartAction?: string
}

export interface SveltosKustomizationRefSummary {
  kind: string
  namespace?: string
  name: string
  path?: string
}

export interface SveltosSpecSummary {
  clusterSelector?: SveltosLabelSelector
  clusterRefs?: SveltosClusterRef[]
  clusterRefsTotal?: number
  setRefs?: string[]
  setRefsTotal?: number
  helmCharts?: SveltosHelmChartSummary[]
  helmChartsTotal?: number
  policyRefs?: SveltosPolicyRefSummary[]
  policyRefsTotal?: number
  kustomizationRefs?: SveltosKustomizationRefSummary[]
  kustomizationRefsTotal?: number
  stopMatchingBehavior?: string
  suspensionReason?: string
}

export interface SveltosDriftResourceRef {
  group?: string
  kind: string
  namespace?: string
  name: string
  detectedTime?: string
}

export interface SveltosFeatureDrift {
  lastDetected: string
  reconciled: boolean
  truncated?: boolean
  latest?: SveltosDriftResourceRef[]
  other?: SveltosDriftResourceRef[]
  otherLabel?: string
}

export interface SveltosFeatureDetail {
  featureID: string
  status: string
  failing?: boolean
  retrying?: boolean
  nonRetriable?: boolean
  failureMessage?: string
  failureReason?: string
  consecutiveFailures?: number
  lastAppliedTime?: string
  drift?: SveltosFeatureDrift
}

export interface SveltosHelmReleaseDetail {
  releaseNamespace: string
  releaseName: string
  status: string
  rawStatus?: string
  chartVersion?: string
  latestVersion?: string
  conflictMessage?: string
  failureMessage?: string
  repeatsFeatureFailure?: boolean
}

export interface SveltosPendingItem {
  kind?: string
  namespace?: string
  name: string
  action?: string
  reason?: string
}

export interface SveltosPendingFeature {
  featureID: string
  summary?: string
  items?: SveltosPendingItem[]
}

export interface SveltosTargetDetail extends SveltosTargetSummary {
  summaryPaused?: boolean
  summarySuspension?: string
  hasNonRetriableFailure?: boolean
  clusterPausedReason?: string
  modeNote?: SveltosModeNote
  stopMatchingBehavior?: string
  profileFailure?: string
  profileFailureIsOptimisticLockConflict?: boolean
  summaryFailure?: string
  summaryFailureIsOptimisticLockConflict?: boolean
  dependencies?: string
  dependencyBlockers?: string[]
  features: SveltosFeatureDetail[]
  pendingFeatures?: SveltosPendingFeature[]
  helmReleases?: SveltosHelmReleaseDetail[]
  applied?: SveltosAppliedEvidence
  plan?: SveltosPlanEvidence
  truncated?: boolean
}

export interface SveltosCleanupRecord {
  ref: SveltosClusterRef
  summaryRef: SveltosObjectRef
  unmatched: boolean
  state: SveltosRowTargetState
  cleaning: boolean
  stopMatchingBehavior?: string
  reason?: string
}

export interface SveltosProfileDetail extends SveltosProfileOverview {
  context: string
  stateCounts?: SveltosDeliveryCounts
  hasClusterPausedTarget?: boolean
  hasNonRetriableFailure?: boolean
  annotations?: Record<string, string>
  ownerReferences?: SveltosOwnerRef[]
  relationships?: Relationships
  specSummary: SveltosSpecSummary
  envelopeTruncated?: string[]
  targets: SveltosTargetPage
  selectedTarget?: SveltosSelectedTarget
  cleanup: SveltosCleanupRecord[]
  cleanupTotal?: number
  cleanupTruncated?: boolean
  removalPreviews: {
    items: SveltosTargetDetail[]
    total: number
    nextCursor?: string
  }
  planOverview?: SveltosPlanGroup[]
  planOverviewTotal?: number
  planOverviewOmittedGroups?: number
  planUnavailableCount?: number
  targeting?: SveltosTargetExplanation[]
  targetingTotal?: number
  targetingTruncated?: boolean
  explainCandidates?: SveltosClusterRef[]
  explainCandidatesTotal?: number
  explainCandidatesTruncated?: boolean
  evidenceTruncated?: boolean
  coverage: Record<string, ResourceCoverage>
}

export interface SveltosDrawerDetailTarget {
  group?: string
  kind: string
  namespace?: string
  name: string
  target?: SveltosClusterRef
}

export interface SveltosProfileDrawerFacts {
  matchingCount: number
  targetsNotEvaluated?: boolean
  syncMode: string
  modeNote?: SveltosModeNote
  paused: boolean
  pauseAnnotationPresent: boolean
  pauseState: SveltosPauseState
  reconciliationLabel?: string
  sourceSummary?: SveltosSourceSummary
  specSummary?: SveltosSpecSummary
  maxUpdate?: string
  tier?: number
  dependsOn?: string[]
  detailTarget?: SveltosDrawerDetailTarget
  detailLabel?: string
}

export interface SveltosSummaryDrawerFacts {
  ownerProfile?: SveltosObjectRef
  target?: SveltosClusterRef
  state?: SveltosRowTargetState
  stateLabel?: string
  cleaning?: boolean
  paused: boolean
  suspensionReason?: string
  modeNote?: SveltosModeNote
  stopMatchingBehavior?: string
  failureMessage?: string
  isOptimisticLockConflict?: boolean
  dependencies?: string
  features: SveltosFeatureDetail[]
  pendingFeatures?: SveltosPendingFeature[]
  helmReleases?: SveltosHelmReleaseDetail[]
  detailTarget?: SveltosDrawerDetailTarget
  detailLabel?: string
}

export interface SveltosClusterDrawerFacts {
  ready?: boolean
  disconnected: boolean
  connectionStatus?: string
  failureMessage?: string
  kubernetesVersion?: string
  paused: boolean
  pullMode: boolean
  hasWorkloadIdentity?: boolean
  agentLastReportTime?: string
  kubeconfigSecret?: string
  detailTarget?: SveltosDrawerDetailTarget
  detailLabel?: string
}

export interface SveltosReportDrawerFacts {
  ownerProfile?: SveltosObjectRef
  target?: SveltosClusterRef
  plan?: SveltosPlan
  detailTarget?: SveltosDrawerDetailTarget
  detailLabel?: string
}

export interface SveltosConfigurationDrawerFacts {
  target?: SveltosClusterRef
  hasStatus?: boolean
  groups?: SveltosAppliedGroup[]
  groupsTotal?: number
  resourcesTotal?: number
  chartsTotal?: number
  truncated?: boolean
  detailTarget?: SveltosDrawerDetailTarget
  detailLabel?: string
}

export interface SveltosResourceFacts {
  profile?: SveltosProfileDrawerFacts
  summary?: SveltosSummaryDrawerFacts
  cluster?: SveltosClusterDrawerFacts
  report?: SveltosReportDrawerFacts
  configuration?: SveltosConfigurationDrawerFacts
}

export interface SveltosManagerMatch {
  profile: SveltosObjectRef
  clusterSummary: SveltosObjectRef
  registeredAs: SveltosClusterRef
  evidence: SveltosManagerEvidence
  message?: string
}

// Display-only helpers

export const SVELTOS_PROBLEM_STATES: ReadonlySet<SveltosRowTargetState> = new Set([
  'failed',
  'conflict',
  'wouldConflict',
  'blocked',
])

export const SVELTOS_STATE_ORDER: readonly SveltosTargetState[] = [
  'failed',
  'conflict',
  'wouldConflict',
  'blocked',
  'provisioning',
  'waiting',
  'previous',
  'notStarted',
  'unknown',
  'paused',
  'dryRun',
  'delivered',
]

export const SVELTOS_STATE_LABEL: Record<SveltosRowTargetState, string> = {
  failed: 'Failed',
  conflict: 'In conflict',
  wouldConflict: 'Would conflict',
  blocked: 'Blocked',
  provisioning: 'In progress',
  waiting: 'Waiting for rollout',
  previous: 'Previous version',
  'notStarted': 'Not started',
  unknown: 'Unknown',
  paused: 'Paused',
  'dryRun': 'Dry run',
  delivered: 'Delivered',
  cleanup: 'Cleanup',
}

// Color marks what needs attention. A dry run is the operator's choice and reads
// as neutral. A pause reads as info, like a suspended Argo CD or Flux object, and
// so do provisioning and waiting for a rollout slot, which are in-flight progress.
export const SVELTOS_STATE_TONE: Record<SveltosRowTargetState, { badge: BadgeSeverity; dot: StatusTone }> = {
  failed: { badge: 'error', dot: 'unhealthy' },
  conflict: { badge: 'error', dot: 'unhealthy' },
  wouldConflict: { badge: 'warning', dot: 'degraded' },
  blocked: { badge: 'warning', dot: 'degraded' },
  provisioning: { badge: 'info', dot: 'neutral' },
  waiting: { badge: 'info', dot: 'neutral' },
  previous: { badge: 'neutral', dot: 'unknown' },
  'notStarted': { badge: 'neutral', dot: 'unknown' },
  unknown: { badge: 'neutral', dot: 'unknown' },
  paused: { badge: 'info', dot: 'neutral' },
  'dryRun': { badge: 'neutral', dot: 'unknown' },
  delivered: { badge: 'success', dot: 'healthy' },
  cleanup: { badge: 'warning', dot: 'degraded' },
}

export function isSveltosProfileKind(kind: string, group: string | undefined): boolean {
  return group === SVELTOS_CONFIG_GROUP && (kind === 'clusterprofiles' || kind === 'profiles')
}

export function sveltosRollupSyncBucket(
  bucket: SveltosDeliveryBucket,
): 'Failed' | 'Warning' | 'Reconciling' | 'Paused' | 'DryRun' | 'NoTargets' | 'Synced' | 'Unknown' {
  switch (bucket) {
    case 'failed':
      return 'Failed'
    case 'warning':
      return 'Warning'
    case 'progressing':
      return 'Reconciling'
    case 'paused':
      return 'Paused'
    case 'dryRun':
      return 'DryRun'
    case 'delivered':
      return 'Synced'
    case 'noTargets':
      return 'NoTargets'
    default:
      return 'Unknown'
  }
}

export function sveltosRegistrationHasDeliveryProblem(
  row: Pick<SveltosRegistrationOverview, 'delivery'>,
): boolean {
  return row.delivery?.bucket === 'failed' || row.delivery?.bucket === 'warning'
}

const unknownSveltosWorkloadHealth: GitOpsWorkloadHealth = {
  level: 'unknown',
  label: 'Unknown',
  detail: 'Deployment evidence is incomplete',
  coverageStatus: 'partial',
}

function withSveltosHealthEligibility(health: GitOpsWorkloadHealth | undefined, unknown: boolean): GitOpsWorkloadHealth | undefined {
  if (!unknown || health?.coverageStatus === 'pending') return health
  if (!health || health.level === 'neutral' || health.reason === 'not_graded') return unknownSveltosWorkloadHealth
  return { ...health, coverageStatus: 'partial' }
}

export function sveltosRegistrationWorkloadHealth(row: SveltosRegistrationOverview): GitOpsWorkloadHealth | undefined {
  return withSveltosHealthEligibility(row.workloadHealth, (row.delivery?.counts.healthEligibilityUnknown ?? 0) > 0)
}

export function sveltosProfileOnClusterWorkloadHealth(row: SveltosProfileOnCluster): GitOpsWorkloadHealth | undefined {
  return withSveltosHealthEligibility(row.workloadHealth, row.healthEligibility === 'unknown')
}

export function sveltosOverviewToGitOpsRow(profile: SveltosProfileOverview): GitOpsRow {
  const kindName = profile.kind === 'ClusterProfile' ? 'clusterprofiles' : 'profiles'
  const rollup = profile.delivery
  const targetTotal = rollup.counts.total
  const delivery: MultiTargetDelivery = {
    bucket: rollup.bucket,
    urgency: rollup.urgency,
    syncFacet: sveltosRollupSyncBucket(rollup.bucket),
    badgeLabel: rollup.badgeLabel,
    badgeSeverity: rollup.badgeSeverity,
    breakdown: rollup.breakdown,
    reason: rollup.reason,
    driftTargets: rollup.driftTargets,
    rolloutHalted: rollup.warnings?.includes('rollout_halted'),
    lastApplied: rollup.lastApplied,
  }
  return {
    id: `sveltos/${kindName}/${profile.namespace}/${profile.name}`,
    mode: 'applications',
    tool: 'sveltos',
    kindName,
    kind: profile.kind,
    group: SVELTOS_CONFIG_GROUP,
    name: profile.name,
    namespace: profile.namespace,
    project: '',
    labels: profile.labels ?? {},
    sync: delivery.breakdown || delivery.badgeLabel,
    delivery,
    workloadHealth: (rollup.counts.healthEligibilityUnknown ?? 0) > 0 ? unknownSveltosWorkloadHealth : undefined,
    capabilities: {
      supportsPause: true,
      hasTargets: true,
      hasWorkloadHealth: false,
      hasSyncPolicy: false,
    },
    pauseIntent: profile.pauseAnnotationPresent,
    health: '',
    suspended: profile.paused,
    repository: (profile.source?.label || profile.source?.repositoryURL || '').trim(),
    targetRevision: profile.source.chartVersion ?? '',
    path: '',
    chart: profile.source.chartName ?? '',
    destination: profile.targetsNotEvaluated
      ? '—'
      : pluralize(targetTotal, 'cluster'),
    destinationNamespace: '',
    createdAt: profile.creationTimestamp ?? '',
    lastSync: delivery.lastApplied ?? '',
    autoSync: false,
    terminating: Boolean(profile.deletionTimestamp),
    terminationStartedAt: profile.deletionTimestamp || undefined,
    raw: profile,
  }
}

export function sveltosDeliveryCountForState(counts: SveltosDeliveryCounts | undefined, state: SveltosTargetState): number {
  if (!counts) return 0
  switch (state) {
    case 'failed': return counts.failed ?? 0
    case 'conflict': return counts.conflict ?? 0
    case 'wouldConflict': return counts.wouldConflict ?? 0
    case 'blocked': return counts.blocked ?? 0
    case 'provisioning': return counts.provisioning ?? 0
    case 'waiting': return counts.waiting ?? 0
    case 'previous': return counts.previous ?? 0
    case 'notStarted': return counts.notStarted ?? 0
    case 'unknown': return counts.unknown ?? 0
    case 'paused': return counts.paused ?? 0
    case 'dryRun': return counts.dryRun ?? 0
    case 'delivered': return counts.delivered ?? 0
  }
}

export function sveltosPauseLabel(pauseState: SveltosPauseState | undefined, reconciliationLabel?: string): string | undefined {
  if (reconciliationLabel) return reconciliationLabel
  switch (pauseState) {
    case 'paused':
      return 'Paused'
    case 'suspended':
      return 'Suspended'
    case 'pauseRequested':
      return 'Pause requested'
    case 'resumeRequested':
      return 'Resume requested'
    default:
      return undefined
  }
}

export function sveltosClusterKey(ref: Pick<SveltosClusterRef, 'group' | 'kind' | 'namespace' | 'name'>): string {
  return JSON.stringify([ref.group, ref.kind, ref.namespace, ref.name])
}

// A Cluster API Cluster and a SveltosCluster can share a namespace and name,
// so a CAPI target carries a prefix; a SveltosCluster keeps the plain form.
export function sveltosTargetParam(ref: Pick<SveltosClusterRef, 'kind' | 'namespace' | 'name'>): string {
  return `${ref.kind === 'Cluster' ? 'capi:' : ''}${ref.namespace}/${ref.name}`
}

// Server target key format expected by GET /api/sveltos/profiles/...?target= and POST /api/sveltos/overview.
export function sveltosTargetApiKey(ref: Pick<SveltosClusterRef, 'kind' | 'namespace' | 'name'>): string {
  return `${ref.kind === 'Cluster' ? 'capi' : 'sveltos'}/${ref.namespace}/${ref.name}`
}

export interface ParsedSveltosTargetParam {
  type: 'sveltos' | 'capi'
  group: string
  kind: 'SveltosCluster' | 'Cluster'
  namespace: string
  name: string
  param: string
  apiKey: string
}

const DNS_LABEL = /^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$/
const DNS_SUBDOMAIN = /^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$/

export function parseSveltosTargetParam(raw: string | null | undefined): ParsedSveltosTargetParam | undefined {
  const trimmed = raw?.trim()
  if (!trimmed) return undefined
  let type: 'sveltos' | 'capi' = 'sveltos'
  let rest = trimmed
  if (trimmed.startsWith('capi:')) {
    type = 'capi'
    rest = trimmed.slice('capi:'.length)
  } else {
    const slashParts = trimmed.split('/')
    if (slashParts.length === 3) {
      const prefix = slashParts[0].toLowerCase()
      if (prefix !== 'sveltos' && prefix !== 'capi') return undefined
      type = prefix
      rest = `${slashParts[1]}/${slashParts[2]}`
    }
  }
  const parts = rest.split('/')
  if (parts.length !== 2) return undefined
  const [namespace, name] = parts
  if (!DNS_LABEL.test(namespace) || !name || name.length > 253 || !DNS_SUBDOMAIN.test(name)) return undefined
  const kind = type === 'capi' ? 'Cluster' : 'SveltosCluster'
  const group = type === 'capi' ? SVELTOS_CAPI_GROUP : SVELTOS_CLUSTER_GROUP
  return {
    type,
    group,
    kind,
    namespace,
    name,
    param: sveltosTargetParam({ kind, namespace, name }),
    apiKey: sveltosTargetApiKey({ kind, namespace, name }),
  }
}

export function sveltosProfileApiPath(kind: string, namespace: string, name: string): string {
  const segment = kind.toLowerCase() === 'clusterprofile' || kind.toLowerCase() === 'clusterprofiles'
    ? 'clusterprofiles'
    : 'profiles'
  const ns = segment === 'clusterprofiles' ? '_' : namespace
  return `/sveltos/profiles/${encodeURIComponent(segment)}/${encodeURIComponent(ns)}/${encodeURIComponent(name)}`
}

export function sveltosClusterType(ref: Pick<SveltosClusterRef, 'kind'>): 'sveltos' | 'capi' {
  return ref.kind === 'Cluster' ? 'capi' : 'sveltos'
}

export function sveltosClusterApiPath(type: 'sveltos' | 'capi' | string, namespace: string, name: string): string {
  const segment = type.toLowerCase() === 'capi' ? 'capi' : 'sveltos'
  return `/sveltos/clusters/${encodeURIComponent(segment)}/${encodeURIComponent(namespace)}/${encodeURIComponent(name)}`
}

export function isSveltosClusterTarget(ref: Pick<SveltosClusterRef, 'group' | 'kind' | 'namespace' | 'name'>): boolean {
  return Boolean(ref.namespace && ref.name && (
    (ref.kind === 'SveltosCluster' && ref.group === SVELTOS_CLUSTER_GROUP) ||
    (ref.kind === 'Cluster' && ref.group === SVELTOS_CAPI_GROUP)
  ))
}

export function firstSveltosReasonLine(text: string | undefined, maxLength?: number): string | undefined {
  const line = text?.split('\n').find(part => part.trim())?.trim()
  if (!line || !maxLength || line.length <= maxLength) return line
  return `${line.slice(0, Math.max(1, maxLength - 1)).trimEnd()}…`
}

export function formatSveltosChartVersion(version: string | undefined): string | undefined {
  if (!version) return undefined
  return version.includes('{{') ? 'version set per cluster' : version
}

export function formatSveltosChartLabel(chart: SveltosHelmChartSummary): string {
  const repoPrefix = chart.repositoryName && chart.chartName && !chart.chartName.includes('/')
    ? `${chart.repositoryName}/${chart.chartName}`
    : chart.chartName || [chart.releaseNamespace, chart.releaseName].filter(Boolean).join('/')
  const version = formatSveltosChartVersion(chart.chartVersion)
  if (!version) return repoPrefix
  if (chart.chartVersion?.includes('{{')) {
    return repoPrefix ? `${repoPrefix} (${version})` : version
  }
  return [repoPrefix, version].filter(Boolean).join(' ')
}

export function formatSveltosCompactTargets(
  { specSummary: spec, envelopeTruncated }: Partial<Pick<SveltosProfileDetail, 'specSummary' | 'envelopeTruncated'>>,
): string | undefined {
  if (!spec) return undefined
  const selector = spec.clusterSelector
  const labels = Object.entries(selector?.matchLabels ?? {})
  const expressions = selector?.matchExpressions ?? []
  const total = (selector?.matchLabelsTotal ?? labels.length) + (selector?.matchExpressionsTotal ?? expressions.length)
  const shownLabels = labels.slice(0, 2)
  const shownExpressions = expressions.slice(0, 2 - shownLabels.length)
  const shown = shownLabels.length + shownExpressions.length
  const extra = total > shown ? ` +${total - shown}` : ''
  const selectorLabel = shown
    ? formatKubernetesLabelSelector({ matchLabels: Object.fromEntries(shownLabels), matchExpressions: shownExpressions }) + extra
    : total > 0 ? pluralize(total, 'selector rule') : undefined
  const refsTotal = spec.clusterRefsTotal ?? spec.clusterRefs?.length ?? 0
  const firstSet = spec.setRefs?.[0]
  const setsTotal = spec.setRefsTotal ?? spec.setRefs?.length ?? 0
  const setLabel = firstSet
    ? `Set: ${firstSet}${setsTotal > 1 ? ` +${setsTotal - 1}` : ''}`
    : setsTotal > 0 ? pluralize(setsTotal, 'set') : undefined
  const summary = [selectorLabel, refsTotal > 0 ? pluralize(refsTotal, 'cluster ref') : undefined, setLabel]
    .filter(Boolean).join(' · ')
  return summary || (envelopeTruncated?.some(section => section.startsWith('specSummary.clusterSelector.'))
    ? 'List shortened'
    : undefined)
}

export function sveltosSyncModeLabel(syncMode: string | undefined): string | undefined {
  switch (syncMode) {
    case 'Continuous':
      return 'Continuous'
    case 'ContinuousWithDriftDetection':
      return 'Continuous, with drift detection'
    case 'OneTime':
      return 'One-time'
    case 'DryRun':
      return 'Dry run'
    case 'LeavePolicies':
      return 'Leave policies'
    default:
      return syncMode || undefined
  }
}

export function sveltosStopMatchingBehaviorLabel(behavior: string | undefined): string {
  if (!behavior || behavior === 'WithdrawPolicies') return 'Remove deployed objects (default)'
  if (behavior === 'LeavePolicies') return 'Leave deployed objects in place'
  return behavior
}

export function sveltosCleanupBehaviorLabel(behavior: string | undefined): string | undefined {
  if (!behavior) return undefined
  if (behavior === 'LeavePolicies') return 'Leaving deployed objects in place (LeavePolicies)'
  if (behavior === 'WithdrawPolicies') return 'Removing what this profile deployed'
  return behavior
}

export function sveltosActiveCleanupBehaviorLabel(record: {
  state?: SveltosRowTargetState
  cleaning?: boolean
  stopMatchingBehavior?: string
}): string | undefined {
  if (!record.cleaning && record.state !== 'cleanup') return undefined
  if (record.state === 'dryRun' || record.state === 'wouldConflict') return undefined
  return sveltosCleanupBehaviorLabel(record.stopMatchingBehavior)
}

export interface SveltosClusterConnectionSummary {
  label: string
  severity: BadgeSeverity
  level: StatusTone
  known: boolean
}

export function sveltosClusterConnectionStatus(
  cluster: Pick<SveltosClusterDrawerFacts, 'ready' | 'disconnected' | 'connectionStatus' | 'failureMessage'> & {
    registered?: boolean
  },
): SveltosClusterConnectionSummary {
  if (cluster.registered === false) {
    return { label: 'Unknown', severity: 'neutral', level: 'unknown', known: false }
  }
  if (cluster.connectionStatus === 'Down') {
    return { label: 'Disconnected', severity: 'error', level: 'unhealthy', known: true }
  }
  if (cluster.ready === false || cluster.disconnected) {
    return { label: 'Not ready', severity: 'error', level: 'unhealthy', known: true }
  }
  if (cluster.ready === true) {
    return { label: 'Connected', severity: 'success', level: 'healthy', known: true }
  }
  if (cluster.failureMessage) {
    return { label: 'Failure reported', severity: 'warning', level: 'degraded', known: true }
  }
  return { label: 'Unknown', severity: 'neutral', level: 'unknown', known: false }
}

export function sveltosProfileGitOpsPath(
  kind: 'ClusterProfile' | 'Profile',
  namespace: string | undefined,
  name: string,
  target?: Pick<SveltosClusterRef, 'kind' | 'namespace' | 'name'>,
): string {
  const plural = kind === 'Profile' ? 'profiles' : 'clusterprofiles'
  const ns = kind === 'Profile' ? (namespace || '_') : '_'
  const params = new URLSearchParams({ apiGroup: SVELTOS_CONFIG_GROUP })
  if (target) params.set('target', sveltosTargetParam(target))
  return `/gitops/detail/${plural}/${encodeURIComponent(ns)}/${encodeURIComponent(name)}?${params}`
}

export function sveltosClusterGitOpsPath(
  ref: Pick<SveltosClusterRef, 'group' | 'kind' | 'namespace' | 'name'>,
): string {
  const plural = ref.kind === 'Cluster' ? 'clusters' : 'sveltosclusters'
  const group = ref.group || (ref.kind === 'Cluster' ? SVELTOS_CAPI_GROUP : SVELTOS_CLUSTER_GROUP)
  const params = new URLSearchParams({ apiGroup: group })
  return `/gitops/detail/${plural}/${encodeURIComponent(ref.namespace || '_')}/${encodeURIComponent(ref.name)}?${params}`
}

export function resolveSveltosDetailPath(detailTarget: SveltosDrawerDetailTarget): string {
  if (detailTarget.kind === 'ClusterProfile' || detailTarget.kind === 'Profile') {
    return sveltosProfileGitOpsPath(
      detailTarget.kind,
      detailTarget.namespace,
      detailTarget.name,
      detailTarget.target,
    )
  }
  return sveltosClusterGitOpsPath({
    group: detailTarget.group || (detailTarget.kind === 'Cluster' ? SVELTOS_CAPI_GROUP : SVELTOS_CLUSTER_GROUP),
    kind: detailTarget.kind,
    namespace: detailTarget.namespace ?? '',
    name: detailTarget.name,
  })
}

export interface SveltosHeaderLink {
  target: SveltosDrawerDetailTarget
  path: string
  label: string
}

/**
 * Resolves the Go-derived structured GitOps detail target from SveltosResourceFacts.
 */
export function sveltosHeaderLink(facts: SveltosResourceFacts | undefined): SveltosHeaderLink | null {
  const source =
    facts?.profile ??
    facts?.cluster ??
    facts?.summary ??
    facts?.report ??
    facts?.configuration
  if (!source?.detailTarget) return null
  return {
    target: source.detailTarget,
    path: resolveSveltosDetailPath(source.detailTarget),
    label: source.detailLabel || 'Open in GitOps',
  }
}

// The sentence after "Updates are failing on <clusters>." in a halted-rollout
// banner. An unknown waiting count says only that no slot is free.
export function sveltosRolloutWaitingSentence(waiting: number | undefined): string {
  if (!waiting) return 'The rollout has no free slots.'
  return `${pluralize(waiting, 'cluster')} ${waiting === 1 ? 'is' : 'are'} waiting for a rollout slot.`
}
