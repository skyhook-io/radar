import { argoApplicationSetConditionsToGitOpsStatus } from '../../types/gitops'
import { getArgoApplicationSetStatus } from './resource-utils-argo'
import { getCRDStatus } from './resource-utils-crd'
import { getStrimziConnectorStatus, getStrimziClusterStatus, isStrimziKafka, isStrimziKafkaNodePool } from './resource-utils-strimzi'
import { getVolumeSnapshotStatus, getVolumeSnapshotErrorMessage, isVolumeSnapshot, isVolumeSnapshotContent } from './resource-utils-volumesnapshot'
import { getVolumeAttachmentError, getVolumeAttachmentStatus, isVolumeAttachment } from './resource-utils-volumeattachment'
import { getMetalLBPoolStatus, getMetalLBConfigurationStateStatus, getMetalLBConfigurationErrors, isMetalLBIPAddressPool, isMetalLBConfigurationState } from './resource-utils-metallb'
import { getKubeVirtStatusReason, getVirtualMachineStatus, getVirtualMachineInstanceStatus, isVirtualMachine, isVirtualMachineInstance } from './resource-utils-kubevirt'
import { getCephClusterStatus, getCephClusterStatusReason, getCephBlockPoolStatus, getCephBlockPoolStatusReason, isCephCluster, isCephBlockPool } from './resource-utils-rook'
import { getOpenTelemetryCollectorStatus, getOpenTelemetryInstrumentationStatus } from './resource-utils-opentelemetry'
import { getFlaggerCanaryStatus } from './resource-utils-flagger'
import { K3S_HELM_GROUP, getK3sHelmChartStatus } from './resource-utils-k3s'
import { UPGRADE_PLAN_GROUP, getUpgradePlanStatus } from './resource-utils-upgrade-plan'
import { getBackendTLSPolicyStatus, getListenerSetStatus } from './resource-utils-gateway'
import { GATEWAY_API_GROUP } from '../../utils/gateway-references'
import { isApiGroup } from './resource-utils-cnpg'
import { getKagentStatus, isKagentResource } from './resource-utils-kagent'
import type { HealthLevel } from './resource-utils'
import { isComposite, isCrossplanePaused, isExpectedCrossplanePauseCondition, isManagedResource } from './resource-utils-crossplane'
import { getGatewayPolicyStatus } from './gateway-policy-status'

/**
 * Derives a status for a resource with no dedicated renderer — a CRD Radar
 * hasn't curated. Shared by the table cell, the column filter and sort, the
 * drawer dispatch and the generic renderer, so a row cannot show one status
 * and its filter dropdown offer another.
 *
 * Three rules it enforces:
 *   - A failing condition outranks anything that reads as healthy. A phase says
 *     what the object is doing, not whether it works: `Running` with
 *     `Ready=False` is a problem, shown as `degraded` because the object's own
 *     signals disagree. A suspended object, finished work and a reason that
 *     means work in progress are expected, not failures.
 *   - Polarity is only claimed for a fixed set of condition types. Any other
 *     type is reported as text with an `unknown` tone —
 *     `ConfigurationCreateSuccess=True` is informative, but reading health out
 *     of an arbitrary condition name is a guess.
 *   - `Unknown` is not `False`. A condition the controller can't evaluate is
 *     not a failure, and not health either.
 *
 * Issues (internal/issues) and the Go summarizer behind MCP
 * (pkg/ai/context/summary_crd.go) derive this separately; all three run
 * pkg/conditions/testdata/generic_status.json.
 */
export interface GenericStatus {
  /** Display text. Never empty when a GenericStatus is returned. */
  text: string
  tone: HealthLevel
  /** Condition message, when one explains a non-healthy tone. */
  reason?: string
}

// Union of the phase vocabularies the five call sites had accumulated.
const HEALTHY_PHASES = new Set([
  'Running', 'Active', 'Succeeded', 'Ready', 'Healthy', 'Available', 'Bound', 'Complete', 'Completed',
])
const FINISHED_PHASES = new Set(['Succeeded', 'Complete', 'Completed'])
const DEGRADED_PHASES = new Set([
  'Pending', 'Progressing', 'Unknown', 'Terminating', 'Waiting', 'Provisioning', 'Reconciling',
])
const UNHEALTHY_PHASES = new Set([
  'Failed', 'Error', 'CrashLoopBackOff', 'ImagePullBackOff', 'ErrImagePull', 'Lost', 'Rejected',
])

/**
 * Condition types whose polarity is a convention rather than a guess, most
 * specific first. `Progressing` is deliberately absent:
 * `Progressing=False` on a settled resource is normal, so treating it like a
 * failed `Ready` mislabels healthy objects.
 */
