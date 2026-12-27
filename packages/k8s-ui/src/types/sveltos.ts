import type { ResourceRef } from './core'

export interface SveltosProfileRollup {
  state: string
  worst: string
  counts: Record<string, number>
}

export interface SveltosResourceFacts {
  results?: {
    rows: SveltosResult[]
    unavailable?: boolean
    rollout?: { limit: number; updated: number; updating: number; waiting: number; unreadable?: number; message?: string }
  }
  paused?: boolean
  state: string
  dependencies?: string
  features?: Record<string, string>
  kubeconfigSecret?: string
}

export interface SveltosResult {
  rolloutNote?: string
  target: ResourceRef
  clusterSummary?: ResourceRef
  state: string
  reason?: string
  outsideMatch?: boolean
}
