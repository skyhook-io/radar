import type { FeatureCapabilities, RadarUpgradeRequirement } from '@skyhook-io/k8s-ui'
import { compareVersions } from '../utils/version'

// Radar Hub embeds the newest @skyhook-io/radar-app against whatever Radar is
// installed in each cluster, so these endpoints can be missing on a connected
// Radar. A Radar that advertises the feature's `features` flag is always
// trusted; otherwise the release that first served the endpoint decides.
//
// Adding an optional endpoint: advertise a flag for it in
// FeatureCapabilities (internal/k8s/capabilities.go) in the same change, add
// an entry here with that flag and `flagShippedWithEndpoint: true`, and guard
// its hook with useRadarFeature. TestFeatureFlagsHaveFrontendGates keeps the
// two lists in step. `minimumVersion` can wait for the release to be cut:
// until then the note asks for the latest Radar. A behavior change on an
// existing endpoint is gated the same way, except that the control relying on
// it is disabled: an older Radar still answers the request, wrongly.
export interface RadarFeatureSpec {
  /** Plural noun phrase; the upgrade note reads "<label> need Radar vX or newer." */
  label: string
  /** First release that served the endpoint, once known. */
  minimumVersion?: string
  flag?: keyof FeatureCapabilities
  /**
   * The flag shipped in the same release as the endpoint, so a Radar whose
   * capabilities omit it is too old regardless of its version. False for the
   * entries below, whose flags were added after their endpoints.
   */
  flagShippedWithEndpoint?: boolean
  requireAffirmativeSupport?: boolean
}

