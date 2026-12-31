import { describe, expect, it } from 'vitest'

import { activityPrefix, buildCauseByRef, buildChips, buildFlowGraph, getSubtitle, nodeCause, nodeTone } from './GitOpsTreeGraph'
import type { GitOpsIssue, GitOpsTreeNode } from '../../../types'

function node(extras: Partial<GitOpsTreeNode> = {}): GitOpsTreeNode {
  return {
    id: 'node-1',
    ref: { kind: 'Service', name: 'podinfo', namespace: 'demo-flux' },
    role: 'declared',
    tool: 'fluxcd',
    ...extras,
  }
}

describe('getSubtitle', () => {
  it('shows confirmed absence even when controller health is unknown or stale', () => {
    expect(getSubtitle(node({ tool: 'argocd', missing: true, sync: 'OutOfSync', health: 'Healthy' }))).toBe('Out of sync • Not found in cluster')
  })
  it('shows what a healthy resource exposes, not that it is healthy', () => {
    // The status dot and the left border stripe already paint a healthy node
    // green, so the word adds nothing and the ports are the only thing here the
    // rest of the card can't say.
    expect(getSubtitle(node({
      sync: 'Synced',
      health: 'Healthy',
      info: [{ name: 'Service', value: 'ClusterIP :9898 +1 more' }],
    }))).toBe('Synced • ClusterIP :9898 +1 more')

    expect(getSubtitle(node({
      ref: { kind: 'Pod', name: 'podinfo-6b4f8c9d7-xk2mv', namespace: 'demo-flux' },
      role: 'generated',
      health: 'Healthy',
      info: [{ name: 'Phase', value: 'Running' }],
    }))).toBe('Running')

    expect(getSubtitle(node({
      ref: { kind: 'Ingress', name: 'podinfo', namespace: 'demo-flux' },
      sync: 'Synced',
      health: 'Healthy',
      info: [{ name: 'Host', value: 'podinfo.example.com' }],
    }))).toBe('Synced • podinfo.example.com')
  })

  it('keeps every health value the stripe colour cannot identify on its own', () => {
    // Progressing and Suspended are both yellow, Degraded and Missing both red.
    // Drop the word and the two become indistinguishable.
    expect(getSubtitle(node({
      sync: 'Synced',
      health: 'Progressing',
      info: [{ name: 'Service', value: 'LoadBalancer :80' }],
    }))).toBe('Synced • Progressing • LoadBalancer :80')

    expect(getSubtitle(node({
      ref: { kind: 'Deployment', name: 'podinfo', namespace: 'demo-flux' },
      sync: 'OutOfSync',
      health: 'Degraded',
      info: [{ name: 'Ready', value: '2/3' }],
    }))).toBe('Out of sync • Degraded • 2/3')

    expect(getSubtitle(node({
      health: 'Unknown',
      info: [{ name: 'Service', value: 'ClusterIP :80' }],
    }))).toBe('Unknown • ClusterIP :80')
  })

  it('still reads as Healthy when there is nothing to say instead', () => {
    // Kinds infoFromTopology doesn't cover, and remote Argo destinations, reach
    // the tree with no info line at all. Those must not lose their status line.
    expect(getSubtitle(node({ sync: 'Synced', health: 'Healthy' }))).toBe('Synced • Healthy')
    expect(getSubtitle(node({ health: 'Healthy' }))).toBe('Healthy')
    expect(getSubtitle(node({ sync: 'OutOfSync', health: 'Missing' }))).toBe('Out of sync • Missing')
  })

  it('lets lifecycle and grouping own the line outright', () => {
    expect(getSubtitle(node({
      role: 'group',
      sync: 'Synced',
      health: 'Healthy',
      info: [{ name: 'Phase', value: 'Running' }],
    }))).toBe('Click to expand')

    expect(getSubtitle(node({
      sync: 'Synced',
      health: 'Healthy',
      info: [{ name: 'Service', value: 'ClusterIP :9898 +1 more' }],
      data: { deletionTimestamp: '2026-09-11T13:09:43Z' },
    }))).toBe('Pending deletion')
  })

  it('falls back to the namespace only when the node states nothing else', () => {
    expect(getSubtitle(node())).toBe('demo-flux')
    expect(getSubtitle(node({ ref: { kind: 'ClusterRole', name: 'podinfo', namespace: '' } }))).toBe('')
  })
})

