import type { Relationships } from '../../types/core'
import type { ResourceCoverage } from '../../types/resource-coverage'
import type { GitOpsWorkloadHealth } from './workload-health'
import type { BadgeSeverity } from '../ui/Badge'
import type { StatusTone } from '../ui/status-tone'
import { pluralize } from '../../utils/pluralize'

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
  | 'not-started'
  | 'unknown'
  | 'paused'
  | 'dry-run'
  | 'delivered'

export type SveltosRowTargetState = SveltosTargetState | 'cleanup'

export type SveltosPauseState =
  | 'active'
  | 'paused'
  | 'pause-requested'
  | 'resume-requested'
  | 'suspended'

export type SveltosRolloutPosition = 'current' | 'previous' | 'waiting'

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

export interface SveltosDestinationIdentity {
  server?: string
  pathHash?: string
  caFingerprints?: string[]
  identitySource?: string
  unresolvedReason?: string
}

export interface SveltosHubMatch {
  clusterId?: string
  clusterName?: string
  match: string
  reason: string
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
  cleaning?: boolean
  unmatched?: boolean
  reason?: string
  rolloutPosition?: SveltosRolloutPosition
  rolloutPositionUnverified?: boolean
  hasDrift?: boolean
  driftReconciled?: boolean
  lastApplied?: string
  summaryRef?: SveltosObjectRef
  helmTargets?: SveltosHelmTarget[]
  hubMatch?: SveltosHubMatch
}

export interface SveltosScopedProfileView {
  deliveryLabel: string
  reason?: string
  worst?: SveltosTargetState
  boardState?: SveltosTargetState
  attention?: number
  cleanupCount?: number
  lastApplied?: string
  destination: string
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
  modeNote?: string
  paused: boolean
  pauseAnnotationPresent: boolean
  pauseState: SveltosPauseState
  reconciliationLabel?: string
  targetsNotEvaluated?: boolean
  tier?: number
  maxUpdate?: string
  dependsOn?: string[]
  source: SveltosProfileSource
  worst?: SveltosTargetState
  boardState?: SveltosTargetState
  deliveryLabel: string
  partial?: boolean
  counts: SveltosDeliveryCounts
  rolloutHaltedBy?: SveltosClusterRef[]
  driftTargets?: number
  hasDrift?: boolean
  lastApplied?: string
  targetCount: number
  problemTargets?: SveltosTargetSummary[]
  problemTargetsTruncated?: boolean
  projectedTargets?: SveltosTargetSummary[]
  scoped?: SveltosScopedProfileView
}

export type SveltosRegistrationState = 'unreadable' | 'not-registered' | 'unknown'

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
  profilesPartial?: boolean
  unevaluatedProfiles?: number
  counts?: SveltosDeliveryCounts
  deliveryLabel?: string
  hasDeliveryProblem?: boolean
  partial?: boolean
  destination?: SveltosDestinationIdentity
  hubMatch?: SveltosHubMatch
  /** Optional host-supplied workload health rollup for this managed cluster. */
  workloadHealth?: GitOpsWorkloadHealth
}

export interface SveltosClusterProfileTargeting {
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
  rolloutPositionUnverified?: boolean
  hasDrift?: boolean
  driftReconciled?: boolean
  lastApplied?: string
  summaryRef?: SveltosObjectRef
  explanation?: SveltosTargetExplanation
}

export type SveltosTargetingVerdict = 'match' | 'no-match' | 'unknown'

export type SveltosRecordedTargeting = 'match' | 'no-match' | 'not-evaluated'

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
  resources?: SveltosAppliedResource[]
  charts?: SveltosAppliedChart[]
  resourcesTotal?: number
  chartsTotal?: number
  truncated?: boolean
  unavailable?: string
  unavailableCode?: string
}

export interface SveltosPlanEntry {
  source: string
  action: string
  group?: string
  kind: string
  namespace?: string
  name: string
  version?: string
  diff?: string
  diffTruncated?: boolean
  note?: string
  withheld?: 'secret' | 'values' | 'secretSource'
}

export type SveltosPlanDetailLevel = 'structure' | 'full'

export interface SveltosPlan {
  detail?: SveltosPlanDetailLevel
  hash?: string
  summary: string
  pending?: string[]
  entries?: SveltosPlanEntry[]
  entriesTotal?: number
  changes?: number
  previous?: boolean
  mayPredateProfile?: boolean
  failed?: string[]
  hasWithheld?: boolean
  truncated?: boolean
}

