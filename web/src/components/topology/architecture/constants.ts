import type { ArchEdge, ArchEdgeKind, ArchLayer, ArchNode } from '../architectureTypes'

export const NODE_W = 244
const ENTRY_NODE_W = 296
export const NODE_H = 78
export const DOMAIN_PAD_X = 28
export const DOMAIN_PAD_TOP = 56
export const DOMAIN_PAD_BOTTOM = 28
export const MIN_DOMAIN_W = 350
export const MAX_GRAPH_NODES = 220
export const MAX_EXPAND_ALL_NODES = 450
export const FAST_ELK_NODE_THRESHOLD = 36
export const MACRO_LOD_ZOOM = 0.42

export function nodeWidth(n: ArchNode): number {
  return n.layer === 'entry' ? ENTRY_NODE_W : NODE_W
}

export function roleDisplayName(layer: ArchLayer): string {
  switch (layer) {
    case 'entry':
      return 'Public Entry'
    case 'service':
      return 'App Service'
    case 'worker':
      return 'Background Worker'
    case 'data':
      return 'Data Store'
    case 'external':
      return 'External Service'
    case 'platform':
      return 'Infrastructure'
  }
}

export function edgeKindDisplay(kind: ArchEdgeKind): { label: string; short: string; tip: string } {
  switch (kind) {
    case 'observed':
      return {
        label: 'Live traffic',
        short: 'Live',
        tip: 'Observed directly from live cluster network traffic (Hubble, Istio, etc.)',
      }
    case 'config':
      return {
        label: 'Routing rules',
        short: 'Route',
        tip: 'Configured via Kubernetes Ingress, Gateway HTTPRoute, or LoadBalancer rules',
      }
    case 'inferred':
      return {
        label: 'Inferred links',
        short: 'Inferred',
        tip: 'Inferred from environment variables, ConfigMaps, or transitive paths across hidden infrastructure',
      }
  }
}

export function domainSourceLabel(source: string): string | null {
  switch (source) {
    case 'namespace':
      return null // Plain namespace needs no extra label pill
    case 'helm':
      return 'Helm'
    case 'gitops':
      return 'GitOps'
    case 'part-of':
      return 'App group'
    case 'dependency-community':
      return 'Auto-grouped'
    case 'namespace-prefix':
      return 'Grouped'
    case 'declaration':
      return 'Custom'
    case 'infrastructure':
      return 'Infra'
    default:
      return source
  }
}

export function statusDotClass(status: string): string {
  switch (status) {
    case 'healthy':
      return 'bg-emerald-500'
    case 'degraded':
      return 'bg-amber-500'
    case 'unhealthy':
      return 'bg-red-500'
    default:
      return 'bg-slate-400'
  }
}

export function formatEdgeLabel(e: ArchEdge): string | undefined {
  const parts: string[] = []
  if (e.kind === 'observed' && e.observed) {
    const rate = e.observed.requestRate ?? 0
    const conns = e.observed.connections ?? 0
    const errRate = e.observed.errorRate ?? 0
    const lat = e.observed.latencyP95Ms ?? 0
    if (rate > 0) {
      parts.push(rate >= 10 ? `${Math.round(rate)} rps` : `${rate.toFixed(1)} rps`)
    } else if (conns > 0) {
      parts.push(`${conns} conn`)
    } else if (e.protocol) {
      parts.push(e.protocol)
    }
    if (rate > 0 && errRate > 0) {
      parts.push(`${((errRate / rate) * 100).toFixed(1)}% err`)
    }
    if (lat > 0) {
      parts.push(`max p95 ${Math.round(lat)}ms`)
    }
  } else if (e.protocol) {
    parts.push(e.protocol)
  }
  if (e.contracted && e.via && e.via.length > 0) {
    parts.push(`via ${e.via[0]}`)
  }
  return parts.length > 0 ? parts.join(' · ') : undefined
}

export function observedEdgeColor(e: ArchEdge): string {
  const health = e.observed?.health
  const lat = e.observed?.latencyP95Ms ?? 0
  if (health === 'error') return 'var(--color-error, #EF4444)'
  if (health === 'warning' || lat >= 250) return 'var(--color-warning, #F59E0B)'
  return 'var(--accent)'
}

export function observedEdgeWidth(e: ArchEdge, maxRate: number, maxConns: number): number {
  const rate = e.observed?.requestRate ?? 0
  const conns = e.observed?.connections ?? 0
  const norm = maxRate > 0 ? rate / maxRate : maxConns > 0 ? conns / maxConns : 0.25
  return Number((2 + norm * 2.2).toFixed(1))
}

export function isHotObservedEdge(e: ArchEdge): boolean {
  if (e.kind !== 'observed' || !e.observed) return false
  return (
    e.observed.health === 'error' ||
    e.observed.health === 'warning' ||
    (e.observed.latencyP95Ms ?? 0) >= 250
  )
}

export function mapExportStatus(status: string): 'healthy' | 'degraded' | 'unhealthy' | 'unknown' {
  if (status === 'healthy' || status === 'degraded' || status === 'unhealthy') return status
  return 'unknown'
}