describe('nodeCause', () => {
  // Shapes as the tree API sends them: the Go side maps Argo's Degraded and
  // Missing to topologyStatus 'unhealthy', Progressing and Suspended to
  // 'degraded' (pkg/gitops/tree healthToTopology).
  const FAILURE = { text: 'Back-off restarting failed container main', lead: false }
  const LEAD = { text: 'Elasticsearch cluster health degraded', lead: true }

  it('shows the cause on a node the controller calls Degraded', () => {
    expect(nodeCause(node({ health: 'Degraded', healthSource: 'controller', topologyStatus: 'unhealthy' }), FAILURE)).toBe(FAILURE.text)
  })

  it('hides a failure verdict on a Progressing node, even when an issue matched it', () => {
    // A rollout in flight is not broken; a cause tooltip on it says it is.
    expect(nodeCause(node({ health: 'Progressing', healthSource: 'controller', topologyStatus: 'degraded' }), FAILURE)).toBeUndefined()
    expect(nodeCause(node({ health: 'Progressing', healthSource: 'radar', topologyStatus: 'degraded' }), FAILURE)).toBeUndefined()
  })

  it('hides it on a Suspended node, even when an issue matched it', () => {
    expect(nodeCause(node({ health: 'Suspended', healthSource: 'controller', topologyStatus: 'degraded' }), FAILURE)).toBeUndefined()
    expect(nodeCause(node({ health: 'Suspended', healthSource: 'controller', topologyStatus: 'degraded' }), LEAD)).toBeUndefined()
  })

  it('never shows it on a healthy node', () => {
    expect(nodeCause(node({ health: 'Healthy', healthSource: 'controller', topologyStatus: 'healthy' }), FAILURE)).toBeUndefined()
    expect(nodeCause(node({ health: 'Healthy', healthSource: 'radar', topologyStatus: 'healthy' }), LEAD)).toBeUndefined()
  })

  it('shows a lead on a node that is not failing, framed as possible', () => {
    // Argo CD 3 does not persist per-resource health, so an Argo-Degraded app
    // can have every node read Progressing or unknown by Radar. The events
    // lead is then the only pointer, and it lands on one of those nodes.
    expect(nodeCause(node({ health: 'Progressing', healthSource: 'radar', topologyStatus: 'degraded' }), LEAD))
      .toBe('Possible cause: Elasticsearch cluster health degraded')
    expect(nodeCause(node({ ref: { group: 'elasticsearch.k8s.elastic.co', kind: 'Elasticsearch', name: 'logs', namespace: 'search' }, topologyStatus: 'unknown' }), LEAD))
      .toBe('Possible cause: Elasticsearch cluster health degraded')
  })

  it('shows a Flux source fetch error on the source while Flux retries it', () => {
    const source = node({
      ref: { group: 'source.toolkit.fluxcd.io', kind: 'GitRepository', name: 'podinfo', namespace: 'flux-system' },
      health: 'Progressing',
      topologyStatus: 'degraded',
    })
    // Keyed like the tree's own nodes, so the issue's ref finds this node.
    const cause = buildCauseByRef([{
      severity: 'warning',
      scope: 'tree',
      reason: 'SourceNotReady',
      message: 'GitRepository flux-system/podinfo can\'t fetch updates.',
      cause: 'authentication required',
      refs: [{ group: 'source.toolkit.fluxcd.io', kind: 'GitRepository', namespace: 'flux-system', name: 'podinfo' }],
    }]).get('source.toolkit.fluxcd.io/GitRepository/flux-system/podinfo')
    expect(nodeCause(source, cause)).toBe('Possible cause: authentication required')
  })

  it('shows a lead as is on a failing node', () => {
    expect(nodeCause(node({ health: 'Degraded', topologyStatus: 'unhealthy' }), LEAD)).toBe(LEAD.text)
  })
})