export const KNOWN_POSITIVE_CONDITIONS = ['Ready', 'Available', 'Healthy', 'Health', 'Synced'] as const

/** Condition types that mean trouble when True — the mirror of the set above. */
export const KNOWN_NEGATIVE_CONDITIONS = ['NotReady', 'Degraded', 'Warning', 'ScalingLimited'] as const

/** Failures when False. Reconciled and Released say little when True. */
export const FAILING_WHEN_FALSE = [...KNOWN_POSITIVE_CONDITIONS, 'Reconciled', 'Released'] as const

/**
 * Failures when True. Warning and ScalingLimited are advisories that a healthy
 * object can carry, so they don't outrank a healthy condition.
 */
export const FAILING_WHEN_TRUE = ['NotReady', 'Degraded'] as const

/** Reasons for a False readiness on work that ended well (Go: conditions.IsCompletedReadiness). */
export const COMPLETED_REASONS: ReadonlySet<string> = new Set([
  'PodCompleted', 'Completed', 'Succeeded', 'GuestNotRunning', 'PodTerminating', 'PodNotExists',
])

/** Reasons that mean "not done yet" (Go: conditions.IsInProgressForIssues). */
export const IN_PROGRESS_REASONS: ReadonlySet<string> = new Set([
  'Progressing', 'DependencyNotReady', 'ReconciliationInProgress', 'Reconciling', 'Creating',
  'Issuing', 'UpdateInProgress', 'UpgradeStarted', 'Pending', 'InProgress', 'Initializing', 'Waiting',
])

function conditionReason(cond: any): string | undefined {
  const reason = typeof cond?.reason === 'string' ? cond.reason.trim() : ''
  return reason || undefined
}

function conditionMessage(cond: any): string | undefined {
  const message = typeof cond?.message === 'string' ? cond.message.trim() : ''
  return message || undefined
}

function fromCondition(cond: any, polarityKnown: boolean): GenericStatus | null {
  const type = typeof cond?.type === 'string' ? cond.type.trim() : ''
  if (!type) return null
  const state = cond?.status

  if (state === 'True') {
    return { text: type, tone: polarityKnown ? 'healthy' : 'unknown' }
  }
  if (state === 'False') {
    return {
      text: conditionReason(cond) || `Not ${type}`,
      tone: polarityKnown ? 'unhealthy' : 'unknown',
      reason: conditionMessage(cond),
    }
  }
  // "Unknown" (or anything else): the controller could not determine this.
  // Not a failure — report it without a health claim.
  return { text: conditionReason(cond) || type, tone: 'unknown', reason: conditionMessage(cond) }
}

function findCondition(conditions: any[], type: string): any {
  return conditions.find((c: any) => c?.type === type)
}

// Kubelet's message when the pause is the only readiness gate that fails.
const PAUSED_GATE_MESSAGE = 'the status of pod readiness gate "kubevirt.io/virtual-machine-unpaused" is not "True", but False'

function getFailingStatus(resource: any, conditions: any[], phase: string): GenericStatus | null {
  const paused = findCondition(conditions, 'Paused')
  const userPause = paused?.status === 'True' && paused.reason === 'PausedByUser'
  const ready = findCondition(conditions, 'Ready')
  const pausedByUser = userPause && ready?.status === 'False' && ready.message === PAUSED_GATE_MESSAGE
  // On a Crossplane object, spec.suspend belongs to what it composes.
  const isCrossplane = isCrossplanePaused(resource) || isManagedResource(resource) || isComposite(resource)
  const suspended = pausedByUser || (resource?.spec?.suspend === true && !isCrossplane)
  let healthySignal = HEALTHY_PHASES.has(phase)
  // Kept as a fallback: a failure further down says more than "not done yet".
  let inProgress: GenericStatus | null = null
  for (const type of FAILING_WHEN_FALSE) {
    const cond = findCondition(conditions, type)
    if (cond?.status === 'True') healthySignal = true
    if (cond?.status !== 'False' || isExpectedCrossplanePauseCondition(resource, cond)) continue
    const why = conditionReason(cond) ?? ''
    if ((type === 'Ready' || type === 'Available') && FINISHED_PHASES.has(phase) && COMPLETED_REASONS.has(why)) continue
    const failing = { text: pausedByUser ? 'Paused' : why || `Not ${type}`, reason: conditionMessage(cond) }
    // The pause or a real problem can cause these, so name both.
    if (userPause && !pausedByUser && (why === 'ContainersNotReady' || why === 'ReadinessGatesNotReady')) failing.text = `Paused, ${why}`
    if (suspended) return { ...failing, tone: 'neutral' }
    if (!IN_PROGRESS_REASONS.has(why)) return { ...failing, tone: healthySignal ? 'degraded' : 'unhealthy' }
    inProgress ??= { ...failing, tone: 'degraded' }
  }
  for (const type of FAILING_WHEN_TRUE) {
    const cond = findCondition(conditions, type)
    if (cond?.status !== 'True') continue
    const reason = conditionReason(cond)
    const working = IN_PROGRESS_REASONS.has(reason ?? '')
    if (type === 'Degraded' && working && healthySignal) continue
    const failing: GenericStatus = {
      ...(type === 'NotReady'
        ? { text: reason ?? 'Not Ready', reason: conditionMessage(cond) }
        : { text: type, reason: conditionMessage(cond) ?? reason }),
      tone: suspended ? 'neutral' : 'degraded',
    }
    if (suspended || !working) return failing
    inProgress ??= failing
  }
  return inProgress
}

