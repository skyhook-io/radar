// KServe CRD utility functions

import type { StatusBadge } from './resource-utils'
import { healthColors } from './resource-utils'

// ============================================================================
// SHARED HELPERS
// ============================================================================

function findCondition(resource: any, type: string): any {
  const conditions = resource.status?.conditions
  if (!Array.isArray(conditions)) return undefined
  return conditions.find((c: any) => c?.type === type)
}

function truncateMiddle(value: string, max = 44): string {
  if (value.length <= max) return value
  const keep = Math.floor((max - 1) / 2)
  return `${value.slice(0, keep)}…${value.slice(-keep)}`
}

// ============================================================================
// KSERVE INFERENCESERVICE UTILITIES
// ============================================================================

const READINESS_CONDITIONS = ['Ready', 'PredictorReady', 'TransformerReady', 'ExplainerReady', 'CanaryPredictorReady']

// The owner asked KServe to stop the model (the serving.kserve.io/stop
// annotation) and KServe reports it stopped. Mirrors the server's Issues rule.
export function isInferenceServiceStopRequested(resource: any): boolean {
  return String(resource?.metadata?.annotations?.['serving.kserve.io/stop'] ?? '').toLowerCase() === 'true' &&
    findCondition(resource, 'Stopped')?.status === 'True'
}

// Not serving by choice, with no readiness failure of its own: a state, not an
// outage. A failed resume can keep Stopped=True while a component reports a
// real error, so that error must still show.
export function isInferenceServiceStopped(resource: any): boolean {
  return isInferenceServiceStopRequested(resource) && READINESS_CONDITIONS.every((type) => {
    const c = findCondition(resource, type)
    return c?.status !== 'False' || c.reason === 'Stopped'
  })
}

export function getInferenceServiceStatus(resource: any): StatusBadge {
  const isModelMesh = getInferenceServiceDeploymentMode(resource) === 'ModelMesh'
  if (!isModelMesh) {
    const transition = resource.status?.modelStatus?.transitionStatus
    if (transition === 'BlockedByFailedLoad') {
      return { text: 'Load failed', color: healthColors.unhealthy, level: 'unhealthy' }
    }
    if (transition === 'InvalidSpec') {
      return { text: 'Invalid spec', color: healthColors.unhealthy, level: 'unhealthy' }
    }
  }

  if (isInferenceServiceStopped(resource)) {
    return { text: 'Stopped', color: healthColors.neutral, level: 'neutral' }
  }
  // Stop requested but a component failed for its own reason (a failed resume):
  // name that reason, not the stop.
  if (isInferenceServiceStopRequested(resource)) {
    const failed = READINESS_CONDITIONS.map((type) => findCondition(resource, type)).find((c) => c?.status === 'False' && c.reason !== 'Stopped')
    if (failed) return { text: failed.reason || `${failed.type} false`, color: healthColors.unhealthy, level: 'unhealthy' }
  }

  const readyCond = findCondition(resource, 'Ready')
  if (readyCond?.status === 'True') {
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }
  if (readyCond) {
    return { text: readyCond.reason || 'NotReady', color: healthColors.degraded, level: 'degraded' }
  }

  return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
}

export function getInferenceServiceUrl(resource: any): string {
  const url = resource.status?.url
  return typeof url === 'string' && url ? url : '-'
}

export function getInferenceServiceModelFormat(resource: any): string {
  return resource.spec?.predictor?.model?.modelFormat?.name || '-'
}

export function getInferenceServiceRuntime(resource: any): string {
  return resource.spec?.predictor?.model?.runtime || '-'
}

export function getInferenceServiceDeploymentMode(resource: any): string {
  const annotations = resource.metadata?.annotations || {}
  return annotations['serving.kserve.io/deploymentMode'] || resource.status?.deploymentMode || '-'
}

// ============================================================================
// KSERVE SERVINGRUNTIME / CLUSTERSERVINGRUNTIME UTILITIES
// ============================================================================

export function getServingRuntimeStatus(resource: any): StatusBadge {
  if (resource.spec?.disabled === true) {
    return { text: 'Disabled', color: healthColors.neutral, level: 'neutral' }
  }
  return { text: 'Enabled', color: healthColors.neutral, level: 'neutral' }
}

export function getServingRuntimeModelFormats(resource: any): string {
  const formats = resource.spec?.supportedModelFormats
  if (!Array.isArray(formats) || formats.length === 0) return '-'
  const names = [...new Set(formats.map((f: any) => f?.name).filter(Boolean))] as string[]
  if (names.length === 0) return '-'
  if (names.length > 3) return `${names.slice(0, 3).join(', ')} +${names.length - 3}`
  return names.join(', ')
}

export function getServingRuntimeImage(resource: any): string {
  const containers = resource.spec?.containers
  if (!Array.isArray(containers) || containers.length === 0) return '-'
  return containers[0]?.image || '-'
}

// ============================================================================
// KSERVE INFERENCEGRAPH UTILITIES
// ============================================================================

export function getInferenceGraphStatus(resource: any): StatusBadge {
  const readyCond = findCondition(resource, 'Ready')
  if (readyCond?.status === 'True') {
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }
  if (readyCond?.status === 'False') {
    return { text: readyCond.reason || 'NotReady', color: healthColors.unhealthy, level: 'unhealthy' }
  }
  return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
}