describe('buildCauseByRef', () => {
  const ref = { group: 'apps', kind: 'Deployment', namespace: 'demo', name: 'web' }
  function issue(extras: Partial<GitOpsIssue>): GitOpsIssue {
    return { severity: 'critical', scope: 'resource', reason: 'Degraded', message: 'Deployment web is Degraded', cause: 'crashloop', refs: [ref], ...extras }
  }

  it('marks the Warning-event lead and the Flux blockers as leads, and nothing else', () => {
    const lead = (reason: string) => [...buildCauseByRef([issue({ reason })]).values()][0]?.lead
    expect(lead('PossibleCause')).toBe(true)
    expect(lead('SourceNotReady')).toBe(true)
    expect(lead('ArtifactFailed')).toBe(true)
    expect(lead('DependencyNotReady')).toBe(true)
    expect(lead('Degraded')).toBe(false)
    expect(lead('Failed')).toBe(false)
  })

  it('keeps the first, most severe cause for a node', () => {
    const map = buildCauseByRef([issue({ cause: 'crashloop' }), issue({ severity: 'warning', reason: 'PossibleCause', cause: 'probe failed' })])
    expect([...map.values()]).toEqual([{ text: 'crashloop', lead: false }])
  })

  it('skips issues without a cause or a ref', () => {
    expect(buildCauseByRef([issue({ cause: undefined }), issue({ refs: [] })]).size).toBe(0)
  })
})

describe('Flux artifact chain cards', () => {
  it('name the alias a generator gives a source and how many artifacts it generates', () => {
    const source = buildChips(node({ ref: { kind: 'GitRepository', name: 'platform', namespace: 'flux-system' }, data: { relationship: 'source', alias: 'repo' } }))
    expect(source).toContainEqual({ value: 'source @repo' })
    const twice = buildChips(node({ data: { relationship: 'source', alias: 'charts, values' } }))
    expect(twice).toContainEqual({ value: 'source @charts @values' })
    const generator = buildChips(node({ ref: { kind: 'ArtifactGenerator', name: 'gen', namespace: 'flux-system' }, data: { relationship: 'generator', generatedCount: 143 } }))
    expect(generator).toContainEqual({ label: 'artifacts', value: '143' })
  })

  it('mark where the source chain walk was cut', () => {
    const cut = buildChips(node({ ref: { kind: 'ExternalArtifact', name: 'out4', namespace: 'team' }, data: { relationship: 'source', alias: 'up', chainContinues: true } }))
    expect(cut).toContainEqual({ value: 'chain continues…' })
    expect(buildChips(node({ data: { relationship: 'source' } }))).not.toContainEqual({ value: 'chain continues…' })
  })
})

