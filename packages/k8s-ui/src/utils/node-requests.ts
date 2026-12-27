import type { Certainty } from '../components/facts/certainty'
import type { ResourceReadCoverage } from '../types/resource-coverage'
import { pluralize } from './pluralize'
import { primaryCoverageGapCode } from './resource-coverage'

function hiddenNamespaceCountForCode(coverage: ResourceReadCoverage, code: string | undefined): number | undefined {
  if (!code) return undefined
  let count = 0
  let hasKnown = false
  for (const gap of coverage.gaps) {
    if (gap.code !== code) continue
    if (gap.namespaces && !gap.namespaces.extent && gap.namespaces.count !== undefined && gap.namespaces.count > 0) {
      count += gap.namespaces.count
      hasKnown = true
    }
  }
  return hasKnown ? count : undefined
}

/** Why a per-node sum of Pods is a lower bound or unknown, for a tooltip. */
export function describeNodePodCoverage(
  certainty: Certainty,
  coverage: ResourceReadCoverage,
  upToMore?: number,
): string {
  const gapCode = primaryCoverageGapCode(coverage)
  if (certainty === 'unknown') {
    switch (gapCode) {
      case 'user_forbidden':
      case 'user_no_namespace_access':
        return 'Pods could not be read — your permissions exclude listing pods on this cluster.'
      case 'user_namespace_not_visible':
        return "Pods could not be read — no namespaces are visible to you on this cluster."
      case 'outside_namespace_pin':
        return 'Pods could not be read — Radar is pinned to another namespace with --namespace-scope.'
      case 'user_permission_check_failed':
        return 'Pods could not be read — pod permissions could not be verified.'
      case 'radar_forbidden':
      case 'radar_kind_not_collected':
      case 'radar_namespace_not_collected':
        return "Pods could not be read — Radar's collector cannot list pods on this cluster."
      case 'radar_credentials_rejected':
        return "Pods could not be read — Kubernetes rejected Radar's credentials for pods."
      case 'kind_sync_pending':
      case 'kind_sync_timed_out':
        return 'Pods are still loading on this cluster.'
      case 'list_too_large':
        return 'There are too many pods to add up for every node in one list. Open a node to see its pods and requests.'
      default:
        return 'Pods could not be read on this cluster.'
    }
  }

  const tail = upToMore !== undefined && upToMore > 0
    ? `; up to ${upToMore} more within allocatable`
    : ''
  const missingCount = hiddenNamespaceCountForCode(coverage, gapCode)

  if (coverage.narrowedBy?.includes('namespace_pin')) {
    return `Radar is pinned with --namespace-scope; pods in other namespaces are excluded${tail}.`
  }
  if (missingCount !== undefined) {
    if (gapCode === 'user_forbidden' || gapCode === 'user_namespace_not_visible') {
      return `Pods in ${pluralize(missingCount, 'namespace')} aren't visible to you${tail}.`
    }
    if (gapCode === 'kind_sync_pending' || gapCode === 'kind_sync_timed_out') {
      return `Pods in ${pluralize(missingCount, 'namespace')} are still loading${tail}.`
    }
    return `Pods in ${pluralize(missingCount, 'namespace')} could not be read${tail}.`
  }
  const readable = coverage.read?.namespaces?.count
  if (coverage.narrowedBy?.includes('user_access') && readable) {
    const which = coverage.narrowedBy.includes('namespace_collection') ? 'that you can read and Radar collects' : 'you can read'
    return `Requests, limits and Pod counts cover only the ${pluralize(readable, 'namespace')} ${which}${tail}.`
  }
  if (coverage.narrowedBy?.includes('user_access') || gapCode === 'user_forbidden' || gapCode === 'user_namespace_not_visible') {
    return `Pods in other namespaces aren't visible to you${tail}.`
  }
  if (coverage.narrowedBy?.includes('namespace_collection') || gapCode === 'radar_namespace_not_collected') {
    return `Radar collects pods only in a subset of namespaces${tail}.`
  }
  return `Pods in some namespaces could not be read${tail}.`
}

// Preserve the 0% and 100% scheduling boundaries so rounding never hides a
// small positive request as "0%" (or rounds <1% up to "1%") or conflates
// under-allocatable (99.9%) and overcommitted (>100%) totals with an exact 100% fit.
export function formatExactRequestPercent(reqVal: number, allocVal: number): string | null {
  if (!(allocVal > 0 && Number.isFinite(reqVal) && reqVal >= 0)) return null
  if (reqVal === 0) return '0%'
  const pct = (reqVal / allocVal) * 100
  if (pct < 1) return '<1%'
  const rounded = Math.round(pct)
  if (reqVal < allocVal && rounded >= 100) return `${(Math.floor(pct * 10) / 10).toFixed(1)}%`
  if (reqVal > allocVal && rounded <= 100) return '>100%'
  return `${rounded}%`
}
