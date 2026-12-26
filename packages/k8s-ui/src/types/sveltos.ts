import type { ResourceRef } from './core'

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
  summary?: string
  state: string
  reason?: string
  outsideMatch?: boolean
}
