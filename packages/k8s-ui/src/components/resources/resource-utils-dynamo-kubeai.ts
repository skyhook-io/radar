// NVIDIA Dynamo (nvidia.com) and KubeAI (kubeai.org/v1) utility functions.

import type { StatusBadge } from './resource-utils'
import { healthColors } from './resource-utils'

const ROLLING_REASONS = new Set(['Progressing', 'Updating', 'Reconciling', 'Scaling', 'Initializing', 'Pending'])
const ROLLING_STATES = new Set(['pending', 'updating', 'progressing', 'initializing'])

// stripUrlCredentials removes userinfo (user:pass@), query strings (?sig=...),
// and fragments (#...) from model/adapter URLs using linear-time string slicing
// (no regexes) so inline credentials or signed query tokens never render in UI drawers.
export function stripUrlCredentials(raw: string): string {
  let s = raw.trim()
  if (!s) return ''
  const qIdx = s.indexOf('?')
  if (qIdx !== -1) s = s.slice(0, qIdx)
  const hIdx = s.indexOf('#')
  if (hIdx !== -1) s = s.slice(0, hIdx)
  const schemeEnd = s.indexOf('://')
  if (schemeEnd !== -1) {
    const authStart = schemeEnd + 3
    const pathStart = s.indexOf('/', authStart)
    const authority = pathStart === -1 ? s.slice(authStart) : s.slice(authStart, pathStart)
    const atIdx = authority.lastIndexOf('@')
    if (atIdx !== -1) {
      const rest = pathStart === -1 ? '' : s.slice(pathStart)
      s = s.slice(0, authStart) + authority.slice(atIdx + 1) + rest
    }
  }
  return s
}

export function isDynamoGraphDeployment(data: any): boolean {
  return data?.apiVersion === 'nvidia.com/v1beta1' || data?.apiVersion === 'nvidia.com/v1alpha1'
}

export function isDynamoComponentDeployment(data: any): boolean {
  return data?.apiVersion === 'nvidia.com/v1beta1' || data?.apiVersion === 'nvidia.com/v1alpha1'
}

export function isKubeAIModel(data: any): boolean {
  return data?.apiVersion === 'kubeai.org/v1'
}

export function isStaleObservedGeneration(resource: any): boolean {
  const gen = resource?.metadata?.generation
  const obs = resource?.status?.observedGeneration
  return typeof gen === 'number' && gen > 0 && typeof obs === 'number' && obs > 0 && obs < gen
}

export function getDynamoComponentReadyReplicas(resource: any): number | undefined {
  const betaReady = resource?.status?.component?.readyReplicas
  if (typeof betaReady === 'number') return betaReady
  const alphaServiceReady = resource?.status?.service?.readyReplicas
  if (typeof alphaServiceReady === 'number') return alphaServiceReady
  const legacyReady = resource?.status?.readyReplicas
  if (typeof legacyReady === 'number') return legacyReady
  return undefined
}

function findPrimaryDynamoCondition(resource: any): any {
  const conditions = Array.isArray(resource?.status?.conditions) ? resource.status.conditions : []
  return conditions.find((c: any) => c?.type === 'Ready')
    || conditions.find((c: any) => c?.type === 'Available')
}

export function getDynamoGraphDeploymentStatus(resource: any): StatusBadge {
  if (isStaleObservedGeneration(resource)) {
    return { text: 'Updating', color: healthColors.degraded, level: 'degraded' }
  }

  const state = String(resource?.status?.state ?? '').trim()
  const lower = state.toLowerCase()
  const primary = findPrimaryDynamoCondition(resource)
  if (primary?.status === 'False') {
    const reason = typeof primary.reason === 'string' ? primary.reason.trim() : ''
    if (ROLLING_STATES.has(lower) || ROLLING_REASONS.has(reason)) {
      return { text: reason || state || 'Updating', color: healthColors.degraded, level: 'degraded' }
    }
    return { text: reason || 'NotReady', color: healthColors.unhealthy, level: 'unhealthy' }
  }

  if (lower === 'successful' || lower === 'ready' || lower === 'running') {
    return { text: state, color: healthColors.healthy, level: 'healthy' }
  }
  if (lower === 'failed' || lower === 'error') {
    return { text: state, color: healthColors.unhealthy, level: 'unhealthy' }
  }
  if (lower === 'pending' || lower === 'updating' || lower === 'progressing' || lower === 'initializing') {
    return { text: state, color: healthColors.degraded, level: 'degraded' }
  }

  if (primary?.status === 'True') {
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }
  return { text: state || 'Unknown', color: healthColors.unknown, level: 'unknown' }
}

