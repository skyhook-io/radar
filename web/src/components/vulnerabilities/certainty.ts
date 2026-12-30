import type { VulnerabilitiesResponse, VulnerabilityGap } from '../../api/vulnerabilities'

export const REPORT_KIND = 'VulnerabilityReport'
// Codes for a kind Radar doesn't hold, rather than one the caller may not read.
export const COLLECTION_CODES = new Set([
  'radar_kind_not_collected',
  'radar_namespace_not_collected',
  'kind_sync_pending',
  'kind_sync_timed_out',
])

// What a gap left unread: the reports when it names no kind.
export function gapKinds(gap: VulnerabilityGap): Array<{ kind: string; group?: string }> {
  return gap.kinds?.names?.length ? gap.kinds.names : [{ kind: REPORT_KIND }]
}

/**
 * A gap that leaves the finding counts exact: where Radar doesn't hold
 * ReplicaSets, a Deployment's containers are named, and counted, by their
 * ReplicaSets, but their findings are read. A ReplicaSet the caller may not
 * read is withheld.
 */
export function namesOnly(gap: VulnerabilityGap): boolean {
  return COLLECTION_CODES.has(gap.code) && gapKinds(gap).every((k) => k.kind === 'ReplicaSet')
}

/** Whether what Radar read covers the scope: unlisted rows don't count. */
export function readsComplete(coverage: VulnerabilitiesResponse['coverage']): boolean {
  return !coverage.truncated && coverage.gaps.every(namesOnly)
}

/**
 * How exactly the finding totals are known. A running image without a
 * report, or reports the caller can't read, make the totals lower bounds;
 * with nothing scanned they are unknown, never zero. Rows the response
 * doesn't list don't: the totals are counted before rows are capped.
 */
export function findingsCertainty(
  data: Pick<VulnerabilitiesResponse, 'summary' | 'coverage'>,
): 'exact' | 'lower_bound' | 'unknown' {
  const partial = data.summary.imagesUnscanned > 0 || !readsComplete(data.coverage)
  if (data.summary.imagesScanned === 0 && partial) return 'unknown'
  return partial ? 'lower_bound' : 'exact'
}