/**
 * Derives a status for a resource with no kind-specific handling.
 * Returns null when the object carries nothing that reads as a status —
 * callers render their own placeholder rather than inventing one.
 */
export function getGenericResourceStatus(resource: any): GenericStatus | null {
  if (isKagentResource(resource)) {
    const native = getKagentStatus(resource)
    if (native) return { text: native.text, tone: native.level, reason: native.message }
  }
  if (resource?.kind === 'ApplicationSet' && isApiGroup(resource.apiVersion, 'argoproj.io')) {
    const native = getArgoApplicationSetStatus(resource)
    const { message } = argoApplicationSetConditionsToGitOpsStatus(resource.status?.conditions ?? [], resource.status?.health)
    return { text: native.text, tone: native.level, reason: native.level === 'healthy' ? undefined : message }
  }
  if (resource?.kind === 'CustomResourceDefinition' && isApiGroup(resource.apiVersion, 'apiextensions.k8s.io')) return getCRDStatus(resource)
  if (resource?.kind === 'KafkaConnector' && isApiGroup(resource.apiVersion, 'kafka.strimzi.io')) {
    const native = getStrimziConnectorStatus(resource)
    return { text: native.text, tone: native.level }
  }
  if (isStrimziKafka(resource) || isStrimziKafkaNodePool(resource)) {
    const native = getStrimziClusterStatus(resource)
    return { text: native.text, tone: native.level }
  }
  if (isVolumeSnapshot(resource) || isVolumeSnapshotContent(resource)) {
    const native = getVolumeSnapshotStatus(resource)
    return { text: native.text, tone: native.level, reason: native.text === 'Error' ? getVolumeSnapshotErrorMessage(resource) : undefined }
  }
  if (isVolumeAttachment(resource)) {
    const native = getVolumeAttachmentStatus(resource)
    return { text: native.text, tone: native.level, reason: getVolumeAttachmentError(resource)?.message }
  }
  if (isMetalLBIPAddressPool(resource)) {
    const native = getMetalLBPoolStatus(resource)
    return { text: native.text, tone: native.level }
  }
  if (isMetalLBConfigurationState(resource)) {
    const native = getMetalLBConfigurationStateStatus(resource)
    return { text: native.text, tone: native.level, reason: native.text === 'Invalid' ? getMetalLBConfigurationErrors(resource).join('; ') || undefined : undefined }
  }
  if (isCephCluster(resource)) {
    const native = getCephClusterStatus(resource)
    return { text: native.text, tone: native.level, reason: getCephClusterStatusReason(resource) }
  }
  if (isCephBlockPool(resource)) {
    const native = getCephBlockPoolStatus(resource)
    return { text: native.text, tone: native.level, reason: getCephBlockPoolStatusReason(resource) }
  }
  if (isVirtualMachine(resource) || isVirtualMachineInstance(resource)) {
    const native = isVirtualMachine(resource) ? getVirtualMachineStatus(resource) : getVirtualMachineInstanceStatus(resource)
    return { text: native.text, tone: native.level, reason: getKubeVirtStatusReason(native) }
  }
  if (isApiGroup(resource?.apiVersion, 'opentelemetry.io')) {
    const native = resource.kind === 'OpenTelemetryCollector' ? getOpenTelemetryCollectorStatus(resource)
      : resource.kind === 'Instrumentation' ? getOpenTelemetryInstrumentationStatus(resource) : null
    if (native) return { text: native.text, tone: native.level }
  }
  if (isApiGroup(resource?.apiVersion, 'flagger.app')) {
    if (resource.kind === 'Canary') {
      const native = getFlaggerCanaryStatus(resource)
      return { text: native.text, tone: native.level }
    }
    if (resource.kind === 'MetricTemplate') return { text: 'Configured', tone: 'neutral' }
  }
  if (isApiGroup(resource?.apiVersion, K3S_HELM_GROUP)) {
    if (resource.kind === 'HelmChart') {
      const native = getK3sHelmChartStatus(resource)
      return { text: native.text, tone: native.level }
    }
    if (resource.kind === 'HelmChartConfig') return { text: 'Configured', tone: 'neutral' }
  }
  if (isApiGroup(resource?.apiVersion, UPGRADE_PLAN_GROUP) && resource.kind === 'Plan') {
    const native = getUpgradePlanStatus(resource)
    return { text: native.text, tone: native.level }
  }
  if (isApiGroup(resource?.apiVersion, GATEWAY_API_GROUP)) {
    const native = resource.kind === 'ListenerSet' ? getListenerSetStatus(resource)
      : resource.kind === 'BackendTLSPolicy' ? getBackendTLSPolicyStatus(resource) : null
    if (native) return { text: native.text, tone: native.level, reason: native.reason }
  }
  const status = resource?.status
  if (!status || typeof status !== 'object') return null

  // Gateway API policies keep their conditions per-ancestor, one level below
  // where the rest of this function looks. Dispatched on the shape and resolved
  // by its own reader, because the rungs below would answer it wrongly: they
  // take a positive condition before a negative one, and a policy that is
  // `Accepted=True, Programmed=False` has been taken up and then failed.
  // Returns null when the ancestors say nothing, so a policy that also
  // publishes top-level conditions still gets read — GCPBackendPolicy declares
  // both, and suppressing its conditions would hide a Ready=False behind an
  // empty ancestor list.
  const policy = getGatewayPolicyStatus(resource)
  if (policy && policy.tone !== 'healthy') return policy

  const phase = typeof status.phase === 'string' ? status.phase.trim() : ''
  const conditions = Array.isArray(status.conditions) ? status.conditions : []
  const failing = getFailingStatus(resource, conditions, phase)
  if (policy) return failing ?? policy
  if (phase) {
    const reason = typeof status.message === 'string' && status.message.trim()
      ? status.message.trim()
      : typeof status.reason === 'string' && status.reason.trim()
        ? status.reason.trim()
        : undefined
    if (HEALTHY_PHASES.has(phase)) {
      if (failing) return failing
      const undetermined = FINISHED_PHASES.has(phase) ? undefined
        : findCondition(conditions, 'Ready') ?? findCondition(conditions, 'Available')
      if (undetermined?.status === 'Unknown') return { text: phase, tone: 'unknown', reason: conditionMessage(undetermined) ?? conditionReason(undetermined) }
      return { text: phase, tone: 'healthy' }
    }
    if (DEGRADED_PHASES.has(phase)) return { text: phase, tone: 'degraded', reason }
    if (UNHEALTHY_PHASES.has(phase)) return { text: phase, tone: 'unhealthy', reason }
    // An unrecognized phase does NOT short-circuit. Its health is unknown to
    // us, so a healthy condition or a failed replica count below is the
    // better answer; the phase text is kept as the last resort. Returning here
    // would hide a real failure behind an operator's private vocabulary.
  }

  if (failing) return failing

  for (const type of KNOWN_POSITIVE_CONDITIONS) {
    const match = findCondition(conditions, type)
    if (match) {
      const derived = fromCondition(match, true)
      if (derived) return derived
    }
  }
  for (const type of KNOWN_NEGATIVE_CONDITIONS) {
    const match = conditions.find((c: any) => c?.type === type && c?.status === 'True')
    if (match) {
      return { text: match.type, tone: 'degraded', reason: conditionMessage(match) ?? conditionReason(match) }
    }
  }

  // Replica counts read as a status on their own, and say more than a vendor
  // condition name would. Ranked above the unknown-polarity fallback for that
  // reason.
  if (typeof status.replicas === 'number' && status.replicas > 0) {
    const desired = status.replicas
    const ready = typeof status.readyReplicas === 'number' ? status.readyReplicas
      : typeof status.availableReplicas === 'number' ? status.availableReplicas
        : 0
    const text = `${ready}/${desired} Ready`
    if (ready >= desired) return { text, tone: 'healthy' }
    return { text, tone: ready > 0 ? 'degraded' : 'unhealthy' }
  }

  // No condition whose polarity we know. Report the first one as text so a CRD
  // that only publishes its own vocabulary still says something, but without a
  // health claim.
  for (const cond of conditions) {
    const derived = fromCondition(cond, false)
    if (derived) return derived
  }

  // `state` and `status` are both used as a bare string status by CRDs that
  // publish neither a phase nor conditions. Guarded on string because both
  // names are also used for nested objects.
  for (const key of ['state', 'status'] as const) {
    const value = status[key]
    if (typeof value === 'string' && value.trim()) {
      return { text: value.trim(), tone: 'unknown' }
    }
  }

  if (phase) return { text: phase, tone: 'unknown' }

  return null
}