export function getDynamoComponentDeploymentStatus(resource: any): StatusBadge {
  if (isStaleObservedGeneration(resource)) {
    return { text: 'Updating', color: healthColors.degraded, level: 'degraded' }
  }

  const desired = resource?.spec?.replicas
  const readyReplicas = getDynamoComponentReadyReplicas(resource)
  const primary = findPrimaryDynamoCondition(resource)

  if (primary?.status === 'False') {
    const reason = typeof primary.reason === 'string' ? primary.reason.trim() : ''
    if (
      ROLLING_REASONS.has(reason)
      || (typeof desired === 'number' && typeof readyReplicas === 'number' && readyReplicas > 0 && readyReplicas < desired)
    ) {
      const label = typeof desired === 'number' && typeof readyReplicas === 'number'
        ? `${readyReplicas}/${desired} ready`
        : reason || 'Updating'
      return { text: label, color: healthColors.degraded, level: 'degraded' }
    }
    return { text: reason || 'NotReady', color: healthColors.unhealthy, level: 'unhealthy' }
  }
  if (primary?.status === 'True') {
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }
  if (typeof desired === 'number' && typeof readyReplicas === 'number') {
    if (desired === 0 && readyReplicas === 0) {
      return { text: 'Scaled to zero', color: healthColors.neutral, level: 'neutral' }
    }
    if (readyReplicas >= desired) {
      return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
    }
    return { text: `${readyReplicas}/${desired} ready`, color: healthColors.degraded, level: 'degraded' }
  }
  return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
}

export function getKubeAIDesiredReplicas(resource: any): number | undefined {
  const autoscalingDisabled = resource?.spec?.autoscalingDisabled === true
  const hasSpecRep = typeof resource?.spec?.replicas === 'number'
  const hasMinRep = typeof resource?.spec?.minReplicas === 'number'
  let desired: number | undefined
  if (hasSpecRep) {
    desired = Math.max(0, resource.spec.replicas)
  }
  if (!autoscalingDisabled && hasMinRep) {
    const min = Math.max(0, resource.spec.minReplicas)
    desired = desired === undefined ? min : Math.max(desired, min)
  }
  return desired
}

// KubeAI Model carries status.replicas.{all, ready} and status.cache.loaded
// (no status.conditions). Desired replicas come from spec only so draining and
// scale-down read as Scaling down, missing capacity reads as Awaiting replicas,
// and intended zero reads as Scaled to zero.
export function getKubeAIModelStatus(resource: any): StatusBadge {
  const replicas = resource?.status?.replicas
  if (!replicas || typeof replicas !== 'object') {
    return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
  }
  const hasAll = typeof replicas.all === 'number'
  const hasReady = typeof replicas.ready === 'number'
  if (!hasAll && !hasReady) {
    return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
  }

  const all = hasAll ? replicas.all : 0
  const ready = hasReady ? replicas.ready : 0
  const specDesired = getKubeAIDesiredReplicas(resource)

  if (specDesired === undefined) {
    if (all === 0 && ready === 0) {
      return { text: 'Scaled to zero', color: healthColors.neutral, level: 'neutral' }
    }
    if (all > 0 && ready >= all) {
      return { text: `Ready (${ready}/${all} observed)`, color: healthColors.healthy, level: 'healthy' }
    }
    return { text: `Scaling (${ready}/${all} observed)`, color: healthColors.degraded, level: 'degraded' }
  }

  const desired = specDesired

  if (desired === 0 && all === 0 && ready === 0) {
    return { text: 'Scaled to zero', color: healthColors.neutral, level: 'neutral' }
  }
  if (desired === 0 && all > 0) {
    return { text: `Scaling down (${all} → 0)`, color: healthColors.degraded, level: 'degraded' }
  }
  if (all === 0 && desired > 0) {
    return { text: `Awaiting replicas (0/${desired})`, color: healthColors.degraded, level: 'degraded' }
  }
  if (all > desired && ready >= desired) {
    return { text: `Scaling down (${all} → ${desired})`, color: healthColors.degraded, level: 'degraded' }
  }
  if (desired > 0 && ready >= desired) {
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }
  return { text: `Scaling (${ready}/${desired})`, color: healthColors.degraded, level: 'degraded' }
}