describe('work in flight', () => {
  const root = node({ id: 'root', role: 'root', ref: { kind: 'Kustomization', name: 'apps', namespace: 'flux-system' } })
  const child = (id: string, extras: Partial<GitOpsTreeNode> = {}) => node({ id, ref: { kind: 'Deployment', name: id, namespace: 'shop' }, ...extras })

  it('marches only the edges out of a node at work', () => {
    const tree = {
      root: { ...root, data: { inFlight: { since: new Date().toISOString() } } },
      nodes: [
        { ...root, data: { inFlight: { since: new Date().toISOString() } } },
        child('web', { data: { awaiting: { label: 'Waiting for promotion' } } }),
        child('rs', { role: 'generated', ref: { kind: 'ReplicaSet', name: 'web-1', namespace: 'shop' } }),
      ],
      edges: [{ source: 'root', target: 'web', type: 'owns' as const }, { source: 'web', target: 'rs', type: 'owns' as const }],
    }
    const { edges, calm } = buildFlowGraph(tree, 'full', '')
    expect(calm).toBe(false)
    expect(edges.find((e) => e.id === 'root->web')).toMatchObject({ animated: true, data: { flowing: true } })
    // Waiting for a person is still: nothing flows out of it.
    expect(edges.find((e) => e.id === 'web->rs')).toMatchObject({ animated: false, data: { flowing: false } })
  })

  it('stops marching once a reconcile request has gone unanswered', () => {
    const tree = (requestedAt: string) => {
      const requested = { ...root, data: { inFlight: { requested: true, requestedAt } } }
      return { root: requested, nodes: [requested, child('web')], edges: [{ source: 'root', target: 'web', type: 'owns' as const }] }
    }
    expect(buildFlowGraph(tree(new Date().toISOString()), 'full', '').edges[0]?.data?.flowing).toBe(true)
    expect(buildFlowGraph(tree(new Date(Date.now() - 3 * 60_000).toISOString()), 'full', '').edges[0]?.data?.flowing).toBe(false)
  })

  it('does not march into what the working node depends on', () => {
    const release = node({ id: 'hr', role: 'root', ref: { kind: 'HelmRelease', name: 'podinfo', namespace: 'flux-system' }, data: { inFlight: { since: new Date().toISOString() } } })
    const chart = node({ id: 'chart', role: 'declared', dependency: true, ref: { kind: 'HelmChart', name: 'podinfo', namespace: 'flux-system' } })
    const deploy = child('web')
    const tree = {
      root: release,
      nodes: [release, chart, deploy],
      edges: [{ source: 'hr', target: 'chart', type: 'source' as const }, { source: 'hr', target: 'web', type: 'owns' as const }],
    }
    const { edges } = buildFlowGraph(tree, 'full', '')
    expect(edges.find((e) => e.data?.type === 'source')?.data?.flowing).toBe(false)
    expect(edges.find((e) => e.id === 'hr->web')?.data?.flowing).toBe(true)
  })

  it('keeps many marching edges still', () => {
    const working = { ...root, data: { inFlight: { since: new Date().toISOString() } } }
    const children = Array.from({ length: 61 }, (_, i) => child(`d${i}`))
    const tree = { root: working, nodes: [working, ...children], edges: children.map((c) => ({ source: 'root', target: c.id, type: 'owns' as const })) }
    const { edges, calm } = buildFlowGraph(tree, 'full', '')
    expect(calm).toBe(true)
    expect(edges.every((e) => e.animated === false && e.data?.flowing === true)).toBe(true)
  })

  it('keeps a few marching edges still on a big tree', () => {
    const working = { ...root, data: { inFlight: { since: new Date().toISOString() } } }
    const moving = Array.from({ length: 50 }, (_, i) => child(`d${i}`))
    const idle = Array.from({ length: 550 }, (_, i) => child(`s${i}`, { ref: { kind: 'Service', name: `s${i}`, namespace: 'shop' } }))
    const edges = (list: GitOpsTreeNode[], source: string) => list.map((c) => ({ source, target: c.id, type: 'owns' as const }))
    const big = { root: working, nodes: [working, child('idle'), ...moving, ...idle], edges: [...edges(moving, 'root'), { source: 'root', target: 'idle', type: 'owns' as const }, ...edges(idle, 'idle')] }
    const shown = buildFlowGraph(big, 'full', '')
    expect(50 * shown.nodes.length).toBeGreaterThan(25_000)
    expect(shown.calm).toBe(true)
    const small = { root: working, nodes: [working, ...moving], edges: edges(moving, 'root') }
    expect(buildFlowGraph(small, 'full', '').calm).toBe(false)
  })

  it('does not spin for a node being deleted', () => {
    const tree = {
      root,
      nodes: [root, child('web', { data: { deletionTimestamp: '2026-11-18T10:00:00Z', rollout: { phase: 'progressing', active: true, label: 'Rolling out' } } })],
      edges: [],
    }
    const { nodes } = buildFlowGraph(tree, 'full', '')
    expect(nodes).toHaveLength(2)
    const { edges } = buildFlowGraph({ ...tree, edges: [{ source: 'web', target: 'root', type: 'owns' as const }] }, 'full', '')
    expect(edges[0]?.data?.flowing).toBe(false)
  })

  it('keeps a failing verdict in front of the activity', () => {
    expect(activityPrefix(node({ sync: 'OutOfSync', health: 'Degraded' }))).toBe('Out of sync • Degraded • ')
    expect(activityPrefix(node({ sync: 'Synced', health: 'Progressing' }))).toBe('Synced • ')
    expect(activityPrefix(node({ health: 'Healthy' }))).toBe('')
  })

  it('paints Suspended neutral, apart from Progressing', () => {
    expect(nodeTone(node({ health: 'Suspended', topologyStatus: 'degraded' }))).toBe('neutral')
    expect(nodeTone(node({ health: 'Progressing', topologyStatus: 'degraded' }))).toBe('degraded')
    expect(nodeTone(node({ missing: true, health: 'Suspended' }))).toBe('unhealthy')
  })
})

