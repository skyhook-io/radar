import { describe, expect, it } from 'vitest'
import { nodeListMetricsGate } from './nodeListMetricsGate'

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
  })
})
