import type { ResourceRef } from './core'

export interface SveltosProfileRollup {
  state: string
  worst: string
  counts: Record<string, number>
}

export interface SveltosResourceFacts {
  results?: { rows: SveltosResult[]; unavailable?: boolean }
  paused?: boolean
  state: string
  dependencies?: string
  features?: Record<string, string>
  kubeconfigSecret?: string
}

export interface SveltosResult {
  target: ResourceRef
  clusterSummary?: ResourceRef
  state: string
  reason?: string
  outsideMatch?: boolean
}