export function getInferenceGraphNodeCount(resource: any): number {
  const nodes = resource.spec?.nodes
  if (!nodes || typeof nodes !== 'object' || Array.isArray(nodes)) return 0
  return Object.keys(nodes).length
}

// ============================================================================
// KSERVE TRAINEDMODEL UTILITIES
// ============================================================================

export function getTrainedModelStatus(resource: any): StatusBadge {
  const readyCond = findCondition(resource, 'Ready')
  if (readyCond?.status === 'True') {
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }
  if (readyCond?.status === 'False') {
    return { text: readyCond.reason || 'NotReady', color: healthColors.unhealthy, level: 'unhealthy' }
  }
  return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
}

export function getTrainedModelFramework(resource: any): string {
  return resource.spec?.model?.framework || '-'
}

export function getTrainedModelStorageUri(resource: any): string {
  const uri = resource.spec?.model?.storageUri
  if (typeof uri !== 'string' || !uri) return '-'
  return truncateMiddle(uri)
}

export function getTrainedModelInferenceService(resource: any): string {
  return resource.spec?.inferenceService || '-'
}

// ============================================================================
// KSERVE LLMINFERENCESERVICE UTILITIES
// ============================================================================

export const LLM_INFORMATIONAL_CONDITIONS = new Set([
  'PerModelPathsDropped',
  'DisaggregatedSetUsed',
  'ModelExpressReady',
])

function isIgnoredLLMCondition(c: any): boolean {
  if (!c?.type) return true
  if (LLM_INFORMATIONAL_CONDITIONS.has(c.type)) return true
  if ((c.type === 'ScalingReady' || c.type === 'PrefillScalingReady') && c.status === 'False' && c.reason === 'WVAUnsupported') {
    return true
  }
  return false
}

export function isLLMInferenceServiceStopRequested(resource: any): boolean {
  return String(resource?.metadata?.annotations?.['serving.kserve.io/stop'] ?? '').toLowerCase() === 'true'
}

export function isLLMInferenceServiceStopped(resource: any): boolean {
  if (!isLLMInferenceServiceStopRequested(resource)) return false
  const conditions = Array.isArray(resource.status?.conditions) ? resource.status.conditions : []
  const actionable = conditions.filter((c: any) => !isIgnoredLLMCondition(c))
  if (actionable.some((c: any) => c?.type === 'GroupDegraded' && c?.status === 'True')) return false
  const hasStoppedReason = actionable.some((c: any) => c?.status === 'False' && c?.reason === 'Stopped')
  if (!hasStoppedReason) return false
  return actionable.every((c: any) => c?.status !== 'False' || c?.reason === 'Stopped')
}

export function getLLMInferenceServiceStatus(resource: any): StatusBadge {
  const conditions = Array.isArray(resource.status?.conditions) ? resource.status.conditions : []
  const actionable = conditions.filter((c: any) => !isIgnoredLLMCondition(c))

  const presetsCond = actionable.find((c: any) => c?.type === 'PresetsCombined')
  if (presetsCond?.status === 'False') {
    return { text: presetsCond.reason || 'PresetsNotCombined', color: healthColors.unhealthy, level: 'unhealthy' }
  }

  const degradedCond = actionable.find((c: any) => c?.type === 'GroupDegraded' && c?.status === 'True')
  if (degradedCond) {
    return { text: degradedCond.reason || 'GroupDegraded', color: healthColors.degraded, level: 'degraded' }
  }

  if (isLLMInferenceServiceStopped(resource)) {
    return { text: 'Stopped', color: healthColors.neutral, level: 'neutral' }
  }

  if (isLLMInferenceServiceStopRequested(resource)) {
    const failed = actionable.find((c: any) => c?.status === 'False' && c?.reason !== 'Stopped')
    if (failed) {
      return { text: failed.reason || `${failed.type} false`, color: healthColors.unhealthy, level: 'unhealthy' }
    }
  }

  const readyCond = actionable.find((c: any) => c?.type === 'Ready')
  if (readyCond?.status === 'False') {
    return { text: readyCond.reason || 'NotReady', color: healthColors.unhealthy, level: 'unhealthy' }
  }

  const otherFailing = actionable.find((c: any) => c?.type !== 'Ready' && c?.status === 'False')
  if (otherFailing) {
    return { text: otherFailing.reason || otherFailing.type || 'NotReady', color: healthColors.degraded, level: 'degraded' }
  }

  if (readyCond?.status === 'True') {
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }

  if (actionable.length > 0 && actionable.every((c: any) => c?.status === 'True')) {
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }

  return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
}

export function getLLMInferenceServiceModel(resource: any): string {
  const model = resource.spec?.model
  if (!model || typeof model !== 'object') return '-'
  if (model.name) return model.name
  if (typeof model.uri === 'string' && model.uri) return truncateMiddle(model.uri)
  return '-'
}

export function getLLMInferenceServiceModelUri(resource: any): string {
  const uri = resource.spec?.model?.uri
  if (typeof uri !== 'string' || !uri) return '-'
  return truncateMiddle(uri)
}

export function getLLMInferenceServiceReplicas(resource: any): string {
  const replicas = resource.spec?.replicas
  if (replicas === undefined || replicas === null) return '-'
  return String(replicas)
}
