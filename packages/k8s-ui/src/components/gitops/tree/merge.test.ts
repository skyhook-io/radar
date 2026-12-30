import { describe, test, expect } from 'vitest'

import { mergeGitOpsTrees, MERGED_NODE_SOURCE_KEY } from './merge'
import type { GitOpsResourceTree, GitOpsTreeNode } from '../../../types'

// Helper: build a controller-side tree node. IDs follow the controller
// scheme (no prefix) so the merge function's destination-prefixing logic
// is what we actually test against.
function ctrlNode(
  id: string,
  kind: string,
  name: string,
  namespace: string,
  extras: Partial<GitOpsTreeNode> = {},
): GitOpsTreeNode {
  return {
    id,
    ref: { kind, name, namespace },
    role: 'declared',
    tool: 'argocd',
    ...extras,
  }
}

// Helper: build a destination-side tree node. Same shape as a controller
// node; the merge function looks at refs + ids, not provenance.
function destNode(
  id: string,
  kind: string,
  name: string,
  namespace: string,
  extras: Partial<GitOpsTreeNode> = {},
): GitOpsTreeNode {
  return {
    id,
    ref: { kind, name, namespace },
    role: 'declared',
    tool: 'argocd',
    ...extras,
  }
}

describe('mergeGitOpsTrees', () => {
  // Health provenance follows the health value: when the destination's live
  // health replaces the controller's, its source/reason/message come along;
  // a destination node with no health leaves the controller's provenance.
  test('health provenance travels with whichever health wins', () => {
    const controller: GitOpsResourceTree = {
      root: ctrlNode('app1', 'Application', 'app1', 'argocd', { role: 'root' }),
      nodes: [
        ctrlNode('app1', 'Application', 'app1', 'argocd', { role: 'root' }),
        ctrlNode('dep1', 'Deployment', 'web', 'prod', { health: 'Healthy', healthSource: 'controller' }),
        ctrlNode('css1', 'ClusterSecretStore', 'platform', '', { health: 'Degraded', healthSource: 'radar', healthReason: 'Ready: Bad', healthMessage: 'no route' }),
      ],
      edges: [],
    }
    const destination: GitOpsResourceTree = {
      root: destNode('dest-root', 'Application', 'app1', 'argocd', { role: 'root' }),
      nodes: [
        destNode('dest-root', 'Application', 'app1', 'argocd', { role: 'root' }),
        destNode('dest-dep1', 'Deployment', 'web', 'prod', { health: 'Degraded', healthSource: 'radar', healthReason: 'CrashLoopBackOff', healthMessage: 'back-off' }),
        destNode('dest-css1', 'ClusterSecretStore', 'platform', ''),
      ],
      edges: [],
    }
    const merged = mergeGitOpsTrees(controller, destination)
    const dep = merged.nodes.find((n) => n.ref.kind === 'Deployment')!
    expect(dep.health).toBe('Degraded')
    expect(dep.healthSource).toBe('radar')
    expect(dep.healthReason).toBe('CrashLoopBackOff')
    expect(dep.healthMessage).toBe('back-off')
    const css = merged.nodes.find((n) => n.ref.kind === 'ClusterSecretStore')!
    expect(css.health).toBe('Degraded')
    expect(css.healthSource).toBe('radar')
    expect(css.healthReason).toBe('Ready: Bad')
  })

  // The classic in-cluster case — caller didn't fetch a destination tree
  // (single-cluster app) so destination is null. Returning the controller
  // tree unchanged is what preserves Argo's status + summary tile counts
  // on the in-cluster code path.
  test('null destination returns controller unchanged', () => {
    const controller: GitOpsResourceTree = {
      root: ctrlNode('app1', 'Application', 'app1', 'argocd', { role: 'root' }),
      nodes: [
        ctrlNode('app1', 'Application', 'app1', 'argocd', { role: 'root' }),
        ctrlNode('dep1', 'Deployment', 'web', 'prod'),
      ],
      edges: [{ source: 'app1', target: 'dep1', type: 'owns' }],
      warnings: ['ctrl-warn'],
    }
    const merged = mergeGitOpsTrees(controller, null)
    expect(merged).toEqual(controller)
  })

  // Matched node: destination provides live health (informer-side, more
  // authoritative than Argo's polled status). The merge must overlay
  // health/info without dropping the controller's per-resource sync state.
  test('matched nodes get destination health overlaid; controller sync preserved', () => {
    const controller: GitOpsResourceTree = {
      root: ctrlNode('app1', 'Application', 'app1', 'argocd', { role: 'root' }),
      nodes: [
        ctrlNode('app1', 'Application', 'app1', 'argocd', { role: 'root' }),
        ctrlNode('dep1', 'Deployment', 'web', 'prod', { sync: 'Synced', health: 'Unknown' }),
      ],
      edges: [],
    }
    const destination: GitOpsResourceTree = {
      root: destNode('dest-root', 'Application', 'app1', 'argocd', { role: 'root' }),
      nodes: [
        destNode('dest-root', 'Application', 'app1', 'argocd', { role: 'root' }),
        destNode('d1', 'Deployment', 'web', 'prod', { health: 'Healthy', info: [{ name: 'replicas', value: '3/3' }] }),
      ],
      edges: [],
    }
    const merged = mergeGitOpsTrees(controller, destination)
    const dep = merged.nodes.find((n) => n.ref.kind === 'Deployment')
    expect(dep?.sync).toBe('Synced') // controller's sync wins
    expect(dep?.health).toBe('Healthy') // destination's health overlaid
    expect(dep?.info).toEqual([{ name: 'replicas', value: '3/3' }])
  })

  // The instance label is also Helm's release-name label and operators copy it,
  // so the destination returns objects Argo CD doesn't manage.
  test('leaves out live objects Argo CD did not record', () => {
    const controller: GitOpsResourceTree = {
      root: ctrlNode('app1', 'Application', 'app1', 'argocd', { role: 'root' }),
      nodes: [
        ctrlNode('app1', 'Application', 'app1', 'argocd', { role: 'root' }),
        ctrlNode('dep1', 'Deployment', 'web', 'prod'),
      ],
      edges: [{ source: 'app1', target: 'dep1', type: 'owns' }],
    }
    const destination: GitOpsResourceTree = {
      root: destNode('dest-root', 'Application', 'app1', '', { role: 'root' }),
      nodes: [
        destNode('dest-root', 'Application', 'app1', '', { role: 'root' }),
        destNode('d1', 'Deployment', 'web', 'prod'),
        destNode('d2', 'Deployment', 'web', 'someone-elses-release'),
      ],
      edges: [
        { source: 'dest-root', target: 'd1', type: 'owns' },
        { source: 'dest-root', target: 'd2', type: 'owns' },
      ],
    }
    const merged = mergeGitOpsTrees(controller, destination)
    expect(merged.nodes.map((n) => n.id)).toEqual(['app1', 'dep1'])
    expect(merged.edges).toEqual(controller.edges)
  })

  // Argo CD empties the record when it loses access to the destination, while
  // the workloads keep running.
  test('shows live objects under the Application when Argo CD recorded none', () => {
    const controller: GitOpsResourceTree = {
      root: ctrlNode('app1', 'Application', 'app1', 'argocd', { role: 'root' }),
      nodes: [ctrlNode('app1', 'Application', 'app1', 'argocd', { role: 'root' })],
      edges: [],
    }
    const destination: GitOpsResourceTree = {
      root: destNode('dest-root', 'Application', 'app1', '', { role: 'root' }),
      nodes: [
        destNode('dest-root', 'Application', 'app1', '', { role: 'root' }),
        destNode('d1', 'Deployment', 'web', 'prod', { sync: 'Synced' }),
      ],
      edges: [{ source: 'dest-root', target: 'd1', type: 'owns' }],
    }
    const merged = mergeGitOpsTrees(controller, destination)
    expect(merged.nodes.map((n) => [n.ref.kind, n.sync, n.data?.[MERGED_NODE_SOURCE_KEY]])).toEqual([
      ['Application', undefined, 'controller'],
      ['Deployment', 'Unknown', 'destination'],
    ])
    expect(merged.edges).toEqual([{ source: 'app1', target: merged.nodes[1].id, type: 'owns' }])
  })

  // Warnings concat from both sides. Hub-only concern: per-cluster RBAC
  // denials surface as destination warnings; controller-side scan errors
  // surface as controller warnings. Both must reach the consumer.
  test('warnings concat from both sides', () => {
    const controller: GitOpsResourceTree = {
      root: ctrlNode('app', 'Application', 'app', 'argocd', { role: 'root' }),
      nodes: [ctrlNode('app', 'Application', 'app', 'argocd', { role: 'root' })],
      edges: [],
      warnings: ['ctrl-warn'],
    }
    const destination: GitOpsResourceTree = {
      root: destNode('dr', 'Application', 'app', 'argocd', { role: 'root' }),
      nodes: [destNode('dr', 'Application', 'app', 'argocd', { role: 'root' })],
      edges: [],
      warnings: ['dest-warn-1', 'dest-warn-2'],
    }
    const merged = mergeGitOpsTrees(controller, destination)
    expect(merged.warnings).toEqual(['ctrl-warn', 'dest-warn-1', 'dest-warn-2'])
  })

  // Summary recomputation: the merge sets summary to undefined so
  // GitOpsTreeGraph recomputes from the merged node list (avoids
  // double-counting overlay matches in declared/generated counts).
  test('summary cleared to defer recomputation by GitOpsTreeGraph', () => {
    const controller: GitOpsResourceTree = {
      root: ctrlNode('app', 'Application', 'app', 'argocd', { role: 'root' }),
      nodes: [ctrlNode('app', 'Application', 'app', 'argocd', { role: 'root' })],
      edges: [],
      summary: { declared: 5, generated: 2, grouped: 0, degraded: 1, outOfSync: 0 },
    }
    const destination: GitOpsResourceTree = {
      root: destNode('dr', 'Application', 'app', 'argocd', { role: 'root' }),
      nodes: [destNode('dr', 'Application', 'app', 'argocd', { role: 'root' })],
      edges: [],
      summary: { declared: 3, generated: 0, grouped: 0, degraded: 0, outOfSync: 0 },
    }
    const merged = mergeGitOpsTrees(controller, destination)
    expect(merged.summary).toBeUndefined()
  })

  // Routing signal: every node carries `data._source` so consumers
  // (Radar Hub's fleet detail page) can route resource-viewer clicks
  // to the correct cluster without depending on the `dest:` ID prefix
  // string convention. A future change to the ID format must NOT break
  // routing — this test pins that separation.
  test('every output node carries data._source for routing', () => {
    const controller: GitOpsResourceTree = {
      root: ctrlNode('app', 'Application', 'app', 'argocd', { role: 'root' }),
      nodes: [
        ctrlNode('app', 'Application', 'app', 'argocd', { role: 'root' }),
        ctrlNode('dep', 'Deployment', 'web', 'prod'),
      ],
      edges: [],
    }
    const destination: GitOpsResourceTree = {
      root: destNode('dr', 'Application', 'app', 'argocd', { role: 'root' }),
      nodes: [
        destNode('dr', 'Application', 'app', 'argocd', { role: 'root' }),
        destNode('dep', 'Deployment', 'web', 'prod'),
      ],
      edges: [],
    }
    const merged = mergeGitOpsTrees(controller, destination)
    for (const n of merged.nodes) {
      const source = (n.data ?? {})[MERGED_NODE_SOURCE_KEY]
      expect(source).toBeDefined()
    }
    // `root` carries the same routing tag — consumers that read merged.root
    // directly (rather than walking nodes) must not get undefined.
    expect(merged.root.data?.[MERGED_NODE_SOURCE_KEY]).toBe('controller')
    const app = merged.nodes.find((n) => n.ref.kind === 'Application')
    const dep = merged.nodes.find((n) => n.ref.kind === 'Deployment')
    expect(app?.data?.[MERGED_NODE_SOURCE_KEY]).toBe('controller')
    expect(dep?.data?.[MERGED_NODE_SOURCE_KEY]).toBe('controller') // matched: controller wins
  })
})