describe('narrowing the graph', () => {
  const root = node({ id: 'root', role: 'root', ref: { kind: 'Kustomization', name: 'apps', namespace: 'flux-system' } })
  const leaf = (id: string, kind: string, namespace = 'shop') => node({ id, ref: { kind, name: id, namespace } })
  const tree = {
    root,
    nodes: [
      root,
      leaf('web', 'Deployment'), leaf('web-rs', 'ReplicaSet'), leaf('web-pod', 'Pod'),
      leaf('api', 'Deployment'),
      leaf('web-config', 'ConfigMap'), leaf('api-config', 'ConfigMap'), leaf('billing-config', 'ConfigMap', 'billing'),
      leaf('sealed-a', 'SealedSecret'), leaf('sealed-b', 'SealedSecret'), leaf('secret-a', 'Secret'), leaf('secret-b', 'Secret'),
    ],
    edges: [
      ['root', 'web'], ['web', 'web-rs'], ['web-rs', 'web-pod'], ['root', 'api'],
      ['root', 'web-config'], ['root', 'api-config'], ['root', 'billing-config'],
      ['root', 'sealed-a'], ['root', 'sealed-b'], ['sealed-a', 'secret-a'], ['sealed-b', 'secret-b'],
    ].map(([source, target]) => ({ source, target, type: 'owns' as const })),
  }
  const ids = (graph: ReturnType<typeof buildFlowGraph>) => graph.nodes.map((n) => n.id).sort()
  const marked = (graph: ReturnType<typeof buildFlowGraph>) => graph.nodes.filter((n) => n.data.highlighted).map((n) => n.id).sort()

  it('keeps the matches of the text and the path to each, and marks only the matches', () => {
    const graph = buildFlowGraph(tree, 'full', ' WEB-POD ')
    expect(ids(graph)).toEqual(['root', 'web', 'web-pod', 'web-rs'])
    expect(graph.edges.map((e) => e.id).sort()).toEqual(['root->web', 'web->web-rs', 'web-rs->web-pod'])
    expect(marked(graph)).toEqual(['web-pod'])
  })

  it('finds a resource by name inside a folded group', () => {
    expect(ids(buildFlowGraph(tree, 'compact', 'api-config'))).toEqual(['api-config', 'root'])
  })

  it('counts only the matches in a group and marks it', () => {
    const graph = buildFlowGraph(tree, 'compact', '-config', { namespaces: ['shop'] })
    expect(ids(graph)).toEqual(['root', 'root/compact/ConfigMap'])
    expect(graph.nodes.find((n) => n.id === 'root/compact/ConfigMap')?.data.node).toMatchObject({ count: 2, groupedNodeIDs: ['web-config', 'api-config'] })
    expect(marked(graph)).toEqual(['root/compact/ConfigMap'])
  })

  it('applies a facet to the resources inside a group', () => {
    const graph = buildFlowGraph(tree, 'compact', '', { namespaces: ['billing'] })
    expect(ids(graph)).toEqual(['billing-config', 'root'])
    expect(marked(graph)).toEqual([])
  })

  it('does not fold a resource whose children the filter hides', () => {
    expect(ids(buildFlowGraph(tree, 'compact', '', { kinds: ['SealedSecret'] }))).toEqual(['root', 'sealed-a', 'sealed-b'])
  })

  it('requires both the text and the facets, and marks only what meets both', () => {
    const graph = buildFlowGraph(tree, 'full', 'web', { kinds: ['Pod'] })
    expect(ids(graph)).toEqual(['root', 'web', 'web-pod', 'web-rs'])
    expect(marked(graph)).toEqual(['web-pod'])
  })

  it('keeps every path to a shared dependency, also through a cycle', () => {
    const chain = (edges: [string, string][]) => ({
      root,
      nodes: [root, ...[...new Set(edges.flat())].filter((id) => id !== 'root').map((id) => leaf(id, 'ExternalArtifact'))],
      edges: edges.map(([source, target]) => ({ source, target, type: 'source' as const })),
    })
    expect(ids(buildFlowGraph(chain([['generator', 'repo'], ['generator', 'chart'], ['chart', 'repo'], ['root', 'generator']]), 'full', 'repo')))
      .toEqual(['chart', 'generator', 'repo', 'root'])
    expect(ids(buildFlowGraph(chain([['needle', 'shared'], ['b', 'shared'], ['root', 'b'], ['shared', 'needle']]), 'full', 'needle')))
      .toEqual(['b', 'needle', 'root', 'shared'])
  })

  it('reports when nothing in the view matches', () => {
    expect(buildFlowGraph(tree, 'full', 'nope')).toMatchObject({ noMatches: true, nodes: [{ id: 'root' }] })
    expect(buildFlowGraph(tree, 'workloads', 'web-config').noMatches).toBe(true)
    expect(buildFlowGraph(tree, 'full', 'flux-system').noMatches).toBe(false)
    expect(buildFlowGraph(tree, 'full', '  ').noMatches).toBe(false)
  })
})
