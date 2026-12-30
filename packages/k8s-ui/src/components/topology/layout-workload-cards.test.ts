import { describe, expect, it } from 'vitest'
import type { TopologyNode } from '../../types'
import { computeWorkloadCards } from './layout'

const subtitle = (kind: string, data: Record<string, unknown>) => {
  const node = { id: 'n', kind, name: 'n', status: 'healthy', data } as TopologyNode
  return computeWorkloadCards(['n'], [], new Map([['n', node]]))[0].subtitle
}

describe('workload card subtitle for Flux objects', () => {
  it('says Suspended for a suspended object, not its last Ready status', () => {
    expect(subtitle('HelmRelease', { ready: 'True', suspended: true })).toBe('Suspended')
    expect(subtitle('Kustomization', { ready: 'True', suspended: true })).toBe('Suspended')
    expect(subtitle('GitRepository', { ready: 'True', suspended: true })).toBe('Suspended')
  })

  it('reads Ready from the condition status, so a failing object is not Ready', () => {
    expect(subtitle('HelmRelease', { ready: 'True' })).toBe('Ready')
    expect(subtitle('HelmRelease', { ready: 'False' })).toBe('Not Ready')
    expect(subtitle('Kustomization', { ready: 'Unknown' })).toBe('Not Ready')
  })
})
