import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { ReactFlowProvider } from '@xyflow/react'
import { computeGroupHealth } from './layout'
import { GroupActivityCounts, GroupNode } from './GroupNode'
import { buildEdges, refreshGroupActivity, refreshManagesEdges } from './TopologyGraph'
import type { TopologyNode } from '../../types'

function node(id: string, data: Record<string, unknown>, status: TopologyNode['status'] = 'healthy'): TopologyNode {
  return { id, kind: 'Deployment', name: id, status, data }
}

describe('collapsed group activity', () => {
  it('counts what is in progress and what waits for approval, not requests nobody picked up', () => {
    const nodes = [
      node('rolling', { rollout: { phase: 'progressing', active: true, label: 'Rolling out' } }),
      node('syncing', { inFlight: { since: new Date().toISOString() } }),
      node('requested', { inFlight: { requested: true, requestedAt: new Date().toISOString() } }),
      node('unanswered', { inFlight: { requested: true, requestedAt: new Date(Date.now() - 3_600_000).toISOString() } }),
      node('promote', { awaiting: { label: 'Waiting for promotion' } }, 'degraded'),
      node('paused', { rollout: { phase: 'paused', active: true, label: 'Rollout paused' } }),
      node('idle', {}),
    ]
    const map = new Map(nodes.map((n) => [n.id, n]))
    expect(computeGroupHealth(nodes.map((n) => n.id), map)).toEqual({
      worstStatus: 'degraded', unhealthyCount: 1, changingCount: 2, awaitingCount: 1, blockedCount: 0,
    })
  })

  it('says nothing when nothing is moving or waiting', () => {
    expect(renderToString(<GroupActivityCounts changing={0} awaiting={0} />)).toBe('')
    const html = renderToString(<GroupActivityCounts changing={3} awaiting={1} />)
    expect(html).toContain('in progress')
    expect(html).toContain('waiting for approval')
  })
})

