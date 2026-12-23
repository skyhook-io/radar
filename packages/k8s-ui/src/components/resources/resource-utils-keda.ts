// KEDA CRD utility functions

import type { StatusBadge } from './resource-utils'
import { healthColors } from './resource-utils'
import { isApiGroup } from './resource-primitives'
import type { ConditionTone } from '../ui/drawer-components'

// ============================================================================
// SHARED HELPERS
// ============================================================================

function extractTriggerTypes(resource: any): string {
  const triggers = resource.spec?.triggers || []
  if (triggers.length === 0) return '-'
  const types = [...new Set(triggers.map((t: any) => t.type).filter(Boolean))] as string[]
  if (types.length > 3) return `${types.slice(0, 3).join(', ')} +${types.length - 3}`
  return types.join(', ') || '-'
}

// ============================================================================
// PAUSE STATE — mirrors pkg/health/keda.go, shared vectors in
// pkg/health/testdata/keda.json
// ============================================================================

export const KEDA_PAUSED_ANNOTATION = 'autoscaling.keda.sh/paused'
export const KEDA_PAUSED_REPLICAS_ANNOTATION = 'autoscaling.keda.sh/paused-replicas'
export const KEDA_PAUSED_SCALE_IN_ANNOTATION = 'autoscaling.keda.sh/paused-scale-in'
export const KEDA_PAUSED_SCALE_OUT_ANNOTATION = 'autoscaling.keda.sh/paused-scale-out'

export interface KedaPause {
  /** Stops scaling in both directions. */
  full: boolean
  /** Count KEDA is asked to hold. Undefined when there is none or it is unreadable. */
  replicas?: number
  /** The count annotation isn't a whole number of 0 or more. */
  replicasUnreadable: boolean
  /** KEDA's status records the requested count. Some versions, including 2.18 and 2.19, can leave out one the workload already runs. */
  replicasReported: boolean
  scaleIn: boolean
  scaleOut: boolean
  /** KEDA's status confirms the requested pause. A failed check never confirms one: KEDA reports Paused before it has finished. */
  reported: boolean
  /** No annotation pauses scaling any more, but KEDA still reports a pause. */
  resumeRequested: boolean
}

function conditionStatus(resource: any, type: string): string | undefined {
  return resource?.status?.conditions?.find((c: any) => c?.type === type)?.status
}

export function kedaCheckFailed(resource: any): boolean {
  return conditionStatus(resource, 'Ready') === 'False'
}

/** The values KEDA (Go's strconv.ParseBool) reads as false. It counts anything it can't parse as true. */
const FALSE_VALUES = new Set(['0', 'f', 'F', 'false', 'False', 'FALSE'])

/** The pause annotations in effect. KEDA scales freely again only once all of them are gone. */
export function kedaPauseAnnotations(resource: any): string[] {
  const annotations: Record<string, string> = resource?.metadata?.annotations ?? {}
  const keys = resource?.kind === 'ScaledObject'
    ? [KEDA_PAUSED_ANNOTATION, KEDA_PAUSED_REPLICAS_ANNOTATION, KEDA_PAUSED_SCALE_IN_ANNOTATION, KEDA_PAUSED_SCALE_OUT_ANNOTATION]
    : [KEDA_PAUSED_ANNOTATION]
  // The count's key alone pauses, whatever its value, and wins over paused: "false".
  return keys.filter((key) => key in annotations && (key === KEDA_PAUSED_REPLICAS_ANNOTATION || !FALSE_VALUES.has(annotations[key])))
}

export function getKedaPause(resource: any): KedaPause {
  const pause: KedaPause = { full: false, replicasUnreadable: false, replicasReported: false, scaleIn: false, scaleOut: false, reported: false, resumeRequested: false }
  if (!isApiGroup(resource?.apiVersion, 'keda.sh')) return pause
  if (resource.kind !== 'ScaledObject' && resource.kind !== 'ScaledJob') return pause

  const inEffect = kedaPauseAnnotations(resource)
  const holdsCount = inEffect.includes(KEDA_PAUSED_REPLICAS_ANNOTATION)
  pause.full = holdsCount || inEffect.includes(KEDA_PAUSED_ANNOTATION)
  pause.scaleIn = inEffect.includes(KEDA_PAUSED_SCALE_IN_ANNOTATION)
  pause.scaleOut = inEffect.includes(KEDA_PAUSED_SCALE_OUT_ANNOTATION)
  if (holdsCount) {
    const raw = resource.metadata.annotations[KEDA_PAUSED_REPLICAS_ANNOTATION]
    const count = /^[+-]?\d+$/.test(raw) ? Number(raw) : NaN
    if (count >= 0 && count <= 2147483647) pause.replicas = Math.abs(count)
    else pause.replicasUnreadable = true
  }

  // KEDA sets the same Paused=True for a full and a one-way pause.
  const paused = conditionStatus(resource, 'Paused') === 'True'
  pause.replicasReported = pause.replicas !== undefined && resource.status?.pausedReplicaCount === pause.replicas
  // KEDA before 2.11 has no Paused condition, only the count.
  if (pause.full || pause.scaleIn || pause.scaleOut) pause.reported = (paused || pause.replicasReported) && !kedaCheckFailed(resource)
  else pause.resumeRequested = paused
  return pause
}

