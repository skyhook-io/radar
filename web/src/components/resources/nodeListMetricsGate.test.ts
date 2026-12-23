import { describe, expect, it } from 'vitest'
import { topNodesFrom } from '../../api/client'
import { nodeListMetricsGate, nodeListRows } from './nodeListMetricsGate'

const gate = (counts: Parameters<typeof nodeListMetricsGate>[0], failed = false) => nodeListMetricsGate(counts, failed, 50_000)

describe('nodeListMetricsGate', () => {
  it('waits for the count without claiming anything is unavailable', () => {
    expect(gate(undefined)).toEqual({ enabled: false, unavailable: undefined })
    expect(gate({ counts: {}, unavailable: ['Pod'], reasons: { Pod: 'kind_sync_pending' } })).toEqual({ enabled: false })
  })

  it('loads up to the limit and names it above', () => {
    expect(gate({ counts: { Pod: 0 } })).toEqual({ enabled: true })
    expect(gate({ counts: { Pod: 50_000 } })).toEqual({ enabled: true })
    const over = gate({ counts: { Pod: 50_001 } })
    expect(over.enabled).toBe(false)
    expect(over.unavailable).toContain('more than 50,000 Pods')
  })

  it('still loads node usage when Pods are denied or not collected', () => {
    expect(gate({ counts: {}, forbidden: ['Pod'], reasons: { Pod: 'user_forbidden' } })).toEqual({ enabled: true })
    expect(gate({ counts: {}, unavailable: ['Pod'], reasons: { Pod: 'user_permission_check_failed' } })).toEqual({ enabled: true })
  })

  it('says so when the Pods could not be counted', () => {
    expect(gate(undefined, true).unavailable).toContain('could not count')
    expect(gate({ counts: {}, unavailable: ['Pod'] }).unavailable).toContain('could not count')
    expect(gate({ counts: {}, unavailable: ['Pod'], reasons: { Pod: 'kind_sync_timed_out' } }).enabled).toBe(false)
  })
})

describe('older Radar', () => {
  const nodes = [{ name: 'n1', cpu: 1, memory: 1, podCount: 9, cpuAllocatable: 4, memoryAllocatable: 4 }]
  const sums = { certainty: 'exact' as const, podCoverage: { status: 'complete' as const, scope: { type: 'all_namespaces' as const }, gaps: [] } }

  it('is told by the shape of the answer', () => {
    expect(topNodesFrom(nodes)).toEqual({ nodes })
    expect(topNodesFrom({ nodes, ...sums })).toEqual({ nodes, sumCoverage: sums })
  })

  it('loses its Pod counts under a namespace filter or when Pods are not readable, and keeps usage', () => {
    const counted = { counts: { Pod: 9 } }
    const withoutCounts = [{ ...nodes[0], podCount: undefined }]
    expect(nodeListRows({ nodes }, counted, false)).toEqual(nodes)
    expect(nodeListRows({ nodes }, counted, true)).toEqual(withoutCounts)
    expect(nodeListRows({ nodes }, { counts: {}, forbidden: ['Pod'] }, false)).toEqual(withoutCounts)
    expect(nodeListRows({ nodes, sumCoverage: sums }, { counts: {}, forbidden: ['Pod'] }, true)).toEqual(nodes)
    expect(nodeListRows(undefined, counted, true)).toBeUndefined()
  })
})
