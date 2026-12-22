import type { GitOpsWorkloadHealth } from '../components/gitops/workload-health'
import type { BadgeSeverity } from '../components/ui/Badge'
import type { Relationships } from './core'
import type { ResourceCoverage } from './resource-coverage'

// Wire types mirroring pkg/sveltos/types.go.

export type SveltosTargetState =
  | 'failed'
  | 'conflict'
  | 'would_conflict'
  | 'blocked'
  | 'provisioning'
  | 'waiting'
  | 'not_started'
  | 'unknown'
  | 'paused'
  | 'dry_run'
  | 'delivered'
  | 'cleanup'

export type SveltosPauseState =
  | 'active'
  | 'paused'
  | 'pause_requested'
  | 'resume_requested'
  | 'suspended'

export type SveltosRolloutPosition = 'updated' | 'updating' | 'waiting'

export type SveltosDeliveryScope = 'all' | 'selected_targets'

export type SveltosDeliveryBucket =
  | 'failed'
  | 'warning'
  | 'progressing'
  | 'paused'
  | 'dry_run'
  | 'delivered'
  | 'no_targets'
  | 'unknown'

export type SveltosBadgeSeverity = Exclude<BadgeSeverity, 'alert'>

export type SveltosDeliveryCertainty = 'exact' | 'lower_bound' | 'unknown'

export interface SveltosDeliveryRollupCounts {
  total: number
  delivered?: number
  failed?: number
  conflict?: number
  waiting?: number
  provisioning?: number
  blocked?: number
  wouldConflict?: number
  dryRun?: number
  paused?: number
  cleanup?: number
  unread?: number
  awaitingStatus?: number
}

export interface SveltosDeliveryRollup {
  scope?: SveltosDeliveryScope
  bucket: SveltosDeliveryBucket
  state?: SveltosTargetState
  badgeLabel: string
  badgeSeverity: SveltosBadgeSeverity
  breakdown?: string
  reason?: string
  certainty: SveltosDeliveryCertainty
  counts: SveltosDeliveryRollupCounts
  driftTargets?: number
  rolloutHaltedBy?: SveltosRef[]
  lastAppliedTime?: string
}

export interface SveltosModeNoteInfo {
  code: string
  text: string
}

export type SveltosTargetMembership =
  | 'active'
  | 'cleanup'
  | 'removal_preview'
  | 'not_targeted'
  | 'unverified'

export interface SveltosPage<T> {
  items: T[]
  total: number
  nextCursor?: string
  reset?: boolean
}

export interface SveltosSelectedTarget {
  ref: SveltosRef
  membership: SveltosTargetMembership
  target?: SveltosTargetDetail
  cleanup?: SveltosTargetSummary
  removalPreview?: SveltosTargetDetail
}

export type SveltosManagerEvidence =
  | 'provisioned'
  | 'managing'
  | 'failed'
  | 'removing'
  | 'paused'
  | 'dry_run'
  | 'conflict'

export interface SveltosRef {
  group: string
  kind?: string
  namespace?: string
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
  count?: number
  kinds?: string[]
  label?: string
}

export interface SveltosDestinationIdentity {
  server?: string
  pathHash?: string
  caFingerprints?: string[]
  unresolvedReason?: 'pull_mode' | 'no_endpoint' | 'invalid_url' | 'secret_unreadable' | 'ambiguous_key'
}

export interface SveltosTargetSummary {
  conflictOwner?: SveltosRef & { kind: 'ClusterProfile' | 'Profile' }
  ref: SveltosRef
  state: SveltosTargetState
  cleaning?: boolean
  unmatched?: boolean
  recordedState?: SveltosTargetState
  stopMatchingBehavior?: string
  reason?: string
  rolloutPosition?: SveltosRolloutPosition
  hasDrift?: boolean
  driftReconciled?: boolean
  lastAppliedTime?: string
  summaryRef?: SveltosRef
  historical?: boolean
  helmTargets?: SveltosHelmTarget[]
}

export interface SveltosProfileRollout {
  haltedBy?: SveltosRef[]
  waitingTargets?: number
  totalTargets?: number
  partial?: boolean
}

export interface SveltosProfileSummary {
  kind: 'ClusterProfile' | 'Profile'
  namespace: string
  name: string
  uid: string
  resourceVersion?: string
  generation: number
  labels?: Record<string, string>
  creationTimestamp?: string
  deletionTimestamp?: string
  syncMode: string
  modeNote?: SveltosModeNoteInfo
  paused: boolean
  pauseAnnotationPresent: boolean
  pauseState: SveltosPauseState
  suspensionReason?: string
  reconciliationLabel?: string
  targetsNotEvaluated?: boolean
  tier?: number
  maxUpdate?: string
  dependsOn?: string[]
  source?: SveltosProfileSource
  delivery?: SveltosDeliveryRollup
  profileRollout?: SveltosProfileRollout
}

export type SveltosRegistrationState = 'unreadable' | 'not_registered' | 'unknown'