describe('topology activity sync without a layout', () => {
  const since = new Date().toISOString()
  const ks = (inFlight?: object) => node('ks', inFlight ? { inFlight } : {})

  it('marches an ownership edge out of a working node, and stops it in place', () => {
    const edges = buildEdges([{ id: 'e', source: 'ks', target: 'web', type: 'manages' }], new Set(), new Map(), 'none', false, undefined, 2, undefined, false, [ks({ since }), node('web', {})])
    expect(edges[0]).toMatchObject({ animated: true })
    const stopped = refreshManagesEdges(edges, new Set())
    expect(stopped[0]).toMatchObject({ animated: false })
    expect(refreshManagesEdges(stopped, new Set())).toBe(stopped)
  })

  it('keeps a routed ownership edge on its route while it marches and after it stops', () => {
    const route = { points: [{ x: 0, y: 0 }, { x: 100, y: 0 }] }
    const edges = buildEdges([{ id: 'e', source: 'ks', target: 'web', type: 'manages' }], new Set(), new Map(), 'none', false, undefined, 2, undefined, false, [ks({ since }), node('web', {})], new Map([['e', route]]))
    expect(edges[0]).toMatchObject({ type: 'elkRouted', animated: true, data: { route } })
    expect(refreshManagesEdges(edges, new Set())[0]).toMatchObject({ animated: false, data: { route } })
  })

  it('follows the resources behind an edge folded into a collapsed group', () => {
    const groupMap = new Map([['flux-system', ['ks', 'ks2']]])
    const nodeToGroup = new Map([['ks', 'group-namespace-flux-system'], ['ks2', 'group-namespace-flux-system']])
    const topologyEdges = [
      { id: 'a', source: 'ks2', target: 'web', type: 'manages' as const },
      { id: 'b', source: 'ks', target: 'web', type: 'manages' as const },
    ]
    const edges = buildEdges(topologyEdges, new Set(['group-namespace-flux-system']), groupMap, 'namespace', false, nodeToGroup, 3, undefined, false, [ks({ since }), node('ks2', {}), node('web', {})])
    expect(edges).toHaveLength(1)
    expect(edges[0]).toMatchObject({ source: 'group-namespace-flux-system', animated: true })
    // Still reconciling on the next activity update: the edge keeps marching.
    expect(refreshManagesEdges(edges, new Set(['ks']))[0]).toMatchObject({ animated: true })
  })

  it('refreshes a collapsed group count and only the cards whose activity changed', () => {
    const before = [
      { id: 'group-namespace-argocd', type: 'group', position: { x: 0, y: 0 }, data: { changingCount: 1, awaitingCount: 0 } },
      { id: 'app', type: 'k8sResource', position: { x: 0, y: 0 }, data: { status: 'healthy', nodeData: { inFlight: { since } } } },
      { id: 'svc', type: 'k8sResource', position: { x: 0, y: 0 }, data: { status: 'healthy', nodeData: { a: 1 } } },
    ]
    const byId = new Map([['app', node('app', {})], ['svc', node('svc', { a: 2 })]])
    const after = refreshGroupActivity(before, byId, new Map([['argocd', ['app']]]), 'group-namespace-')
    expect(after[0].data).toMatchObject({ changingCount: 0, awaitingCount: 0 })
    expect(after[1].data.nodeData).toEqual({})
    // A late layout's older payload is replaced too.
    expect(after[2].data.nodeData).toEqual({ a: 2 })
  })

  it('shows a failure in a collapsed group when a rollout stops moving because it failed', () => {
    const group = [{ id: 'group-namespace-shop', type: 'group', position: { x: 0, y: 0 }, data: { worstStatus: 'healthy', unhealthyCount: 0, changingCount: 1, awaitingCount: 0 } }]
    const failed = node('web', { rollout: { phase: 'stalled', active: false, label: 'Rollout stalled' } }, 'unhealthy')
    const after = refreshGroupActivity(group, new Map([['web', failed]]), new Map([['shop', ['web']]]), 'group-namespace-')
    expect(after[0].data).toMatchObject({ worstStatus: 'unhealthy', unhealthyCount: 1, changingCount: 0, blockedCount: 1 })
  })

  it('counts a blocked rollout that old Pods keep healthy', () => {
    const blocked = node('web', { rollout: { phase: 'stalled', active: false, label: 'New revision cannot start' } }, 'healthy')
    expect(computeGroupHealth(['web'], new Map([['web', blocked]]))).toMatchObject({ worstStatus: 'healthy', unhealthyCount: 0, blockedCount: 1 })
    expect(renderToString(<GroupActivityCounts changing={0} awaiting={0} blocked={1} />)).toContain("can&#x27;t proceed")
  })

  it('restores a renewed request a late layout overwrote', () => {
    const old = { inFlight: { requested: true, requestedAt: new Date(Date.now() - 600_000).toISOString() } }
    const renewed = { inFlight: { requested: true, requestedAt: new Date().toISOString() } }
    const stale = [{ id: 'ks', type: 'k8sResource', position: { x: 0, y: 0 }, data: { status: 'healthy', nodeData: old } }]
    const after = refreshGroupActivity(stale, new Map([['ks', node('ks', renewed)]]), new Map(), 'group-none-')
    expect(after[0].data.nodeData).toBe(renewed)
  })
})

describe('collapsed group levels', () => {
  it.each(['chip', 'cardGrid'] as const)('shows what waits for approval at the %s level', (displayLevel) => {
    const props = {
      id: 'group-namespace-shop', type: 'group', dragging: false, zIndex: 0, selectable: false, deletable: false, selected: false, draggable: false, isConnectable: false, positionAbsoluteX: 0, positionAbsoluteY: 0,
      data: {
        type: 'namespace' as const, name: 'shop', nodeCount: 3, collapsed: true, displayLevel, onSetLevel: () => {},
        changingCount: 0, awaitingCount: 1, kindCounts: { Rollout: 1 },
        workloadCards: [{ id: 'ro', name: 'web', kind: 'Rollout', status: 'healthy', memberIds: ['ro'] }],
      },
    }
    // eslint-disable-next-line @typescript-eslint/no-explicit-any
    expect(renderToString(<ReactFlowProvider><GroupNode {...(props as any)} /></ReactFlowProvider>)).toContain('waiting for approval')
  })
})
