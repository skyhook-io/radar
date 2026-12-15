import type { ArchEdge, ArchEdgeKind, ArchLayer, ArchNode } from '../architectureTypes'

export const NODE_W = 244
export const ENTRY_NODE_W = 296
export const NODE_H = 78
export const DOMAIN_CARD_W = 248
export const DOMAIN_CARD_H = 92
export const DOMAIN_PAD_X = 28
export const DOMAIN_PAD_TOP = 56
export const DOMAIN_PAD_BOTTOM = 28
export const MIN_DOMAIN_W = 350
export const MAX_GRAPH_NODES = 220
export const MAX_EXPAND_ALL_NODES = 450
export const MAX_OVERVIEW_DOMAINS = 32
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
    case 'traffic-community':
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
  if (e.protocol) parts.push(e.protocol)
  if (e.kind === 'observed' && e.observed) {
    if (e.observed.requestRate && e.observed.requestRate > 0) {
      parts.push(`${e.observed.requestRate.toFixed(1)}/s`)
    } else if (e.observed.connections && e.observed.connections > 0) {
      parts.push(`${e.observed.connections} conn`)
    }
  }
  if (e.contracted && e.via && e.via.length > 0) {
    parts.push(`via ${e.via[0]}`)
  }
  return parts.length > 0 ? parts.join(' · ') : undefined
}

export function mapExportStatus(status: string): 'healthy' | 'degraded' | 'unhealthy' | 'unknown' {
  if (status === 'healthy' || status === 'degraded' || status === 'unhealthy') return status
  return 'unknown'
}
