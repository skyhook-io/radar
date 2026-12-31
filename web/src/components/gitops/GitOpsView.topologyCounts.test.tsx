import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import type { GitOpsResourceTree, GitOpsTreeNode } from '@skyhook-io/k8s-ui'
import { TopologyCounts } from './GitOpsView'

const node = (name: string, health?: string, sync?: string, missing?: boolean): GitOpsTreeNode =>
  ({ id: name, ref: { group: '', kind: 'ConfigMap', namespace: 'ns', name }, role: 'declared', tool: 'argocd', health, sync, missing }) as GitOpsTreeNode

const text = (nodes: GitOpsTreeNode[]) =>
  renderToStaticMarkup(<TopologyCounts tree={{ nodes, edges: [] } as unknown as GitOpsResourceTree} />).replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').trim()

describe('TopologyCounts', () => {
  it('names every health a resource has, so the counts add up', () => {
    const got = text([
      node('a', 'Healthy'), node('b', 'Healthy'), node('c', 'Suspended'), node('d', 'Unknown'),
      node('e', 'Progressing', 'OutOfSync'),
    ])
    expect(got).toBe('5 resources 2 healthy 1 progressing 1 suspended 1 unknown 1 out of sync')
  })

  it('does not count a resource with no verdict as unknown', () => {
    expect(text([node('a', 'Healthy'), node('b')])).toBe('2 resources 1 healthy')
    expect(text([node('b')])).toBe('1 resource')
  })

  it('counts a resource confirmed missing as degraded, whatever health the controller still reports', () => {
    expect(text([node('a', 'Healthy'), node('gone', 'Unknown', undefined, true)])).toBe('2 resources 1 healthy 1 degraded')
  })
})