export interface SveltosPlanEvidence extends SveltosPlan {
  unavailable?: string
}

export interface SveltosPlanGroup extends SveltosPlan {
  targets: SveltosClusterRef[]
  targetsTotal?: number
}

export interface SveltosClusterDetail {
  context: string
  registration: SveltosRegistrationOverview
  profiles: SveltosClusterProfileTargeting[]
  profilesTotal: number
  profilesTruncated?: boolean
  nonTargeting?: SveltosNonTargetingProfile[]
  nonTargetingTotal?: number
  offset?: number
  limit?: number
  nextOffset?: number
  hasMore?: boolean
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
  installed: boolean
  truncated: boolean
  registrationsTruncated?: boolean
  partial?: boolean
  destinationsDisabled?: boolean
  totalProfiles?: number
  totalRegistrations?: number
  counts: SveltosOverviewCounts
  profiles?: SveltosProfileOverview[]
  registrations?: SveltosRegistrationOverview[]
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
  modeNote?: string
  stopMatchingBehavior?: string
  profileFailure?: string
  summaryFailure?: string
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
  hubMatch?: SveltosHubMatch
}

export interface SveltosProfileDetail extends SveltosProfileOverview {
  context: string
  hasClusterPausedTarget?: boolean
  hasNonRetriableFailure?: boolean
  annotations?: Record<string, string>
  ownerReferences?: SveltosOwnerRef[]
  relationships?: Relationships
  specSummary: SveltosSpecSummary
  envelopeTruncated?: string[]
  targets: SveltosTargetDetail[]
  targetsTotal: number
  offset: number
  limit: number
  nextOffset?: number
  hasMore: boolean
  pinnedTarget?: SveltosTargetDetail
  pinnedTargetMissing?: boolean
  cleanup: SveltosCleanupRecord[]
  cleanupTotal?: number
  cleanupTruncated?: boolean
  pinnedCleanup?: SveltosCleanupRecord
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

export interface SveltosProfileDrawerFacts {
  matchingCount: number
  targetsNotEvaluated?: boolean
  syncMode: string
  modeNote?: string
  paused: boolean
  pauseAnnotationPresent: boolean
  pauseState: SveltosPauseState
  reconciliationLabel?: string
  specSummary: SveltosSpecSummary
  maxUpdate?: string
  tier?: number
  dependsOn?: string[]
}

export interface SveltosSummaryDrawerFacts {
  target?: SveltosClusterRef
  state?: SveltosRowTargetState
  stateLabel?: string
  cleaning?: boolean
  paused: boolean
  suspensionReason?: string
  modeNote?: string
  stopMatchingBehavior?: string
  failureMessage?: string
  dependencies?: string
  features: SveltosFeatureDetail[]
  pendingFeatures?: SveltosPendingFeature[]
  helmReleases?: SveltosHelmReleaseDetail[]
}

export interface SveltosProfileDeliveryTarget {
  ref: SveltosClusterRef
  state: SveltosRowTargetState
  cleaning?: boolean
  stopMatchingBehavior?: string
  reason?: string
}

export interface SveltosProfileDeliverySummary {
  counts: SveltosDeliveryCounts
  worst?: SveltosTargetState
  boardState?: SveltosTargetState
  deliveryLabel?: string
  partial?: boolean
  rolloutHalted?: boolean
  rolloutHaltedBy?: SveltosClusterRef[]
  targetsTotal: number
  targets: SveltosProfileDeliveryTarget[]
  refreshError?: string
}

export interface SveltosClusterDrawerFacts {
  ready?: boolean
  disconnected: boolean
  connectionStatus?: string
  failureMessage?: string
  kubernetesVersion?: string
  paused: boolean
  pullMode: boolean
  agentLastReportTime?: string
  kubeconfigSecret?: string
}

export interface SveltosReportDrawerFacts {
  detail?: SveltosPlanDetailLevel
}

export interface SveltosResourceFacts {
  profile?: SveltosProfileDrawerFacts
  delivery?: SveltosProfileDeliverySummary
  deliveryError?: string
  summary?: SveltosSummaryDrawerFacts
  cluster?: SveltosClusterDrawerFacts
  report?: SveltosReportDrawerFacts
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
  'not-started',
  'unknown',
  'paused',
  'dry-run',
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
  'not-started': 'Not started',
  unknown: 'Unknown',
  paused: 'Paused',
  'dry-run': 'Dry run',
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
  'not-started': { badge: 'neutral', dot: 'unknown' },
  unknown: { badge: 'neutral', dot: 'unknown' },
  paused: { badge: 'info', dot: 'neutral' },
  'dry-run': { badge: 'neutral', dot: 'unknown' },
  delivered: { badge: 'success', dot: 'healthy' },
  cleanup: { badge: 'warning', dot: 'degraded' },
}

export function isSveltosProfileKind(kind: string, group: string | undefined): boolean {
  return group === SVELTOS_CONFIG_GROUP && (kind === 'clusterprofiles' || kind === 'profiles')
}

export function sveltosSyncBucket(
  state: SveltosTargetState | undefined,
  options?: { paused?: boolean; noTargets?: boolean },
): string {
  if (state && SVELTOS_STATE_TONE[state]?.dot === 'unhealthy') {
    return 'Failed'
  }
  switch (state) {
    case 'blocked':
      return 'OutOfSync'
    case 'provisioning':
    case 'waiting':
    case 'previous':
    case 'not-started':
      return 'Reconciling'
    case 'delivered':
      return 'Synced'
    case 'wouldConflict':
    case 'dry-run':
      return 'DryRun'
    case 'paused':
      return 'Paused'
    default:
      if (options?.paused) return 'Paused'
      if (options?.noTargets) return 'NoTargets'
      return 'Unknown'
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
    case 'not-started': return counts.notStarted ?? 0
    case 'unknown': return counts.unknown ?? 0
    case 'paused': return counts.paused ?? 0
    case 'dry-run': return counts.dryRun ?? 0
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
    case 'pause-requested':
      return 'Pause requested'
    case 'resume-requested':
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

// Server query format expected by GET /api/sveltos/profiles/...?target= and /overview?targets=.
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

export function isSveltosOptimisticLockConflict(message: string | undefined): boolean {
  if (!message) return false
  return /clustersummaries/i.test(message) && /the object has been modified/i.test(message)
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

export function formatSveltosDeploysSummary(
  specSummary: SveltosSpecSummary | undefined,
  source?: SveltosProfileSource,
): string | undefined {
  const charts = specSummary?.helmCharts ?? []
  const chartsTotal = specSummary?.helmChartsTotal ?? charts.length
  const policyRefs = specSummary?.policyRefs ?? []
  const policyTotal = specSummary?.policyRefsTotal ?? policyRefs.length
  const kustomizeRefs = specSummary?.kustomizationRefs ?? []
  const kustomizeTotal = specSummary?.kustomizationRefsTotal ?? kustomizeRefs.length

  const totalItems = chartsTotal + policyTotal + kustomizeTotal
  if (totalItems === 0) {
    return source?.label || undefined
  }

  if (chartsTotal > 0) {
    const first = charts[0] ? formatSveltosChartLabel(charts[0]) : ''
    const head = first ? `chart ${first}` : `${chartsTotal} Helm ${chartsTotal === 1 ? 'chart' : 'charts'}`
    const rest = totalItems - (first ? 1 : chartsTotal)
    return rest > 0 ? `${head} +${rest}` : head
  }
  if (policyTotal > 0) {
    const head = `${policyTotal} ConfigMap/Secret ${policyTotal === 1 ? 'ref' : 'refs'}`
    const rest = kustomizeTotal
    return rest > 0 ? `${head} +${rest}` : head
  }
  return `${kustomizeTotal} Kustomize ${kustomizeTotal === 1 ? 'source' : 'sources'}`
}

export function formatSveltosCompactTargets(specSummary: SveltosSpecSummary | undefined): string | undefined {
  if (!specSummary) return undefined
  const parts: string[] = []
  const selector = specSummary.clusterSelector
  if (selector) {
    const entries: string[] = []
    for (const [k, v] of Object.entries(selector.matchLabels ?? {})) {
      entries.push(`${k}=${v}`)
    }
    for (const expr of selector.matchExpressions ?? []) {
      const vals = expr.values?.length ? ` [${expr.values.join(', ')}]` : ''
      entries.push(`${expr.key} ${expr.operator}${vals}`)
    }
    const total = (selector.matchLabelsTotal ?? Object.keys(selector.matchLabels ?? {}).length) +
      (selector.matchExpressionsTotal ?? (selector.matchExpressions ?? []).length)
    if (entries.length > 0) {
      const shown = entries.slice(0, 2)
      const extra = Math.max(0, total - shown.length)
      parts.push(extra > 0 ? `${shown.join(', ')} +${extra}` : shown.join(', '))
    } else if (total > 0) {
      parts.push(`${total} selector ${total === 1 ? 'rule' : 'rules'}`)
    }
  }
  const refsTotal = specSummary.clusterRefsTotal ?? specSummary.clusterRefs?.length ?? 0
  if (refsTotal > 0) {
    parts.push(`${refsTotal} cluster ${refsTotal === 1 ? 'ref' : 'refs'}`)
  }
  const sets = specSummary.setRefs ?? []
  const setsTotal = specSummary.setRefsTotal ?? sets.length
  if (setsTotal > 0) {
    const head = sets[0] ? `Set: ${sets[0]}` : `${setsTotal} ${setsTotal === 1 ? 'set' : 'sets'}`
    const extra = sets[0] ? Math.max(0, setsTotal - 1) : 0
    parts.push(extra > 0 ? `${head} +${extra}` : head)
  }
  return parts.length > 0 ? parts.join(' · ') : undefined
}

export interface SveltosDeliveryCertainty {
  hasUnreadTargets: boolean
  deliveryUnknown: boolean
  boundCount: (n: number) => string
}

// Decides delivery certainty from the delivery evaluator's own outputs (counts
// and deliveryLabel) rather than the envelope-wide partial flag, which can be
// true for namespace-scoped reads or secondary read gaps even when every
// matched target was read.
export function sveltosDeliveryCertainty(options: {
  counts: Pick<SveltosDeliveryCounts, 'total' | 'delivered' | 'unknown'>
  deliveryLabel?: string
  targetsNotEvaluated?: boolean
  dryRun?: boolean
}): SveltosDeliveryCertainty {
  const total = options.counts.total
  const delivered = options.counts.delivered ?? 0
  const unknownCount = options.counts.unknown ?? 0
  const label = options.deliveryLabel ?? ''
  const labelIndicatesPartial = label.startsWith('Delivery count unknown') || label.includes('≥')
  const hasUnreadTargets = unknownCount > 0 || labelIndicatesPartial
  const deliveryUnknown =
    !options.targetsNotEvaluated &&
    !options.dryRun &&
    total > 0 &&
    ((hasUnreadTargets && delivered === 0) || unknownCount === total)
  const boundCount = (n: number) => (hasUnreadTargets && n < total ? `≥${n}` : String(n))
  return { hasUnreadTargets, deliveryUnknown, boundCount }
}

export function sveltosWorstDeliveryState(
  counts: SveltosDeliveryCounts | undefined,
): { state: SveltosTargetState; count: number } | undefined {
  if (!counts) return undefined
  for (const state of SVELTOS_STATE_ORDER) {
    const count = sveltosDeliveryCountForState(counts, state)
    if (count > 0) return { state, count }
  }
  return undefined
}

export interface SveltosClusterDeliverySummary {
  worstState?: SveltosTargetState
  value: string
  subtitle?: string
}

export function sveltosClusterDeliverySummary(options: {
  counts?: SveltosDeliveryCounts
  incomplete?: boolean
  profilesPartial?: boolean
}): SveltosClusterDeliverySummary {
  const { counts, incomplete = false, profilesPartial = false } = options
  if (!counts || counts.total === 0) {
    return {
      value: incomplete ? 'Unknown' : '—',
      subtitle: incomplete ? 'Partial coverage' : undefined,
    }
  }
  const worst = sveltosWorstDeliveryState(counts)
  const dryRunCount = counts.dryRun ?? 0
  const wouldConflictCount = counts.wouldConflict ?? 0
  const dryRunTotal = dryRunCount + wouldConflictCount
  const cleanupCount = counts.cleanup ?? 0
  const deliverableTotal = Math.max(0, counts.total - dryRunTotal - cleanupCount)
  const delivered = counts.delivered ?? 0
  const unknownCount = counts.unknown ?? 0
  const prefix = incomplete ? '≥' : ''

  const notCountedParts: string[] = []
  if (dryRunTotal > 0) {
    notCountedParts.push(
      wouldConflictCount > 0
        ? `${prefix}${dryRunTotal} dry run (${prefix}${wouldConflictCount} would conflict)`
        : `${prefix}${dryRunTotal} dry run`,
    )
  }
  if (cleanupCount > 0) notCountedParts.push(`${prefix}${cleanupCount} cleaning up`)

  const subtitleParts: string[] = []
  if (notCountedParts.length > 0) subtitleParts.push(`Not counted: ${notCountedParts.join(' · ')}`)

  if (deliverableTotal === 0) {
    if (dryRunTotal > 0) {
      const onlyNotes = [
        wouldConflictCount > 0 && `${prefix}${wouldConflictCount} would conflict`,
        cleanupCount > 0 && `${prefix}${cleanupCount} cleaning up`,
        incomplete && 'Partial coverage',
      ].filter(Boolean) as string[]
      return {
        worstState: worst?.state,
        value: `${prefix}${dryRunTotal} dry run`,
        subtitle: onlyNotes.length > 0 ? onlyNotes.join(' · ') : 'Nothing applied',
      }
    }
    return {
      worstState: worst?.state,
      value: `${prefix}${cleanupCount} cleaning up`,
      subtitle: incomplete ? 'Partial coverage' : undefined,
    }
  }

  const { deliveryUnknown, hasUnreadTargets } = sveltosDeliveryCertainty({
    counts: { total: deliverableTotal, delivered, unknown: unknownCount },
    deliveryLabel: incomplete ? '≥' : undefined,
  })

  if (unknownCount > 0) {
    subtitleParts.push(`${unknownCount} ${unknownCount === 1 ? 'profile' : 'profiles'} unreadable`)
  } else if (incomplete) {
    subtitleParts.push('Partial coverage')
  }

  let value: string
  if (deliveryUnknown) {
    value = 'Delivery unknown'
  } else if (profilesPartial) {
    value = `≥${delivered} of ≥${deliverableTotal} delivered`
  } else if (hasUnreadTargets) {
    value = `${delivered < deliverableTotal ? '≥' : ''}${delivered} of ${deliverableTotal} delivered`
  } else {
    value = `${delivered} of ${deliverableTotal} delivered`
  }

  return {
    worstState: worst?.state,
    value,
    subtitle: subtitleParts.length > 0 ? subtitleParts.join(' · ') : undefined,
  }
}

export function stripSveltosPlanSummaryNotes(summary: string): {
  summary: string
  hadPredateNote: boolean
  hadPreviousNote: boolean
  hadPartialNote: boolean
} {
  const parts = summary.split(' · ').map(part => part.trim()).filter(Boolean)
  let hadPredateNote = false
  let hadPreviousNote = false
  let hadPartialNote = false
  const kept: string[] = []
  for (const part of parts) {
    if (part === 'Plan may predate the latest profile change') {
      hadPredateNote = true
    } else if (part === 'Computed for the previous profile spec') {
      hadPreviousNote = true
    } else if (/^Plan may be partial\b/.test(part)) {
      hadPartialNote = true
    } else {
      kept.push(part)
    }
  }
  return {
    summary: kept.join(' · ') || summary,
    hadPredateNote,
    hadPreviousNote,
    hadPartialNote,
  }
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
  if (record.state === 'dry-run' || record.state === 'wouldConflict') return undefined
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

const REFERENCED_CM_SECRET_RE = /^(\d+)\s+referenced\s+(ConfigMaps?\/Secrets?)$/i

export function formatSveltosSourceLabel(source: SveltosProfileSource | undefined): string {
  if (!source) return ''
  const raw = (source.label || source.repositoryURL || '').trim()
  if (raw) {
    const match = REFERENCED_CM_SECRET_RE.exec(raw)
    if (match) return `${match[1]} ${match[2]}`
    return raw
  }
  if (source.referencedCount && source.referencedCount > 0) {
    return source.referencedCount === 1
      ? '1 ConfigMap/Secret'
      : `${source.referencedCount} ConfigMaps/Secrets`
  }
  return ''
}

export interface SveltosProfileSyncDisplay {
  badgeLabel: string
  badgeSeverity: BadgeSeverity
  breakdown?: string
}

export function sveltosProfileSyncDisplay(options: {
  state?: SveltosTargetState
  deliveryLabel: string
  paused?: boolean
  noTargets?: boolean
}): SveltosProfileSyncDisplay {
  const raw = options.deliveryLabel.trim()
  let badgeLabel: string
  let badgeSeverity: BadgeSeverity
  if (options.state) {
    badgeLabel = SVELTOS_STATE_LABEL[options.state]
    badgeSeverity = SVELTOS_STATE_TONE[options.state].badge
  } else if (options.paused) {
    badgeLabel = SVELTOS_STATE_LABEL.paused
    badgeSeverity = SVELTOS_STATE_TONE.paused.badge
  } else if (options.noTargets) {
    badgeLabel = 'No targets'
    badgeSeverity = 'neutral'
  } else if (raw === 'Cleaning up') {
    badgeLabel = SVELTOS_STATE_LABEL.cleanup
    badgeSeverity = SVELTOS_STATE_TONE.cleanup.badge
  } else {
    badgeLabel = SVELTOS_STATE_LABEL.unknown
    badgeSeverity = SVELTOS_STATE_TONE.unknown.badge
  }

  let breakdown: string | undefined
  if (raw && raw.toLowerCase() !== badgeLabel.toLowerCase() && !(badgeLabel === SVELTOS_STATE_LABEL.cleanup && raw === 'Cleaning up')) {
    const prefix = `${badgeLabel} · `
    if (raw.toLowerCase().startsWith(prefix.toLowerCase())) {
      const rest = raw.slice(prefix.length).trim()
      breakdown = rest ? rest.charAt(0).toUpperCase() + rest.slice(1) : undefined
    } else {
      breakdown = raw
    }
  }
  return { badgeLabel, badgeSeverity, breakdown }
}

export interface SveltosDeliverySegment {
  state: SveltosRowTargetState
  count: number
  text: string
  severity: BadgeSeverity
}

export function sveltosClusterDeliverySegments(
  row: Pick<SveltosRegistrationOverview, 'counts' | 'partial' | 'profilesPartial'>,
): SveltosDeliverySegment[] {
  const counts = row.counts
  if (!counts) return []
  const incomplete = Boolean(row.partial || row.profilesPartial)
  const segments: SveltosDeliverySegment[] = []
  const push = (state: SveltosRowTargetState, count: number) => {
    if (count <= 0) return
    const prefix = incomplete && state !== 'unknown' ? '≥' : ''
    const label = state === 'cleanup' ? 'cleaning up' : SVELTOS_STATE_LABEL[state].toLowerCase()
    segments.push({
      state,
      count,
      text: `${prefix}${count} ${label}`,
      severity: SVELTOS_STATE_TONE[state].badge,
    })
  }
  for (const state of SVELTOS_STATE_ORDER) {
    push(state, sveltosDeliveryCountForState(counts, state))
  }
  push('cleanup', counts.cleanup ?? 0)
  return segments
}

export function sveltosClusterProfilesTooltip(
  row: Pick<SveltosRegistrationOverview, 'profileCount' | 'profilesPartial' | 'unevaluatedProfiles'>,
): string | undefined {
  const parts: string[] = []
  const unevaluated = row.unevaluatedProfiles ?? 0
  if (unevaluated > 0) {
    parts.push(
      unevaluated === 1
        ? "1 paused profile's targets were not evaluated"
        : `${unevaluated} paused profiles' targets were not evaluated`,
    )
  }
  if (row.profilesPartial) {
    parts.push("Radar couldn't read all ClusterProfiles or Profiles")
  }
  if (parts.length === 0) return undefined
  const suffix = (row.profileCount ?? 0) > 0
    ? ' — actual count may be higher.'
    : ' — targeting could not be fully determined.'
  return `${parts.join('; ')}${suffix}`
}


function sveltosApiGroup(apiVersion: unknown): string {
  if (typeof apiVersion !== 'string') return ''
  const slash = apiVersion.indexOf('/')
  return slash < 0 ? '' : apiVersion.slice(0, slash)
}

export interface SveltosProfileIdentity {
  kind: 'ClusterProfile' | 'Profile'
  namespace: string
  name: string
}

/** The profile that owns a Sveltos per-cluster record (ClusterSummary, ClusterReport, …). */
export function sveltosOwnerProfile(data: any): SveltosProfileIdentity | undefined {
  const owners: any[] = Array.isArray(data?.metadata?.ownerReferences) ? data.metadata.ownerReferences : []
  for (const owner of owners) {
    if (!owner?.name) continue
    if (sveltosApiGroup(owner.apiVersion) !== SVELTOS_CONFIG_GROUP) continue
    if (owner.kind === 'ClusterProfile') return { kind: 'ClusterProfile', namespace: '', name: owner.name }
    if (owner.kind === 'Profile') return { kind: 'Profile', namespace: data?.metadata?.namespace ?? '', name: owner.name }
  }
  const labels = data?.metadata?.labels ?? {}
  const clusterProfile = labels['projectsveltos.io/cluster-profile-name']
  if (typeof clusterProfile === 'string' && clusterProfile) return { kind: 'ClusterProfile', namespace: '', name: clusterProfile }
  const profile = labels['projectsveltos.io/profile-name']
  if (typeof profile === 'string' && profile) return { kind: 'Profile', namespace: data?.metadata?.namespace ?? '', name: profile }
  return undefined
}

/** A cluster reference from Sveltos' cluster-type marker (`Sveltos` or `Capi`). */
export function sveltosClusterRefFromType(
  namespace: string | undefined,
  name: string | undefined,
  clusterType: string | undefined,
): SveltosClusterRef | undefined {
  if (!namespace || !name) return undefined
  if (clusterType === 'Capi') return { group: SVELTOS_CAPI_GROUP, kind: 'Cluster', namespace, name }
  if (clusterType === 'Sveltos') return { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace, name }
  return undefined
}

export interface SveltosHeaderLink {
  path: string
  label: string
}

/**
 * Where a Sveltos object's drawer header links to in the GitOps view: a
 * registration or applied record opens its managed cluster, a per-cluster
 * delivery record or dry-run report opens its profile pinned to that cluster.
 */
export function sveltosHeaderLink(resource: any): SveltosHeaderLink | null {
  const kind = resource?.kind
  const group = sveltosApiGroup(resource?.apiVersion)
  const namespace = resource?.metadata?.namespace ?? ''
  const name = resource?.metadata?.name ?? ''
  if (!kind || !name) return null
  if (group === SVELTOS_CLUSTER_GROUP && kind === 'SveltosCluster') {
    return {
      path: sveltosClusterGitOpsPath({ group, kind, namespace, name }),
      label: 'Open managed cluster',
    }
  }
  if (group !== SVELTOS_CONFIG_GROUP) return null
  const labels = resource?.metadata?.labels ?? {}
  const spec = resource?.spec ?? {}
  if (kind === 'ClusterProfile' || kind === 'Profile') {
    if (spec.syncMode !== 'DryRun') return null
    return {
      path: sveltosProfileGitOpsPath(kind, namespace, name),
      label: 'Open dry-run plan',
    }
  }
  if (kind === 'ClusterConfiguration') {
    const ref = sveltosClusterRefFromType(namespace, labels['projectsveltos.io/cluster-name'], labels['projectsveltos.io/cluster-type'])
    return ref ? { path: sveltosClusterGitOpsPath(ref), label: 'Open managed cluster' } : null
  }
  if (kind === 'ClusterSummary' || kind === 'ClusterReport') {
    const owner = sveltosOwnerProfile(resource)
    if (!owner) return null
    const clusterNs = typeof spec.clusterNamespace === 'string' && spec.clusterNamespace ? spec.clusterNamespace : namespace
    const clusterType = typeof spec.clusterType === 'string' ? spec.clusterType : labels['projectsveltos.io/cluster-type']
    const ref = sveltosClusterRefFromType(clusterNs, spec.clusterName, clusterType)
    return {
      path: sveltosProfileGitOpsPath(owner.kind, owner.namespace, owner.name, ref),
      label: kind === 'ClusterReport'
        ? 'Open plan on this cluster'
        : ref ? 'Open profile on this cluster' : 'Open profile',
    }
  }
  return null
}

// The sentence after "Updates are failing on <clusters>." in a halted-rollout
// banner. An unknown waiting count says only that no slot is free.
export function sveltosRolloutWaitingSentence(waiting: number | undefined): string {
  if (!waiting) return 'The rollout has no free slots.'
  return `${pluralize(waiting, 'cluster')} ${waiting === 1 ? 'is' : 'are'} waiting for a rollout slot.`
}
