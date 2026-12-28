import type { ResourceRef } from './core'

export interface SveltosDeliveryRollup {
  state: string
  /** A cluster whose profiles or results weren't all readable. */
  partial?: boolean
  worst: string
  reason?: string
  counts: Record<string, number>
}

export interface SveltosResourceFacts {
  results?: {
    rows: SveltosResult[]
    matchNotes?: string[]
    notMatching?: SveltosMatch[]
    unavailable?: boolean
    rollout?: { limit: number; updated: number; updating: number; waiting: number; unreadable?: number; message?: string }
  }
  paused?: boolean
  state: string
  dependencies?: string
  features?: Record<string, string>
  kubeconfigSecret?: string
}

/** A result, or a cluster or profile that isn't matched: that one has only the reason. */
export type SveltosMatch = Partial<SveltosResult> & Pick<SveltosResult, 'target'>

export interface SveltosResult {
  matchReason?: string
  rolloutNote?: string
  target: ResourceRef
  clusterSummary?: ResourceRef
  syncMode?: string
  releases?: { namespace: string; name: string }[]
  state: string
  reason?: string
  outsideMatch?: boolean
}