export interface SveltosRegistrationRow {
  ref: SveltosRef & { kind: 'SveltosCluster' | 'Cluster' }
  apiVersion?: string
  labels?: Record<string, string>
  registrationState?: SveltosRegistrationState
  ready?: boolean
  connectionStatus?: string
  reason?: string
  kubernetesVersion?: string
  paused?: boolean
  pullMode?: boolean
  agentLastReportTime?: string
  kubeconfigSecret?: string
  hasWorkloadIdentity?: boolean
  profileCount?: number
  profilesPartial?: boolean
  unevaluatedProfiles?: number
  delivery?: SveltosDeliveryRollup
  partial?: boolean
  destination?: SveltosDestinationIdentity
  /** Optional host-supplied workload health rollup for this managed cluster. */
  workloadHealth?: GitOpsWorkloadHealth
}

export interface SveltosClusterProfileRow {
  profile: SveltosRef & { kind: 'ClusterProfile' | 'Profile' }
  targetDelivery?: SveltosTargetSummary
  syncMode?: string
  paused?: boolean
  pauseState?: SveltosPauseState
  /** Optional host-supplied workload health for this profile on this cluster. */
  workloadHealth?: GitOpsWorkloadHealth
}

export type SveltosTargetingVerdict = 'match' | 'no_match' | 'unknown'

export type SveltosRecordedTargeting = 'match' | 'no_match' | 'not_evaluated'

export interface SveltosTargetingCheck {
  result: SveltosTargetingVerdict
  text: string
}

export interface SveltosTargetExplanation {
  ref: SveltosRef
  verdict: SveltosTargetingVerdict
  reason: string
  checks: SveltosPage<SveltosTargetingCheck>

  recorded: SveltosRecordedTargeting
  disagreement?: boolean
  targetDelivery?: SveltosTargetSummary
  profilePaused?: boolean
  summaryPaused?: boolean
  clusterPaused?: boolean
  disconnected?: boolean
}

export type SveltosAppliedState =
  | 'recorded'
  | 'no_configuration'
  | 'no_profile_group'
  | 'owner_mismatch'
  | 'unavailable'

export interface SveltosAppliedResource {
  ref: SveltosRef
  deploymentType?: string
  lastAppliedTime?: string
}

export interface SveltosAppliedChart {
  releaseName: string
  releaseNamespace?: string
  chartVersion?: string
  repositoryURL?: string
  lastAppliedTime?: string
}

export interface SveltosAppliedEvidence {
  profile?: SveltosRef & { kind: 'ClusterProfile' | 'Profile' }
  appliedState: SveltosAppliedState
  historical?: boolean
  resources?: SveltosPage<SveltosAppliedResource>
  charts?: SveltosPage<SveltosAppliedChart>
  unavailable?: string
}

export type SveltosPlanWithheldReason =
  | 'secret_object'
  | 'helm_values'
  | 'secret_source_profile'
  | 'owner_unresolved'

export type SveltosPlanPreviewState = 'error' | 'would_conflict' | 'changes' | 'other' | 'clean'

export interface SveltosPlanActionCounts {
  create: number
  update: number
  delete: number
  conflict: number
  error: number
  other: number
}

export type SveltosPlanEntryCategory = 'resource' | 'helm_release'

export type SveltosPlanWithheldContent = 'diff' | 'message'

export interface SveltosPlanEntryRef {
  group: string
  kind?: string
  namespace?: string
  name?: string
  releaseName?: string
  releaseNamespace?: string
}

export interface SveltosPlanEntry {
  source: string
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
  detail?: SveltosPlanDetailLevel
  previewState?: SveltosPlanPreviewState
  summary?: string
  actionCounts?: SveltosPlanActionCounts
  removalPreviewPending?: boolean
  pending?: string[]
  failed?: string[]
  entries?: SveltosPage<SveltosPlanEntry>

  entriesExcludedNoAction?: number
  withheldReasons?: SveltosPlanWithheldReason[]
  truncated?: boolean
  unavailable?: string
}

export interface SveltosPlanGroup extends SveltosPlan {
  targets: SveltosPage<SveltosRef>

}

export interface SveltosClusterDetail {
  context: string
  registration: SveltosRegistrationRow
  profiles: SveltosPage<SveltosClusterProfileRow>
  applied?: SveltosPage<SveltosAppliedEvidence>
  appliedState?: SveltosAppliedState
  envelopeTruncated?: string[]
  partial?: boolean
  coverage: Record<string, ResourceCoverage>
}

export interface SveltosOverviewCounts {
  clusterProfiles: number
  profiles: number
}

export interface SveltosOverview {
  context: string
  partial?: boolean
  destinationsDisabled?: boolean
  counts?: SveltosOverviewCounts
  profiles?: SveltosPage<SveltosProfileSummary>
  profilesPartial?: boolean

  registrations?: SveltosPage<SveltosRegistrationRow>
  registrationsPartial?: boolean

  coverage: Record<string, ResourceCoverage>
}

