// NVIDIA Dynamo (nvidia.com) and KubeAI (kubeai.org/v1) utility functions.

import type { StatusBadge } from './resource-utils'
import { healthColors } from './resource-utils'

const ROLLING_REASONS = new Set(['Progressing', 'Updating', 'Reconciling', 'Scaling', 'Initializing', 'Pending'])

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
  const alphaReady = resource?.status?.readyReplicas
  if (typeof alphaReady === 'number') return alphaReady
  return undefined
}

export function getDynamoGraphDeploymentStatus(resource: any): StatusBadge {
  if (isStaleObservedGeneration(resource)) {
    return { text: 'Updating', color: healthColors.degraded, level: 'degraded' }
  }

  const conditions = Array.isArray(resource?.status?.conditions) ? resource.status.conditions : []
  const ready = conditions.find((c: any) => c?.type === 'Ready' || c?.type === 'Available')
  if (ready?.status === 'False') {
    const reason = typeof ready.reason === 'string' ? ready.reason.trim() : ''
    if (ROLLING_REASONS.has(reason)) {
      return { text: reason, color: healthColors.degraded, level: 'degraded' }
    }
    return { text: reason || 'NotReady', color: healthColors.unhealthy, level: 'unhealthy' }
  }

  const state = String(resource?.status?.state ?? '').trim()
  const lower = state.toLowerCase()
  if (lower === 'successful' || lower === 'ready' || lower === 'running') {
    return { text: state, color: healthColors.healthy, level: 'healthy' }
  }
  if (lower === 'failed' || lower === 'error') {
    return { text: state, color: healthColors.unhealthy, level: 'unhealthy' }
  }
  if (lower === 'pending' || lower === 'updating' || lower === 'progressing' || lower === 'initializing') {
    return { text: state, color: healthColors.degraded, level: 'degraded' }
  }

  if (ready?.status === 'True') {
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
  const conditions = Array.isArray(resource?.status?.conditions) ? resource.status.conditions : []
  const ready = conditions.find((c: any) => c?.type === 'Ready' || c?.type === 'Available')

  if (ready?.status === 'False') {
    const reason = typeof ready.reason === 'string' ? ready.reason.trim() : ''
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
  if (ready?.status === 'True') {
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

// KubeAI Model carries status.replicas.{all, ready} and status.cache.loaded
// (no status.conditions). Desired target comes from spec.replicas and
// spec.minReplicas so missing capacity reads as Awaiting replicas or Scaling,
// while intended zero reads as Scaled to zero.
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
  const specReplicas = typeof resource?.spec?.replicas === 'number' ? Math.max(0, resource.spec.replicas) : 0
  const minReplicas = typeof resource?.spec?.minReplicas === 'number' ? Math.max(0, resource.spec.minReplicas) : 0
  const target = Math.max(specReplicas, minReplicas, all)

  if (target === 0 && all === 0 && ready === 0) {
    return { text: 'Scaled to zero', color: healthColors.neutral, level: 'neutral' }
  }
  if (all === 0 && target > 0) {
    return { text: `Awaiting replicas (0/${target})`, color: healthColors.degraded, level: 'degraded' }
  }
  if (target > 0 && ready >= target) {
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }
  return { text: `Scaling (${ready}/${target})`, color: healthColors.degraded, level: 'degraded' }
}
