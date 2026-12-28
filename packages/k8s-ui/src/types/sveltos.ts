import type { ResourceRef } from './core'

export interface SveltosDeliveryRollup {
  state: string
  /** A cluster whose profiles or results weren't all readable. */
  partial?: boolean
  worst: string
  reason?: string
  counts: Record<string, number>
}

export interface SveltosPendingChange {
  featureID: string
  reason: string
  kind?: string
  namespace?: string
  name?: string
  required?: boolean
  change?: string
  detail?: string
  message?: string
  clusters: number
}

export interface SveltosResumePreview {
  changedFields?: string[]
  pending?: SveltosPendingChange[]
  joining?: ResourceRef[]
  leaving?: (ResourceRef & { keepsResources?: boolean })[]
  stillPaused?: number
  unreadable?: number
  matchesIncomplete?: boolean
  omittedChanges?: number
  /** `targets` names the first few of `clusters`. */
  removals?: { kind: string; name: string; namespace?: string; local?: boolean; clusters: number; targets: ResourceRef[] }[]
  omittedRemovals?: number
  comparisonIncomplete?: boolean
  truncated?: boolean
}

export interface SveltosPlan {
  counts: Record<string, number>
  releases?: Record<string, number>
  objects?: {
    source: string
    action: string
    group?: string
    kind: string
    namespace?: string
    name: string
    chartVersion?: string
  }[]
}

export interface SveltosResourceFacts {
  results?: {
    partialSummaries?: boolean
    plans?: Record<string, SveltosPlan>
    resume?: SveltosResumePreview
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
  preview?: { previousMode?: boolean; pullUpgrade?: boolean; leavePolicies?: boolean; oldest?: string; newest?: string; state?: string; report?: string; plan?: string }
  matchReason?: string
  rolloutNote?: string
  target: ResourceRef
  blockers?: { object?: string; profile: ResourceRef; clusterSummary?: ResourceRef }[]
  clusterSummary?: ResourceRef
  syncMode?: string
  releases?: { namespace: string; name: string }[]
  state: string
  reason?: string
  outsideMatch?: boolean
}
