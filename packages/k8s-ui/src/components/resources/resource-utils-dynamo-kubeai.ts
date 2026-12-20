// NVIDIA Dynamo (nvidia.com) and KubeAI (kubeai.org/v1) utility functions.

import type { StatusBadge } from './resource-utils'
import { healthColors } from './resource-utils'

export function isDynamoGraphDeployment(data: any): boolean {
  return data?.apiVersion === 'nvidia.com/v1beta1' || data?.apiVersion === 'nvidia.com/v1alpha1'
}

export function isDynamoComponentDeployment(data: any): boolean {
  return data?.apiVersion === 'nvidia.com/v1beta1' || data?.apiVersion === 'nvidia.com/v1alpha1'
}

export function isKubeAIModel(data: any): boolean {
  return data?.apiVersion === 'kubeai.org/v1'
}

export function getDynamoGraphDeploymentStatus(resource: any): StatusBadge {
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

  const conditions = Array.isArray(resource?.status?.conditions) ? resource.status.conditions : []
  const ready = conditions.find((c: any) => c?.type === 'Ready' || c?.type === 'Available')
  if (ready?.status === 'True') {
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }
  if (ready?.status === 'False') {
    return { text: ready.reason || 'NotReady', color: healthColors.unhealthy, level: 'unhealthy' }
  }
  return { text: state || 'Unknown', color: healthColors.unknown, level: 'unknown' }
}

export function getDynamoComponentDeploymentStatus(resource: any): StatusBadge {
  const conditions = Array.isArray(resource?.status?.conditions) ? resource.status.conditions : []
  const ready = conditions.find((c: any) => c?.type === 'Ready' || c?.type === 'Available')
  if (ready?.status === 'True') {
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }
  if (ready?.status === 'False') {
    return { text: ready.reason || 'NotReady', color: healthColors.unhealthy, level: 'unhealthy' }
  }
  const desired = resource?.spec?.replicas
  const readyReplicas = resource?.status?.readyReplicas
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
// (no status.conditions). Scale-to-zero is an intentional healthy/idle state.
export function getKubeAIModelStatus(resource: any): StatusBadge {
  const replicas = resource?.status?.replicas
  if (replicas && typeof replicas === 'object') {
    const all = Number(replicas.all ?? 0)
    const ready = Number(replicas.ready ?? 0)
    if (all === 0 && ready === 0) {
      return { text: 'Scaled to zero', color: healthColors.neutral, level: 'neutral' }
    }
    if (all > 0 && ready >= all) {
      return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
    }
    return { text: `Scaling (${ready}/${all})`, color: healthColors.degraded, level: 'degraded' }
  }
  return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
}