describe('mergeGitOpsTrees activity', () => {
  test("a matched node takes the destination's live activity, absent keys included", () => {
    const controller: GitOpsResourceTree = {
      root: ctrlNode('app1', 'Application', 'app1', 'argocd', { role: 'root' }),
      nodes: [
        ctrlNode('app1', 'Application', 'app1', 'argocd', { role: 'root' }),
        ctrlNode('ro1', 'Rollout', 'web', 'prod', { data: { syncWave: '1' } }),
        ctrlNode('dep1', 'Deployment', 'api', 'prod', { data: { rollout: { phase: 'progressing', active: true, label: 'Rolling out' } } }),
      ],
      edges: [],
    }
    const destination: GitOpsResourceTree = {
      root: destNode('dest-root', 'Application', 'app1', 'argocd', { role: 'root' }),
      nodes: [
        destNode('dest-root', 'Application', 'app1', 'argocd', { role: 'root' }),
        destNode('d-ro1', 'Rollout', 'web', 'prod', { data: { awaiting: { label: 'Waiting for promotion' }, rollout: { phase: 'paused', active: true, manual: true, label: 'Waiting for promotion' } } }),
        destNode('d-dep1', 'Deployment', 'api', 'prod', { data: {} }),
      ],
      edges: [],
    }
    const merged = mergeGitOpsTrees(controller, destination)
    const rollout = merged.nodes.find((n) => n.id === 'ro1')!
    expect(rollout.data?.awaiting).toEqual({ label: 'Waiting for promotion' })
    expect(rollout.data?.syncWave).toBe('1')
    expect(rollout.data?.[MERGED_NODE_SOURCE_KEY]).toBe('controller')
    expect(merged.nodes.find((n) => n.id === 'dep1')!.data?.rollout).toBeUndefined()
  })
})

test('a remote workload being deleted carries its deletion with its activity', () => {
  const controller: GitOpsResourceTree = {
    root: ctrlNode('app1', 'Application', 'app1', 'argocd', { role: 'root' }),
    nodes: [ctrlNode('app1', 'Application', 'app1', 'argocd', { role: 'root' }), ctrlNode('dep1', 'Deployment', 'api', 'prod')],
    edges: [],
  }
  const destination: GitOpsResourceTree = {
    root: destNode('dest-root', 'Application', 'app1', 'argocd', { role: 'root' }),
    nodes: [
      destNode('dest-root', 'Application', 'app1', 'argocd', { role: 'root' }),
      destNode('d-dep1', 'Deployment', 'api', 'prod', { data: { deletionTimestamp: '2026-11-18T10:00:00Z', finalizers: ['example.com/hold'], rollout: { phase: 'progressing', active: true, label: 'Rolling out' } } }),
    ],
    edges: [],
  }
  const merged = mergeGitOpsTrees(controller, destination).nodes.find((n) => n.id === 'dep1')!
  expect(merged.data?.deletionTimestamp).toBe('2026-11-18T10:00:00Z')
  expect(merged.data?.finalizers).toEqual(['example.com/hold'])
})
