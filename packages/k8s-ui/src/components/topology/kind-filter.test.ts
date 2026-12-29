import { describe, it, expect } from 'vitest'
import { isStandaloneReplicaSet, passesKindFilter } from './kind-filter'
import type { NodeKind, TopologyNode } from '../../types'

const node = (kind: string, data: Record<string, unknown> = {}): TopologyNode =>
  ({ id: `${kind.toLowerCase()}/ns/x`, kind: kind as NodeKind, name: 'x', status: 'healthy', data })

describe('kind filter', () => {
  const visible = new Set<NodeKind>(['Deployment', 'Pod'] as NodeKind[])
  it('shows a standalone ReplicaSet with ReplicaSets filtered out', () => {
    expect(isStandaloneReplicaSet(node('ReplicaSet', { standalone: true }))).toBe(true)
    expect(passesKindFilter(node('ReplicaSet', { standalone: true }), visible, true)).toBe(true)
  })
  it('hides a standalone ReplicaSet once the user has chosen to hide ReplicaSets', () => {
    expect(passesKindFilter(node('ReplicaSet', { standalone: true }), visible, false)).toBe(false)
  })
  it('still hides other ReplicaSets and other filtered kinds', () => {
    expect(passesKindFilter(node('ReplicaSet'), visible, true)).toBe(false)
    expect(passesKindFilter(node('Service', { standalone: true }), visible, true)).toBe(false)
    expect(passesKindFilter(node('Pod'), visible, true)).toBe(true)
  })
  it('shows a run group box only while the kind of its runs is shown', () => {
    const box = node('RunGroup', { runKind: 'Workflow' })
    expect(passesKindFilter(box, new Set<NodeKind>(['Workflow'] as NodeKind[]), true)).toBe(true)
    expect(passesKindFilter(box, new Set<NodeKind>(['RunGroup', 'Job'] as NodeKind[]), true)).toBe(false)
  })
})