export const RADAR_FEATURES = {
  architecture: { label: 'Architecture views', flag: 'architecture', flagShippedWithEndpoint: true },
  architectureSignals: { label: 'Architecture lens signals', flag: 'architectureSignals', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  architectureEndpoints: { label: 'Architecture endpoints inventory', flag: 'architectureEndpoints', flagShippedWithEndpoint: true },
  datadogRightsizing: { label: 'Datadog-backed rightsizing', flag: 'datadogRightsizing', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  datadogAgentPresence: { label: 'Datadog Agent setup hints', flag: 'datadogAgentPresence', flagShippedWithEndpoint: true },
  cloudClusterAccess: { label: 'Cloud cluster access settings', flag: 'cloudClusterAccess', flagShippedWithEndpoint: true },
  ownerAccessGrantReview: { label: 'Cloud Owner permission checks', flag: 'ownerAccessGrantReview', flagShippedWithEndpoint: true },
  gitopsActionCapabilities: { label: 'GitOps action permission checks', flag: 'gitopsActionCapabilities', flagShippedWithEndpoint: true },
  openobserveCollectorPresence: { label: 'OpenObserve collector setup hints', flag: 'openobserveCollectorPresence', flagShippedWithEndpoint: true },
  openobserveLocalSetup: { label: 'OpenObserve connections in Settings', flag: 'openobserveLocalSetup', flagShippedWithEndpoint: true },
  openobserveLinks: { label: 'Links to OpenObserve logs and traces', flag: 'openobserveLinks', flagShippedWithEndpoint: true },
  sveltosInventory: { label: 'Sveltos installation records', flag: 'sveltosInventory', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  resourceReadCoverage: { label: 'Resource read coverage', flag: 'resourceReadCoverage', flagShippedWithEndpoint: true },
  searchCoverage: { label: 'Search coverage and object filters', flag: 'searchCoverage', flagShippedWithEndpoint: true },
  applicationEvidence: { label: 'Application evidence collection', flag: 'applicationEvidence', flagShippedWithEndpoint: true },
  searchEventContent: { label: 'Event reason and message searches', flag: 'searchEventContent', flagShippedWithEndpoint: true },
  resourceIssues: { label: 'Operational issues', minimumVersion: 'v1.8.0', flag: 'resourceIssues' },
  resourceIssueCoverage: { label: 'Resource-specific issue views', flag: 'resourceIssueCoverage', flagShippedWithEndpoint: true },
  resourceActiveChaos: { label: 'Active Chaos Mesh context on resources', flag: 'resourceActiveChaos', flagShippedWithEndpoint: true },
  // An older Radar serves the route and ignores ?correlate=.
  issueCorrelation: { label: 'Recent changes on an issue', flag: 'issueCorrelation', flagShippedWithEndpoint: true },
  podDebugAccess: { label: 'Pod debug access', flag: 'podDebugAccess', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  podDebugProfiles: { label: 'Permission profiles for Pod debugging', flag: 'podDebugProfiles', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  podDebugStop: { label: 'Stopping debug containers', flag: 'podDebugStop', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  podEnvironment: { label: 'Values from ConfigMaps and Secrets', minimumVersion: 'v1.9.0', flag: 'podEnvironment' },
  policyResource: { label: 'Policy results', minimumVersion: 'v1.10.0', flag: 'policyResource' },
  capacity: { label: 'Capacity views', minimumVersion: 'v1.9.0' },
  // Radars from v1.15.0 serve the route without advertising the flag.
  rayClusterPods: { label: 'RayCluster runtime Pods', minimumVersion: 'v1.15.0', flag: 'rayClusterPods' },
  replicaSetLogs: { label: 'Combined ReplicaSet logs', flag: 'replicaSetLogs', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  upgradeReadiness: { label: 'Upgrade impact reports', minimumVersion: 'v1.9.0' },
  drainPlan: { label: 'Drain plans', minimumVersion: 'v1.14.0' },
  applications: { label: 'Applications', minimumVersion: 'v1.7.7' },
  workloadHistory: { label: 'Workload history', flag: 'workloadHistory', flagShippedWithEndpoint: true },
  workloadSource: { label: 'Workload source', flag: 'workloadSource', flagShippedWithEndpoint: true },
  // Never blocks a control: tells Deploys whether this Radar records
  // RunningCodeChanged rows so an older Radar does not draw a code-change
  // recording divider or "code not recorded" / "shipped code" delivery labels.
  runningCodeHistory: { label: 'Recorded running-code changes', flag: 'runningCodeHistory', flagShippedWithEndpoint: true },
  deploymentPause: { label: 'Deployment rollout pause and resume', flag: 'deploymentPause', flagShippedWithEndpoint: true },
  substrateHealthMetrics: { label: 'Agent Substrate charts', flag: 'substrateHealthMetrics', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  substrateWorkspace: { label: 'Agent Substrate actors, templates and workers', flag: 'substrateWorkspace', flagShippedWithEndpoint: true },
  kagentWorkspace: { label: 'kagent workspace', flag: 'kagentWorkspace', flagShippedWithEndpoint: true },
  kagentAttribution: { label: 'kagent Agent sessions in Agent Substrate', flag: 'kagentAttribution', flagShippedWithEndpoint: true },
  cnpgWorkspace: { label: 'CloudNativePG views', flag: 'cnpgWorkspace', flagShippedWithEndpoint: true },
  sealedSecretsController: { label: 'Sealed Secrets controller status', flag: 'sealedSecretsController', flagShippedWithEndpoint: true },
  traefikRoutes: { label: 'Traefik routes', flag: 'traefikRoutes', flagShippedWithEndpoint: true },
  sealedSecretsCert: { label: 'Sealed Secrets sealing certificate', flag: 'sealedSecretsCert', flagShippedWithEndpoint: true },
  jobRerun: { label: 'Re-running Jobs', flag: 'jobRerun', flagShippedWithEndpoint: true },
  workflowStop: { label: 'Argo Workflow stop actions', flag: 'workflowStop', flagShippedWithEndpoint: true },
  workflowTemplateSubmit: { label: 'Argo WorkflowTemplate submissions', flag: 'workflowTemplateSubmit', flagShippedWithEndpoint: true },
  kedaPause: { label: 'KEDA pause and resume actions', flag: 'kedaPause', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  cnpgProtectionSetup: { label: 'CloudNativePG backup setup', flag: 'cnpgProtectionSetup', flagShippedWithEndpoint: true },
  // Radars from v1.21.0 report these Checks in the workspace without advertising the flag.
  cnpgPostureChecks: { label: 'CloudNativePG backup and availability counts', minimumVersion: 'v1.21.0', flag: 'cnpgPostureChecks' },
  agentSandboxWorkspace: { label: 'Agent Sandbox overview', flag: 'agentSandboxWorkspace', flagShippedWithEndpoint: true },
  veleroWorkspace: { label: 'Velero views', flag: 'veleroWorkspace', flagShippedWithEndpoint: true },
  veleroBackupNow: { label: 'Back up now', flag: 'veleroBackupNow', flagShippedWithEndpoint: true },
  veleroSchedulePause: { label: 'Pause and resume Velero schedules', flag: 'veleroSchedulePause', flagShippedWithEndpoint: true },
  veleroRunVolumes: { label: 'Velero run volumes', flag: 'veleroRunVolumes', flagShippedWithEndpoint: true },
  veleroRunArtifacts: { label: 'Velero run contents and log', flag: 'veleroRunArtifacts', flagShippedWithEndpoint: true },
  veleroLogDownload: { label: 'Velero log downloads', flag: 'veleroLogDownload', flagShippedWithEndpoint: true },
  veleroRuns: { label: 'Velero backup and restore lists', flag: 'veleroRuns', flagShippedWithEndpoint: true },
  veleroDeleteBackup: { label: 'Delete a Velero backup', flag: 'veleroDeleteBackup', flagShippedWithEndpoint: true },
  rolloutPromoteGate: { label: 'Promote from the GitOps tree and topology', flag: 'rolloutPromoteGate', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  workloadRestartPreconditions: { label: 'Reviewed workload restarts', flag: 'workloadRestartPreconditions', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  resourceActions: { label: 'Resource action preview and execute', flag: 'resourceActions', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  resourceDeletePreconditions: { label: 'Delete only the object you reviewed', flag: 'resourceDeletePreconditions', flagShippedWithEndpoint: true },
  gitopsWriteEvidence: { label: 'GitOps revert warnings', flag: 'gitopsWriteEvidence', flagShippedWithEndpoint: true },
  servicePodCounts: { label: 'Pod counts in the Services list', flag: 'servicePodCounts', flagShippedWithEndpoint: true },
  serviceEndpointSlices: { label: 'Service EndpointSlice inventories', flag: 'serviceEndpointSlices', flagShippedWithEndpoint: true },
  metalLBAnnouncements: { label: 'MetalLB announcing nodes', flag: 'metalLBAnnouncements', flagShippedWithEndpoint: true },
  gatewayRoutes: { label: 'Gateway listener route statuses', flag: 'gatewayRoutes', flagShippedWithEndpoint: true },
  trafficRecords: { label: 'Flow records for a graph selection', flag: 'trafficRecords', flagShippedWithEndpoint: true },
  kueuePendingPosition: { label: 'Kueue queue positions', flag: 'kueuePendingPosition', flagShippedWithEndpoint: true },
  kueueQueueWorkloads: { label: 'Workload lists on Kueue queues', flag: 'kueueQueueWorkloads', flagShippedWithEndpoint: true },
  capacityKueueAdmission: { label: 'Kueue admission visibility in Capacity', flag: 'capacityKueueAdmission', flagShippedWithEndpoint: true },
  // One flag, two controls. An older Radar's rollback never runs, and its
  // resume reports success while leaving automated.enabled: false in place.
  argoRollback: { label: 'Argo CD rollbacks', flag: 'argoRollbackSync', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  argoAutoSyncEnable: { label: 'Auto-sync controls for Applications with automated.enabled: false', flag: 'argoRollbackSync', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  // Never blocks a control. An older Radar's sync drops the Application's
  // sync options when the request omits them, and prunes when it omits prune,
  // so useArgoSync sends both explicitly unless this is supported. Also tells
  // the UI that Enable auto-sync on a never-suspended Application starts with
  // prune off.
  argoSyncInheritance: { label: "Syncs that keep the Application's sync options", flag: 'argoSyncInheritance', flagShippedWithEndpoint: true },
  // Never blocks a control: tells the UI that Enable auto-sync on a
  // never-suspended Application starts with selfHeal off; an older Radar
  // turns it on.
  argoEnableSelfHealOff: { label: 'Auto-sync that starts without self-heal', flag: 'argoEnableSelfHealOff', flagShippedWithEndpoint: true },
  helmSourceIdentity: { label: 'Helm source selection', flag: 'helmSourceIdentity', flagShippedWithEndpoint: true },
  // Never blocks a control: on an older Radar the Helm view reads /helm/releases.
  helmInventory: { label: 'Helm releases without Secret access', flag: 'helmInventory', flagShippedWithEndpoint: true },
  secretReveal: { label: 'Audited Secret reveals', flag: 'secretReveal', flagShippedWithEndpoint: true },
  // Never blocks a control: an older Radar answers a Secrets list with Secret
  // collection off by saying it doesn't collect them, and the list keeps that notice.
  secretLiveRead: { label: 'Secrets read as you when Radar does not collect them', flag: 'secretLiveRead', flagShippedWithEndpoint: true },
  agentSigninCheck: { label: 'Agent sign-in checks', flag: 'agentSigninCheck', flagShippedWithEndpoint: true },
  podFileUpload: { label: 'Pod file uploads', flag: 'podFileUpload', flagShippedWithEndpoint: true },
  lokiConnection: { label: 'Loki connection', flag: 'lokiConnection', flagShippedWithEndpoint: true },
  lokiPodHistory: { label: 'Log history from Loki', flag: 'lokiPodHistory', flagShippedWithEndpoint: true },
  lokiJobRuns: { label: 'Job run logs from Loki', flag: 'lokiJobRuns', flagShippedWithEndpoint: true },
  podFileEdit: { label: 'Editing files in pods', flag: 'podFileEdit', flagShippedWithEndpoint: true },
  vulnerabilities: { label: 'Vulnerability views', flag: 'vulnerabilities', flagShippedWithEndpoint: true },
  vulnerabilitiesExport: { label: 'Vulnerability CSV downloads', flag: 'vulnerabilitiesExport', flagShippedWithEndpoint: true },
  runtimeAdvisoryChecks: { label: 'Java4Shell checks', flag: 'runtimeAdvisoryChecks', flagShippedWithEndpoint: true },
  runtimeAdvisoryProgress: { label: 'Java4Shell scan progress', flag: 'runtimeAdvisoryProgress', flagShippedWithEndpoint: true },
  // Never blocks a control: an older Radar ignores the request body and names
  // the Job itself, so Trigger stays one click without the Job name dialog.
  cronJobTriggerJobName: { label: 'Job names for manual CronJob runs', flag: 'cronJobTriggerJobName', flagShippedWithEndpoint: true },
  // Never blocks a control: without it the UI shows no impersonation status.
  constrainedImpersonation: { label: 'Constrained impersonation status notes', flag: 'constrainedImpersonation', flagShippedWithEndpoint: true },
  managedWorkloadHealth: { label: 'Managed workload health', flag: 'managedWorkloadHealth', flagShippedWithEndpoint: true },
  managedWorkloadHealthSveltos: { label: 'Sveltos workload health reports', flag: 'managedWorkloadHealthSveltos', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  sveltosDestinations: { label: 'Sveltos registration destinations', flag: 'sveltosDestinations', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  // Never blocks a control: an older Radar keeps Delete shown, as before.
  resourceDeleteAccess: { label: 'Delete permission checks', flag: 'resourceDeleteAccess', flagShippedWithEndpoint: true },
  // A Radar with the flag answers kev=1 and carries KEV and EPSS in `intel`
  // when Radar Cloud provides them; without Radar Cloud the answers have no
  // `intel`.
  vulnerabilityIntel: { label: 'Known exploited CVEs and EPSS scores', flag: 'vulnerabilityIntel', flagShippedWithEndpoint: true },
  // Never blocks a control: on an older Radar, Node detail omits CPU/Memory
  // Requested rows and marks Accelerator Requested as "Needs newer Radar"
  // rather than fabricating 0 or hitting a 404.
  nodeAllocatedResources: { label: 'Node allocated resources', flag: 'nodeAllocatedResources', flagShippedWithEndpoint: true },
  topNodesCoverage: { label: 'Requests in the Nodes list', flag: 'topNodesCoverage', flagShippedWithEndpoint: true },
  nodeLimits: { label: 'Limits per node', flag: 'nodeLimits', flagShippedWithEndpoint: true },
  gpuTelemetry: { label: 'GPU metrics', flag: 'gpuTelemetry', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  gpuWorkspace: { label: 'GPUs workspace', flag: 'gpuWorkspace', flagShippedWithEndpoint: true },
  gpuAdvisory: { label: 'GPU efficiency advisories', flag: 'gpuAdvisory', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  gpuAdvisoryFleet: { label: 'GPU fleet efficiency advisories', flag: 'gpuAdvisoryFleet', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  // An older Radar serves ?range= without saying which samples come from another compute metric.
  gpuHistory: { label: 'GPU charts over time', flag: 'gpuHistory', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  gpuFleetTelemetry: { label: 'Live GPU utilization columns', flag: 'gpuFleetTelemetry', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  // Never blocks a control: an older Radar ignores ?sort=, so the UI sorts only a list that fits one page.
  gpuTelemetrySort: { label: 'Sorting long GPU lists by live readings', flag: 'gpuTelemetrySort', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
  servingMetrics: { label: 'LLM serving metrics', flag: 'servingMetrics', flagShippedWithEndpoint: true, requireAffirmativeSupport: true },
} as const satisfies Record<string, RadarFeatureSpec>

export type RadarFeature = keyof typeof RADAR_FEATURES

export type RadarFeatureSupport = 'supported' | 'unsupported' | 'unknown'

export interface RadarVersions {
  currentVersion?: string
  latestVersion?: string
}

// Only a plain release can be placed against a minimum. Dev, dirty and
// pre-release builds stay unknown so a custom build is never wrongly gated.
const RELEASE_VERSION = /^v?\d+\.\d+\.\d+$/

/**
 * `capabilities` is the /api/capabilities answer, or undefined while it is
 * still loading; only a loaded answer can prove a flag is absent.
 */
export function radarSpecSupport(
  spec: RadarFeatureSpec,
  capabilities: { features?: FeatureCapabilities } | undefined,
  currentVersion: string | undefined,
): RadarFeatureSupport {
  if (spec.flag && capabilities?.features?.[spec.flag] === true) return 'supported'
  // Unflagged entries all predate the first flag added for this table, so a
  // Radar that advertises it serves them, whatever version the host reported.
  if (!spec.flag && capabilities?.features?.resourceIssues === true) return 'supported'
  if (spec.flag && spec.flagShippedWithEndpoint && capabilities) return 'unsupported'
  const version = currentVersion?.trim()
  if (!spec.minimumVersion || !version || !RELEASE_VERSION.test(version)) return 'unknown'
  const order = compareVersions(version, spec.minimumVersion)
  if (order === null) return 'unknown'
  return order < 0 ? 'unsupported' : 'supported'
}

export function radarFeatureSupport(
  feature: RadarFeature,
  capabilities: { features?: FeatureCapabilities } | undefined,
  currentVersion: string | undefined,
): RadarFeatureSupport {
  return radarSpecSupport(RADAR_FEATURES[feature], capabilities, currentVersion)
}

/**
 * Whether a control backed by `feature` renders disabled with the upgrade
 * note. A request can be probed, but a control's outcome can't, so a control
 * also stays disabled when /api/capabilities failed, as CapabilitiesContext
 * fails closed on the same error. While it loads, the control stays enabled.
 */
export function radarControlBlocked(support: RadarFeatureSupport, capabilitiesFailed: boolean): boolean {
  return support === 'unsupported' || (support === 'unknown' && capabilitiesFailed)
}

export function radarControlBlockedReason(feature: RadarFeature, support: RadarFeatureSupport, capabilitiesFailed: boolean): string | undefined {
  const spec: RadarFeatureSpec = RADAR_FEATURES[feature]
  if (!spec.requireAffirmativeSupport) return undefined
  if (capabilitiesFailed) return "Couldn't check this cluster's Radar support. Refresh to try again."
  return support === 'unknown' ? "Checking this cluster's Radar…" : undefined
}

export function radarUpgradeRequirement(feature: RadarFeature, versions: RadarVersions): RadarUpgradeRequirement {
  const spec: RadarFeatureSpec = RADAR_FEATURES[feature]
  return {
    feature: spec.label,
    ...(spec.minimumVersion ? { minimumVersion: spec.minimumVersion } : {}),
    ...(versions.currentVersion ? { currentVersion: versions.currentVersion } : {}),
    ...(versions.latestVersion ? { latestVersion: versions.latestVersion } : {}),
  }
}

/**
 * The connected Radar predates `feature`. Carries `radarUpgrade` so k8s-ui
 * components can render the upgrade note without importing this class.
 */
export class RadarFeatureUnsupportedError extends Error {
  readonly feature: RadarFeature
  readonly radarUpgrade: RadarUpgradeRequirement

  constructor(feature: RadarFeature, versions: RadarVersions) {
    const requirement = radarUpgradeRequirement(feature, versions)
    super(`${requirement.feature} need a newer Radar`)
    this.name = 'RadarFeatureUnsupportedError'
    this.feature = feature
    this.radarUpgrade = requirement
  }
}

export function isRadarFeatureUnsupported(error: unknown, feature?: RadarFeature): boolean {
  return error instanceof RadarFeatureUnsupportedError && (feature === undefined || error.feature === feature)
}

/**
 * A request requiring affirmative support can run once support is confirmed.
 * For features that allow probing, chi's unknown-route 404 on a probe means
 * the feature is unsupported. With confirmed support it signals a routing error.
 */
export async function guardRadarFeature<T>(
  feature: RadarFeature,
  support: RadarFeatureSupport,
  versions: RadarVersions,
  request: () => Promise<T>,
): Promise<T> {
  if (support === 'unsupported') throw new RadarFeatureUnsupportedError(feature, versions)
  const spec: RadarFeatureSpec = RADAR_FEATURES[feature]
  if (support === 'unknown' && spec.requireAffirmativeSupport) {
    throw new Error(`Radar support for ${spec.label} has not been confirmed`)
  }
  try {
    return await request()
  } catch (error) {
    if (support === 'unknown' && (error as { unknownRoute?: unknown } | null)?.unknownRoute === true) {
      throw new RadarFeatureUnsupportedError(feature, versions)
    }
    throw error
  }
}

/**
 * Query retry policy: an unsupported feature or a client error (other than a
 * timeout or rate limit) gives the same answer on every attempt, so retrying
 * only repeats the request against the cluster.
 */
export function shouldRetryRadarQuery(failureCount: number, error: unknown): boolean {
  if (error instanceof RadarFeatureUnsupportedError) return false
  const status = (error as { status?: unknown } | null)?.status
  if (typeof status === 'number' && status >= 400 && status < 500 && status !== 408 && status !== 429) {
    return false
  }
  return failureCount < 1
}
