// FluxCD CRD utility functions — extracted from resource-utils.ts

import type { StatusBadge } from './resource-primitives'
import { healthColors, isApiGroup } from './resource-primitives'
import type { FluxCondition } from '../../types/gitops'
import { getFluxDeployedRelease, getFluxHelmChartVersion, getFluxReleasedChartName } from '../../utils/flux-history'

// ============================================================================
// FLUXCD STATUS UTILITIES
// ============================================================================

/**
 * Generic status function for FluxCD resources that follow the standard Ready condition pattern.
 * Works for: GitRepository, OCIRepository, HelmRepository, Alert
 */
export function getFluxResourceStatus(resource: any): StatusBadge {
  const conditions: FluxCondition[] = resource.status?.conditions || []
  const readyCondition = conditions.find((c) => c.type === 'Ready')

  if (resource.spec?.suspend) {
    return { text: 'Suspended', color: healthColors.degraded, level: 'degraded' }
  }
  if (readyCondition?.status === 'True') {
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }
  if (readyCondition?.status === 'False') {
    return { text: 'Not Ready', color: healthColors.unhealthy, level: 'unhealthy' }
  }
  return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
}

// Aliases for specific resource types (all use the same logic)
export const getGitRepositoryStatus = getFluxResourceStatus
export const getOCIRepositoryStatus = getFluxResourceStatus
export const getHelmRepositoryStatus = getFluxResourceStatus
export const getFluxAlertStatus = getFluxResourceStatus

/**
 * Kustomization has additional Healthy condition check
 */
export function getKustomizationStatus(ks: any): StatusBadge {
  const conditions: FluxCondition[] = ks.status?.conditions || []
  const readyCondition = conditions.find((c) => c.type === 'Ready')
  const healthyCondition = conditions.find((c) => c.type === 'Healthy')

  if (ks.spec?.suspend) {
    return { text: 'Suspended', color: healthColors.degraded, level: 'degraded' }
  }
  if (readyCondition?.status === 'True') {
    // Check health condition for more nuanced status
    if (healthyCondition?.status === 'False') {
      return { text: 'Unhealthy', color: healthColors.degraded, level: 'degraded' }
    }
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }
  if (readyCondition?.status === 'False') {
    return { text: 'Not Ready', color: healthColors.unhealthy, level: 'unhealthy' }
  }
  return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
}

/**
 * HelmRelease has Released condition and remediation detection
 */
export function getFluxHelmReleaseStatus(hr: any): StatusBadge {
  const conditions: FluxCondition[] = hr.status?.conditions || []
  const readyCondition = conditions.find((c) => c.type === 'Ready')
  const releasedCondition = conditions.find((c) => c.type === 'Released')

  if (hr.spec?.suspend) {
    return { text: 'Suspended', color: healthColors.degraded, level: 'degraded' }
  }
  if (readyCondition?.status === 'True') {
    return { text: 'Ready', color: healthColors.healthy, level: 'healthy' }
  }
  if (readyCondition?.status === 'False') {
    // Check if it's a remediation in progress
    const reason = readyCondition?.reason || ''
    if (reason.includes('Remediation') || reason.includes('Retry')) {
      return { text: 'Remediating', color: healthColors.degraded, level: 'degraded' }
    }
    return { text: 'Failed', color: healthColors.unhealthy, level: 'unhealthy' }
  }
  // Ready=Unknown is an install or upgrade in flight; Released still describes
  // the previous revision then, so it only stands in when Ready is absent.
  if (readyCondition?.status === 'Unknown') {
    return { text: readyCondition.reason || 'Reconciling', color: healthColors.unknown, level: 'unknown' }
  }
  if (releasedCondition?.status === 'True') {
    return { text: 'Released', color: healthColors.healthy, level: 'healthy' }
  }
  return { text: 'Unknown', color: healthColors.unknown, level: 'unknown' }
}

/**
 * Last diagnostic message for a HelmRelease — surfaces dependency-wait vs install/upgrade failure
 * vs test failure, which is otherwise hidden inside conditions. Returns '' for healthy releases
 * (Ready=True) so the table column stays quiet on a green cluster.
 */
export function getFluxHelmReleaseMessage(hr: any): string {
  const conditions: FluxCondition[] = hr.status?.conditions || []
  const readyCondition = conditions.find((c) => c.type === 'Ready')
  if (readyCondition?.status === 'True') return ''
  if (readyCondition?.message) return readyCondition.message
  const releasedCondition = conditions.find((c) => c.type === 'Released')
  return releasedCondition?.message || ''
}

// ============================================================================
// FLUXCD TABLE CELL UTILITIES
// ============================================================================

export function getGitRepositoryUrl(repo: any): string {
  return repo.spec?.url || '-'
}

export function getGitRepositoryRef(repo: any): string {
  const ref = repo.spec?.ref
  if (!ref) return '-'
  if (ref.branch) return ref.branch
  if (ref.tag) return ref.tag
  if (ref.semver) return ref.semver
  if (ref.commit) return ref.commit.substring(0, 7)
  return '-'
}

export function getGitRepositoryRevision(repo: any): string {
  const artifact = repo.status?.artifact
  if (!artifact?.revision) return '-'
  // Format: "branch@sha1:abc123..." or just "sha1:abc123"
  const rev = artifact.revision
  const shaMatch = rev.match(/sha1:([a-f0-9]+)/)
  if (shaMatch) return shaMatch[1].substring(0, 7)
  return rev.substring(0, 12)
}

export function getOCIRepositoryUrl(repo: any): string {
  return repo.spec?.url || '-'
}