/**
 * The pause or fallback state to show, or null when Ready and Active should
 * decide. A failed check outranks any pause, and an active fallback outranks
 * both. Once KEDA has applied a full pause, a fallback no longer changes the
 * replica count.
 */
export function getKedaScalerStatus(resource: any): StatusBadge | null {
  if (!isApiGroup(resource?.apiVersion, 'keda.sh')) return null
  const pause = getKedaPause(resource)
  const badge = (text: string): StatusBadge => ({ text, color: healthColors.neutral, level: 'neutral' })
  if (!kedaScalingStopped(resource) && conditionStatus(resource, 'Fallback') === 'True') {
    return { text: 'Fallback', color: healthColors.unhealthy, level: 'unhealthy' }
  }
  if (kedaCheckFailed(resource)) return null
  if (pause.resumeRequested) return badge('Resume requested')
  if (!pause.full && !pause.scaleIn && !pause.scaleOut) return null
  if (!pause.reported) return badge('Pause requested')
  if (pause.full) return badge('Paused')
  if (pause.scaleIn && pause.scaleOut) return badge('Scale-in/out paused')
  return badge(pause.scaleIn ? 'Scale-in paused' : 'Scale-out paused')
}

/** KEDA has applied a full pause, even if its last check failed. Its scaling conditions say nothing useful then. */
export function kedaScalingStopped(resource: any): boolean {
  const pause = getKedaPause(resource)
  return pause.full && (pause.replicasReported || conditionStatus(resource, 'Paused') === 'True')
}

/**
 * Condition tones for a ScaledObject or ScaledJob. Not being paused and having
 * no active trigger are resting states, and the scaling conditions keep their
 * last values during a full pause.
 */
export function kedaConditionTone(resource: any): (condition: any) => ConditionTone | undefined {
  const stopped = kedaScalingStopped(resource)
  return (condition) => {
    if (condition?.type === 'Paused') return 'neutral'
    if (condition?.type === 'Active' && condition.status === 'False') return 'neutral'
    if (stopped && ['Active', 'HPAActive', 'Fallback'].includes(condition?.type)) return 'neutral'
    return undefined
  }
}

// ============================================================================
// KEDA SCALEDOBJECT UTILITIES
// ============================================================================

export function getScaledObjectStatus(resource: any): StatusBadge {
  const scaler = getKedaScalerStatus(resource)
  if (scaler) return scaler

  const conditions = resource.status?.conditions || []

  // Check Ready condition
  const readyCond = conditions.find((c: any) => c.type === 'Ready')
  if (readyCond?.status === 'False') {
    return { text: readyCond.reason || 'NotReady', color: healthColors.unhealthy, level: 'unhealthy' }
  }

  // Check Active condition
  const activeCond = conditions.find((c: any) => c.type === 'Active')
  if (activeCond?.status === 'True') {
    return { text: 'Active', color: healthColors.healthy, level: 'healthy' }
  }
  if (activeCond?.status === 'False') {
    // Idle is the normal resting state of a scaler with no triggers firing
    // (like a CronJob waiting for its next run), not a fault.
    return { text: 'Idle', color: healthColors.neutral, level: 'neutral' }
  }

  if (readyCond?.status === 'True') {
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }

  return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
}

export function getScaledObjectTarget(resource: any): string {
  const ref = resource.spec?.scaleTargetRef
  if (!ref) return '-'
  return `${ref.kind || 'Deployment'}/${ref.name}`
}

export function getScaledObjectTargetKind(resource: any): string {
  return resource.spec?.scaleTargetRef?.kind || 'Deployment'
}

export function getScaledObjectTargetName(resource: any): string {
  return resource.spec?.scaleTargetRef?.name || '-'
}