export interface SveltosLabelSelectorRequirement {
  key: string
  operator: string
  values?: SveltosPage<string>
}

export interface SveltosLabelMatch {
  key: string
  value: string
}

export interface SveltosLabelSelector {
  matchLabels?: SveltosPage<SveltosLabelMatch>

  matchExpressions?: SveltosPage<SveltosLabelSelectorRequirement>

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
  clusterRefs?: SveltosPage<SveltosRef>

  setRefs?: SveltosPage<string>

  helmCharts?: SveltosPage<SveltosHelmChartSummary>

  policyRefs?: SveltosPage<SveltosPolicyRefSummary>

  kustomizationRefs?: SveltosPage<SveltosKustomizationRefSummary>

  stopMatchingBehavior?: string
}

export interface SveltosDriftResourceRef {
  group: string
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
  failureMessage?: string
  failureReason?: string
  consecutiveFailures?: number
  lastAppliedTime?: string
  lastAttemptTime?: string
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
  kind: string
  namespace?: string
  name: string
  change?: string
  detail?: string
}

/** Changes Sveltos recorded as waiting on a paused delivery. Absence does not mean nothing waits. */
export interface SveltosPendingFeature {
  featureID?: string
  reason?: string
  message?: string
  items: SveltosPage<SveltosPendingItem>
  itemsTruncated?: boolean
}

interface SveltosTargetDiagnostics {
  modeNote?: SveltosModeNoteInfo
  dependencies?: string
  features: SveltosFeatureDetail[]
  helmReleases?: SveltosHelmReleaseDetail[]
  pendingFeatures?: SveltosPendingFeature[]
}

export interface SveltosTargetDetail extends SveltosTargetSummary, SveltosTargetDiagnostics {
  summaryPaused?: boolean
  summarySuspension?: string
  clusterPausedReason?: string
  profileFailure?: string
  profileFailureIsOptimisticLockConflict?: boolean
  summaryFailure?: string
  summaryFailureIsOptimisticLockConflict?: boolean
  dependencyBlockers?: string[]
  applied?: SveltosAppliedEvidence
  plan?: SveltosPlan
  truncated?: boolean
}

export interface SveltosProfileDetail extends SveltosProfileSummary {
  context: string
  delivery: SveltosDeliveryRollup
  stateCounts?: Partial<Record<SveltosTargetState, number>>
  hasClusterPausedTarget?: boolean
  hasNonRetriableFailure?: boolean
  annotations?: Record<string, string>
  relationships?: Relationships
  specSummary: SveltosSpecSummary
  envelopeTruncated?: string[]
  targets: SveltosPage<SveltosTargetDetail>
  selectedTarget?: SveltosSelectedTarget
  cleanup: SveltosPage<SveltosTargetSummary>
  removalPreviews: Pick<SveltosPage<SveltosTargetDetail>, 'items' | 'total'>
  partial?: boolean

  coverage: Record<string, ResourceCoverage>
}

export interface SveltosProfilePlan {
  planOverview: SveltosPage<SveltosPlanGroup>
  planUnavailableCount?: number
  evidenceTruncated?: boolean
  partial?: boolean
  coverage: SveltosProfileDetail['coverage']
}

export interface SveltosProfileTargeting {
  explanation: SveltosTargetExplanation
  coverage: SveltosProfileDetail['coverage']
}

export interface SveltosProfileCandidates {
  items: SveltosRef[]
  total: number
  coverage: SveltosProfileDetail['coverage']
}

export interface SveltosPauseOutcome {
  outcome: 'applied' | 'already_in_desired_state'
  pauseAnnotationPresent: boolean
  pauseState: SveltosPauseState
}

export interface SveltosProfileDrawerFacts extends SveltosProfileSummary {
  matchingCount: number
  specSummary: SveltosSpecSummary
}

export interface SveltosSummaryDrawerFacts extends SveltosTargetDiagnostics {
  ownerProfile?: SveltosRef
  target?: SveltosRef
  state?: SveltosTargetState
  cleaning?: boolean
  paused: boolean
  suspensionReason?: string
  stopMatchingBehavior?: string
  failureMessage?: string
  isOptimisticLockConflict?: boolean
}

export interface SveltosReportDrawerFacts {
  ownerProfile?: SveltosRef
  target?: SveltosRef
  plan?: SveltosPlan
}

export interface SveltosConfigurationDrawerFacts {
  target?: SveltosRef
  hasStatus?: boolean
  groups?: SveltosPage<SveltosAppliedEvidence>
}

export interface SveltosResourceFacts {
  profile?: SveltosProfileDrawerFacts
  summary?: SveltosSummaryDrawerFacts
  cluster?: SveltosRegistrationRow
  report?: SveltosReportDrawerFacts
  configuration?: SveltosConfigurationDrawerFacts
}

export interface SveltosDetailRouteTarget {
  kind: 'ClusterProfile' | 'Profile' | 'SveltosCluster' | 'Cluster'
  group: string
  namespace?: string
  name: string
  target?: string
  tab?: 'config'
}