export function getOCIRepositoryRef(repo: any): string {
  const ref = repo.spec?.ref
  if (!ref) return '-'
  if (ref.tag) return ref.tag
  if (ref.semver) return ref.semver
  if (ref.digest) return ref.digest.substring(0, 12)
  return '-'
}

export function getOCIRepositoryRevision(repo: any): string {
  const artifact = repo.status?.artifact
  if (!artifact?.revision) return '-'
  // Usually a digest like "sha256:abc123..."
  const rev = artifact.revision
  if (rev.startsWith('sha256:')) return rev.substring(7, 19)
  return rev.substring(0, 12)
}

export function getHelmRepositoryUrl(repo: any): string {
  return repo.spec?.url || '-'
}

export function getHelmRepositoryType(repo: any): string {
  return repo.spec?.type || 'default'
}

export function getKustomizationSource(ks: any): string {
  const ref = ks.spec?.sourceRef
  if (!ref) return '-'
  return `${ref.kind}/${ref.name}`
}

export function getKustomizationPath(ks: any): string {
  return ks.spec?.path || './'
}

export function getKustomizationInventory(ks: any): number {
  return ks.status?.inventory?.entries?.length || 0
}

/** The installed chart, which the Version column belongs to; the spec may already name another one, or a path. */
export function getFluxHelmReleaseChart(hr: any): string {
  return getFluxReleasedChartName(hr) || hr.spec?.chart?.spec?.chart || '-'
}

/**
 * The Helm release name the spec implies. Mirrors FluxHelmTarget in pkg/gitops, except for the
 * hash that ends a name over 53 characters: it is read from the release history, else elided.
 */
export function getFluxHelmReleaseName(hr: any): string {
  const { releaseName, targetNamespace } = hr.spec ?? {}
  if (releaseName) return releaseName
  const name = [targetNamespace, hr.metadata?.name].filter(Boolean).join('-')
  if (name.length <= 53) return name
  const prefix = `${name.slice(0, 40)}-`
  const history = Array.isArray(hr.status?.history) ? hr.status.history : []
  return history.find((entry: any) => entry?.name?.startsWith(prefix))?.name ?? `${prefix}…`
}

export function getFluxHelmReleaseVersion(hr: unknown): string {
  return getFluxHelmChartVersion(hr) || '-'
}

export function getFluxHelmReleaseRevision(hr: unknown): number {
  return getFluxDeployedRelease(hr)?.version ?? 0
}

export function getFluxAlertProvider(alert: any): string {
  const ref = alert.spec?.providerRef
  if (!ref) return '-'
  return ref.name || '-'
}

export function getFluxAlertEventCount(alert: any): number {
  return alert.spec?.eventSources?.length || 0
}

// ============================================================================
// ExternalArtifact (source.toolkit.fluxcd.io) and ArtifactGenerator
// (source.extensions.fluxcd.io): artifacts a generator composes from sources.
// ============================================================================

export const getExternalArtifactStatus = getFluxResourceStatus

// source-watcher pauses a generator with an annotation rather than
// spec.suspend, and keeps its last Ready condition while paused.
export function isArtifactGeneratorPaused(ag: any): boolean {
  return String(ag?.metadata?.annotations?.['source.extensions.fluxcd.io/reconcile'] ?? '').toLowerCase() === 'disabled'
}

export function getArtifactGeneratorStatus(ag: any): StatusBadge {
  if (isArtifactGeneratorPaused(ag)) return { text: 'Suspended', color: healthColors.degraded, level: 'degraded' }
  return getFluxResourceStatus(ag)
}

export function getExternalArtifactRevision(ea: any): string {
  return ea.status?.artifact?.revision || ''
}

export function getExternalArtifactGenerator(ea: any): string {
  const ref = ea.spec?.sourceRef
  if (ref?.kind !== 'ArtifactGenerator') return ''
  if (ref.apiVersion && !isApiGroup(ref.apiVersion, 'source.extensions.fluxcd.io')) return ''
  return ref.name || ''
}

// Another controller can produce an ExternalArtifact; it names itself in
// spec.sourceRef, which is what the CRD's own Source column shows.
export function getExternalArtifactProducer(ea: any): string {
  const ref = ea.spec?.sourceRef
  return ref?.kind && ref?.name ? `${ref.kind}/${ref.name}` : ''
}

// Digest revisions ("latest@sha256:…") read as the tag and 12 hex chars.
export function shortArtifactRevision(revision: string): string {
  const at = revision.indexOf('@sha256:')
  return at >= 0 ? `${revision.slice(0, at)}@${revision.slice(at + 8, at + 20)}` : revision
}

export function getArtifactGeneratorSources(ag: any): string {
  const sources: any[] = ag.spec?.sources || []
  return sources
    .filter((s) => s?.kind && s?.name)
    .map((s) => `${s.alias ? `${s.alias}→` : ''}${s.kind}/${s.name}`)
    .join(', ')
}

// The generated ExternalArtifacts in the inventory, or undefined when Radar
// can't read one. source-watcher 2.3 also records the Namespaces it manages
// there; entries from earlier versions carry no kind.
export function getArtifactGeneratorArtifacts(ag: any): any[] | undefined {
  const inventory = ag.status?.inventory
  if (!Array.isArray(inventory)) return undefined
  return inventory.filter((e) => e && (!e.kind || e.kind === 'ExternalArtifact'))
}

export function getArtifactGeneratorCount(ag: any): number | undefined {
  return getArtifactGeneratorArtifacts(ag)?.length
}
