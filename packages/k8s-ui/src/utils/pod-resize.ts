import { parseQuantity } from './format'

export type PodResizeConditionState = 'infeasible' | 'error' | 'deferred' | 'in_progress'

export interface PodResizeCondition {
  state: PodResizeConditionState
  label: string
  severity: 'error' | 'warning' | 'neutral'
  message?: string
}

const RESIZE_STATE_RANK: Record<PodResizeConditionState, number> = {
  infeasible: 4,
  error: 3,
  deferred: 2,
  in_progress: 1,
}

/**
 * Returns all active (status === 'True') in-place resize conditions on a Pod,
 * ordered by severity: infeasible, error, deferred, in_progress.
 * Returns an empty list for deleting or terminal Pods (Succeeded / Failed), and
 * skips conditions whose observedGeneration trails metadata.generation (stale
 * conditions after a spec edit or revert).
 */
export function getPodResizeConditions(
  conditions?: any[],
  phase?: string,
  options?: { deletionTimestamp?: string; generation?: number },
): PodResizeCondition[] {
  if (
    options?.deletionTimestamp ||
    phase === 'Succeeded' ||
    phase === 'Failed' ||
    !Array.isArray(conditions)
  ) {
    return []
  }
  const generation = options?.generation
  const active: PodResizeCondition[] = []
  for (const c of conditions) {
    if (c?.status !== 'True') continue
    if (
      typeof generation === 'number' &&
      generation > 0 &&
      typeof c.observedGeneration === 'number' &&
      c.observedGeneration > 0 &&
      c.observedGeneration < generation
    ) {
      continue
    }
    if (c.type === 'PodResizePending') {
      if (c.reason === 'Infeasible') {
        active.push({
          state: 'infeasible',
          label: 'Resize infeasible',
          severity: 'error',
          message: c.message || undefined,
        })
      } else {
        active.push({
          state: 'deferred',
          label: 'Resize deferred',
          severity: 'warning',
          message: c.message || undefined,
        })
      }
    } else if (c.type === 'PodResizeInProgress') {
      if (c.reason === 'Error') {
        active.push({
          state: 'error',
          label: 'Resize error',
          severity: 'error',
          message: c.message || undefined,
        })
      } else {
        active.push({
          state: 'in_progress',
          label: 'Resizing',
          severity: 'neutral',
          message: c.message || undefined,
        })
      }
    }
  }
  return active.sort((a, b) => RESIZE_STATE_RANK[b.state] - RESIZE_STATE_RANK[a.state])
}

export function resourceQuantitiesEqual(a?: string, b?: string): boolean {
  const normA = a?.trim() ?? ''
  const normB = b?.trim() ?? ''
  if (normA === normB) return true
  if (!normA || !normB) return false
  const parsedA = parseQuantity(normA)
  const parsedB = parseQuantity(normB)
  if (parsedA !== null && parsedB !== null) {
    return Math.abs(parsedA - parsedB) <= 1e-12 * Math.max(1, Math.abs(parsedA), Math.abs(parsedB))
  }
  return false
}

export function resourceMapsSemanticallyEqual(
  a?: Record<string, string>,
  b?: Record<string, string>,
): boolean {
  const entriesA = Object.entries(a ?? {}).filter(([, v]) => v !== undefined && v !== '')
  const entriesB = Object.entries(b ?? {}).filter(([, v]) => v !== undefined && v !== '')
  if (entriesA.length !== entriesB.length) return false
  return entriesA.every(([k, v]) => resourceQuantitiesEqual(v, b?.[k]))
}

/**
 * Reports whether applied status.resources differs semantically from desired
 * spec resources. Returns false when status.resources is empty or absent
 * (e.g., clusters or Pods that do not populate status.resources).
 */
export function hasResourceRequirementsDiff(
  desired?: { requests?: Record<string, string>; limits?: Record<string, string> },
  applied?: { requests?: Record<string, string>; limits?: Record<string, string> },
): boolean {
  const hasAppliedRequests = Object.values(applied?.requests ?? {}).some((v) => v !== undefined && v !== '')
  const hasAppliedLimits = Object.values(applied?.limits ?? {}).some((v) => v !== undefined && v !== '')
  if (!hasAppliedRequests && !hasAppliedLimits) return false
  return (
    !resourceMapsSemanticallyEqual(desired?.requests, applied?.requests) ||
    !resourceMapsSemanticallyEqual(desired?.limits, applied?.limits)
  )
}