export function getScaledObjectReplicas(resource: any): string {
  const min = resource.spec?.minReplicaCount ?? 0
  const max = resource.spec?.maxReplicaCount ?? '-'
  const idle = resource.spec?.idleReplicaCount
  const parts = [`${min}-${max}`]
  if (idle !== undefined) parts.push(`idle: ${idle}`)
  return parts.join(' ')
}

export function getScaledObjectTriggers(resource: any): Array<{ type: string; name?: string; metadata?: Record<string, string>; authenticationRef?: { name: string; kind?: string } }> {
  return (resource.spec?.triggers || []).map((t: any) => ({
    type: t.type,
    name: t.name,
    metadata: t.metadata,
    ...(t.authenticationRef ? { authenticationRef: { name: t.authenticationRef.name, kind: t.authenticationRef.kind } } : {}),
  }))
}

export function getScaledObjectTriggerTypes(resource: any): string {
  return extractTriggerTypes(resource)
}

export function getScaledObjectTriggerCount(resource: any): number {
  return (resource.spec?.triggers || []).length
}

export function getScaledObjectHpaName(resource: any): string {
  return resource.status?.hpaName || '-'
}

export function getScaledObjectPollingInterval(resource: any): number {
  return resource.spec?.pollingInterval ?? 30
}

export function getScaledObjectCooldownPeriod(resource: any): number {
  return resource.spec?.cooldownPeriod ?? 300
}

// ============================================================================
// KEDA SCALEDJOB UTILITIES
// ============================================================================

export function getScaledJobStatus(resource: any): StatusBadge {
  const scaler = getKedaScalerStatus(resource)
  if (scaler) return scaler

  const conditions = resource.status?.conditions || []

  const readyCond = conditions.find((c: any) => c.type === 'Ready')
  // A non-operational scaler (Ready=False) is unhealthy and must take precedence
  // over the Idle branch — otherwise a broken-and-idle ScaledJob hides as benign.
  if (readyCond?.status === 'False') {
    return { text: readyCond.reason || 'NotReady', color: healthColors.unhealthy, level: 'unhealthy' }
  }

  // Check Active BEFORE falling back to Ready=True: an operational scaler with no
  // jobs running (Active=False) is intentionally idle → sky, not the green of a
  // busy one. (Ready=True first would make Idle unreachable.) Mirrors
  // getScaledObjectStatus.
  const activeCond = conditions.find((c: any) => c.type === 'Active')
  if (activeCond?.status === 'True') {
    return { text: 'Active', color: healthColors.healthy, level: 'healthy' }
  }
  if (activeCond?.status === 'False') {
    return { text: 'Idle', color: healthColors.neutral, level: 'neutral' }
  }

  if (readyCond?.status === 'True') {
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }

  return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
}

export function getScaledJobTarget(resource: any): string {
  return resource.spec?.jobTargetRef?.name || '-'
}

export function getScaledJobStrategy(resource: any): string {
  return resource.spec?.scalingStrategy?.strategy || 'default'
}

export function getScaledJobTriggerCount(resource: any): number {
  return (resource.spec?.triggers || []).length
}

export function getScaledJobTriggers(resource: any): Array<{ type: string; name?: string; metadata?: Record<string, string>; authenticationRef?: { name: string; kind?: string } }> {
  return (resource.spec?.triggers || []).map((t: any) => ({
    type: t.type,
    name: t.name,
    metadata: t.metadata,
    ...(t.authenticationRef ? { authenticationRef: { name: t.authenticationRef.name, kind: t.authenticationRef.kind } } : {}),
  }))
}

export function getScaledJobTriggerTypes(resource: any): string {
  return extractTriggerTypes(resource)
}

// ============================================================================
// KEDA TRIGGERAUTHENTICATION UTILITIES
// ============================================================================

export function getTriggerAuthSecretRefCount(resource: any): number {
  return (resource.spec?.secretTargetRef || []).length
}

export function getTriggerAuthEnvCount(resource: any): number {
  return (resource.spec?.env || []).length
}

export function getTriggerAuthHasVault(resource: any): boolean {
  return !!resource.spec?.hashiCorpVault
}

export function getTriggerAuthSecretRefs(resource: any): Array<{ parameter: string; name: string; key: string }> {
  return (resource.spec?.secretTargetRef || []).map((r: any) => ({
    parameter: r.parameter || '',
    name: r.name || '',
    key: r.key || '',
  }))
}

export function getTriggerAuthEnvVars(resource: any): Array<{ parameter: string; name: string; containerName?: string }> {
  return (resource.spec?.env || []).map((e: any) => ({
    parameter: e.parameter || '',
    name: e.name || '',
    containerName: e.containerName,
  }))
}
