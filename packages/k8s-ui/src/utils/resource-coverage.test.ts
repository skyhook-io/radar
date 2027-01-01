import { describe, expect, it } from 'vitest'
import type { ResourceReadCoverage } from '../types/resource-coverage'
import { boundedCountLabel, isEmptyCount, isLowerBound, primaryCoverageGapCode, resourceCountHint, resourceCountLabel, resourceCoverageNotice, resourceEmptyMessage, resourceNarrowedNotice } from './resource-coverage'

const partial: ResourceReadCoverage = {
  status: 'partial', scope: { type: 'all_namespaces' },
  read: { type: 'namespaces', namespaces: { count: 1000 } },
  gaps: [{ code: 'radar_namespace_not_collected' }],
}
const complete: ResourceReadCoverage = { status: 'complete', gaps: [], scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' } }
const collected: ResourceReadCoverage = {
  status: 'complete', gaps: [], narrowedBy: ['namespace_collection'],
  scope: { type: 'namespaces', namespaces: { names: ['alpha', 'beta', 'gamma', 'ns-04', 'ns-05', 'ns-06', 'ns-07', 'ns-08', 'ns-09', 'ns-10', 'ns-11', 'ns-12'], count: 12 } },
  read: { type: 'namespaces', namespaces: { names: ['alpha', 'beta', 'gamma', 'ns-04', 'ns-05', 'ns-06', 'ns-07', 'ns-08', 'ns-09', 'ns-10', 'ns-11', 'ns-12'], count: 12 } },
}

describe('partial coverage notice', () => {
  it('counts a namespace set too large to name', () => {
    expect(resourceCoverageNotice(partial)).toContain('Radar read 1,000 namespaces;')
  })
  it('previews a named set', () => {
    expect(resourceCoverageNotice({ ...partial, read: { type: 'namespaces', namespaces: { names: ['alpha', 'beta', 'gamma', 'delta'], count: 4 } } })).toContain('alpha, beta, gamma and 1 more')
  })
  it('explains loading and collector denial without calling either absence', () => {
    expect(resourceCoverageNotice({ ...partial, gaps: [{ code: 'kind_sync_pending' }] })).toContain('still loading')
    expect(resourceCoverageNotice({ ...partial, gaps: [{ code: 'radar_forbidden' }] })).toContain("Radar's collector could not read")
    expect(resourceCoverageNotice(partial)).toContain("Radar doesn't collect this kind")
    expect(resourceCoverageNotice({ ...partial, gaps: [{ code: 'radar_namespace_not_collected' }, { code: 'kind_sync_pending' }] })).toContain('still loading')
  })
  it('names small gaps and reserves "requested" for unnamed explicit scope', () => {
    expect(resourceCoverageNotice(partial)).toBe("Partial results. Radar read 1,000 namespaces; Radar doesn't collect this kind in some namespaces.")
    const named = { ...partial, scope: { type: 'namespaces' as const, namespaces: { names: ['alpha', 'zeta'], count: 2 } }, read: { type: 'namespaces' as const, namespaces: { names: ['alpha'], count: 1 } }, gaps: [{ code: 'radar_namespace_not_collected', namespaces: { names: ['zeta'], count: 1 } }] }
    expect(resourceCoverageNotice(named, 'Pods')).toBe("Partial results. Radar read alpha; Radar doesn't collect Pods in zeta.")
    expect(resourceCoverageNotice({ ...named, gaps: [{ code: 'radar_namespace_not_collected', namespaces: { count: 1 } }] })).toContain('some requested namespaces')
    expect(resourceCoverageNotice({ ...named, narrowedBy: ['user_access'] })).not.toContain('requested')
  })

  it('does not warn on a complete or unknown answer', () => {
    expect(resourceCoverageNotice(complete)).toBeUndefined()
    expect(resourceCoverageNotice(collected)).toBeUndefined()
    expect(resourceCoverageNotice({ status: 'unknown' })).toBeUndefined()
    expect(resourceCoverageNotice(undefined)).toBeUndefined()
  })
})

describe('narrowed coverage note', () => {
  it('names the namespaces Radar collects, bounded', () => {
    expect(resourceNarrowedNotice(collected)).toBe('Radar collects this kind only in 12 namespaces: alpha, beta, gamma and 9 more.')
    expect(resourceNarrowedNotice({ ...collected, scope: { type: 'namespaces', namespaces: { names: ['alpha'], count: 1 } } })).toBe('Radar collects this kind only in 1 namespace: alpha.')
  })
  it('is shown only for collection, which the namespace picker does not show', () => {
    for (const narrowing of ['user_access', 'namespace_pin']) {
      expect(resourceNarrowedNotice({ ...collected, narrowedBy: [narrowing] })).toBeUndefined()
    }
    expect(resourceNarrowedNotice({ ...collected, narrowedBy: ['user_access', 'namespace_collection'] })).toBe('Radar collects this kind only in 12 of your namespaces: alpha, beta, gamma and 9 more.')
    expect(resourceNarrowedNotice(complete)).toBeUndefined()
    expect(resourceNarrowedNotice({ ...collected, status: 'partial' })).toBeUndefined()
    expect(resourceNarrowedNotice({ status: 'unknown' })).toBeUndefined()
  })
})

describe('empty lists and counts', () => {
  it('distinguishes complete, partial, unknown and filtered-empty results', () => {
    expect(resourceEmptyMessage('Pod', complete, false)).toBe('No Pod found in the requested scope')
    expect(resourceEmptyMessage('Pod', partial, false)).toContain('namespaces Radar could read')
    expect(resourceEmptyMessage('Pod', partial, true)).toContain('match the current filters')
  })
  it('keeps an older Radar\'s empty list as it read before coverage', () => {
    expect(resourceEmptyMessage('Pod', { status: 'unknown' }, false)).toBe('No Pod found')
    expect(resourceEmptyMessage('Pod', undefined, false)).toBe('No Pod found')
  })
  it('bounds partial counts and never treats a partial zero as absence', () => {
    expect(resourceCountLabel(23, partial)).toBe('≥23')
    expect(resourceCountLabel(0, partial)).toBe('–')
    expect(isEmptyCount(0, partial)).toBe(false)
  })
  it('treats a partial or collection-narrowed read as a lower bound for the cluster', () => {
    expect(isLowerBound(partial)).toBe(true)
    expect(isLowerBound(collected)).toBe(true)
    expect(isLowerBound(complete)).toBe(false)
    expect(isLowerBound({ status: 'unknown' })).toBe(false)
    expect(isLowerBound(undefined)).toBe(false)
  })
  it("never hides a kind whose zero covers only the namespaces Radar collects", () => {
    expect(isEmptyCount(0, collected)).toBe(false)
    expect(resourceEmptyMessage('Pod', collected, false)).toBe('No Pod found in the namespaces Radar collects')
  })
  it('bounds a collection-narrowed count: Radar did not count the namespaces it does not collect', () => {
    expect(resourceCountLabel(23, collected)).toBe('≥23')
    expect(resourceCountLabel(0, collected)).toBe('–')
    expect(resourceCountHint(collected)).toBe('Radar collects this kind only in some namespaces; more may exist elsewhere.')
    expect(resourceCountHint(partial)).toBe('Count in the namespaces Radar could read; more may exist outside them.')
    expect(resourceCountHint(complete)).toBeUndefined()
  })
  it('shows complete and unknown counts plainly, and hides their zeros', () => {
    expect(resourceCountLabel(23, complete)).toBe('23')
    expect(resourceCountLabel(23, { status: 'unknown' })).toBe('23')
    expect(resourceCountLabel(0, { status: 'unknown' })).toBe('0')
    expect(resourceCountLabel(23, undefined)).toBe('23')
    expect(isEmptyCount(0, complete)).toBe(true)
    expect(isEmptyCount(0, { status: 'unknown' })).toBe(true)
    expect(isEmptyCount(0, undefined)).toBe(true)
    expect(isEmptyCount(3, complete)).toBe(false)
    expect(isEmptyCount(null, complete)).toBe(false)
  })
  it('formats large counts in either case', () => {
    expect(boundedCountLabel(12345, true)).toBe(`≥${(12345).toLocaleString()}`)
    expect(boundedCountLabel(12345, false)).toBe((12345).toLocaleString())
  })
})

 it('names a small excluded namespace set with its kind', () => {
  const coverage: ResourceReadCoverage = { status: 'partial', scope: { type: 'all_namespaces' }, read: { type: 'namespaces', namespaces: { count: 1, names: ['read-a'] } }, gaps: [{ code: 'user_forbidden', namespaces: { count: 1, names: ['read-b'] } }] }
  expect(resourceCoverageNotice(coverage, 'Secrets')).toBe('Partial results. Radar read read-a; your permissions exclude Secrets in read-b.')
  coverage.gaps[0].namespaces = { count: 3, names: ['b', 'c', 'd'] }
  expect(resourceCoverageNotice(coverage, 'Secrets')).toContain('Secrets in b, c, d.')
  coverage.gaps[0].namespaces = { count: 4, names: ['b', 'c', 'd', 'e'] }
  expect(resourceCoverageNotice(coverage, 'Secrets')).toContain('your permissions exclude some namespaces.')
  coverage.gaps[0].namespaces = { count: 2 }
  expect(resourceCoverageNotice(coverage, 'Secrets')).toContain('your permissions exclude some namespaces.')
 })

describe("Secrets in Radar's own namespace", () => {
  const own = { code: 'radar_namespace_protected', namespaces: { count: 1, names: ['radar'] } }
  const line = "Secrets in radar aren't listed: Radar protects its own namespace."
  const coverage: ResourceReadCoverage = { status: 'partial', scope: { type: 'all_namespaces' }, read: { type: 'namespaces', namespaces: { count: 1, names: ['read-a'] } }, gaps: [own] }

  it('are a note and no warning when nothing else is missing', () => {
    expect(resourceCoverageNotice(coverage, 'Secrets')).toBeUndefined()
    expect(resourceNarrowedNotice(coverage)).toBe(line)
    expect(isLowerBound(coverage)).toBe(true)
  })
  it('stay a note beside a warning about only the other gap', () => {
    const mixed = { ...coverage, gaps: [own, { code: 'user_forbidden', namespaces: { count: 1, names: ['team-b'] } }] }
    expect(resourceCoverageNotice(mixed, 'Secrets')).toBe('Partial results. Radar read read-a; your permissions exclude Secrets in team-b.')
    expect(resourceNarrowedNotice(mixed)).toBe(line)
  })
  it('do not hide that Radar collects Secrets only in some namespaces', () => {
    const both: ResourceReadCoverage = { ...collected, status: 'partial', gaps: [own] }
    expect(resourceCoverageNotice(both, 'Secrets')).toBeUndefined()
    expect(resourceNarrowedNotice(both)).toBe(`This list covers only alpha, beta, gamma and 9 more, where Radar collects Secrets. ${line}`)
    const limited: ResourceReadCoverage = { ...both, narrowedBy: ['user_access', 'namespace_collection'], scope: { type: 'namespaces', namespaces: { count: 2, names: ['alpha', 'radar'] } }, read: { type: 'namespaces', namespaces: { count: 1, names: ['alpha'] } } }
    expect(resourceNarrowedNotice(limited)).toBe(`This list covers only alpha, where Radar collects Secrets. ${line}`)
    const warned = { ...both, gaps: [own, { code: 'radar_forbidden' }] }
    expect(resourceCoverageNotice(warned, 'Secrets')).toContain('Radar read alpha, beta, gamma and 9 more;')
    expect(resourceNarrowedNotice(warned)).toBe(line)
  })
  it('do not silence a partial answer that gives no gaps', () => {
    expect(resourceCoverageNotice({ ...coverage, gaps: [] }, 'Secrets')).toContain('Partial results')
  })
})

describe('primaryCoverageGapCode', () => {
  it('picks the most actionable gap code using the canonical priority order', () => {
    expect(primaryCoverageGapCode({
      status: 'partial',
      scope: { type: 'all_namespaces' },
      gaps: [{ code: 'radar_namespace_not_collected' }, { code: 'user_forbidden' }, { code: 'kind_sync_pending' }],
    })).toBe('kind_sync_pending')
    expect(primaryCoverageGapCode({
      status: 'partial',
      scope: { type: 'all_namespaces' },
      gaps: [{ code: 'radar_kind_not_collected' }, { code: 'outside_namespace_pin' }],
    })).toBe('outside_namespace_pin')
    expect(primaryCoverageGapCode(complete)).toBeUndefined()
    expect(primaryCoverageGapCode({ status: 'unknown' })).toBeUndefined()
  })
})
