import { describe, expect, it } from 'vitest'
import type { KargoStageView } from '../../api/kargo'
import { stage } from './kargo.fixtures'
import {
  buildPipelineGraph,
  commonNamePrefix,
  firstViewport,
  graphBounds,
  mapHeight,
  nextFailing,
  outOfViewLabel,
  stagesOutOfView,
  MAP_MIN_HEIGHT,
  READABLE_ZOOM,
  STAGE_NODE,
  VIEW_PAD,
  WAREHOUSE_NODE,
  findFoldGroups,
  foldGroupLabel,
  foldGroupSummary,
  matchStages,
  selectionRevealKey,
  stageNodeId,
  warehouseNodeId,
  type FoldGroup,
  type PipelineNode,
} from './pipelineGraph'

const none = new Set<string>()

const failedPromotion = { name: 'p.01', phase: 'Failed', failedStep: 'git-push', failure: 'authentication required' }

/** test -> uat -> <n> siblings -> (optional) final */
function fanOut(names: string[], extra: Partial<Record<string, Partial<KargoStageView>>> = {}, final = false): KargoStageView[] {
  return [
    stage({ name: 'test', warehouses: ['shop'] }),
    stage({ name: 'uat', depth: 1, warehouses: [], upstream: ['test'] }),
    ...names.map((name) => stage({ name, depth: 2, warehouses: [], upstream: ['uat'], ...extra[name] })),
    ...(final ? [stage({ name: 'final', depth: 3, warehouses: [], upstream: names })] : []),
  ]
}

const prod = (n: number) => Array.from({ length: n }, (_, i) => `prod-${i + 1}`)

describe('pipeline map fold groups', () => {
  it('folds 5 siblings with the same upstream and downstream, not 4', () => {
    expect(findFoldGroups(fanOut(prod(4)))).toEqual([])
    const [group] = findFoldGroups(fanOut(prod(5)))
    expect(group.members).toEqual(prod(5))
    expect(group.upstream).toEqual(['uat'])
  })

  it('folds only when upstream and downstream are both identical', () => {
    const names = prod(6)
    const stages = fanOut(names)
    // prod-6 alone feeds a later stage, so its downstream differs.
    stages.push(stage({ name: 'audit', depth: 3, warehouses: [], upstream: ['prod-6'] }))
    const [group] = findFoldGroups(stages)
    expect(group.members).toEqual(names.slice(0, 5))
    expect(group.downstream).toEqual([])
  })

  it('keeps a sibling with an extra upstream out of the group', () => {
    const stages = fanOut(prod(6), { 'prod-6': { upstream: ['uat', 'test'] } })
    const groups = findFoldGroups(stages)
    expect(groups).toHaveLength(1)
    expect(groups[0].members).not.toContain('prod-6')
    const graph = buildPipelineGraph(stages, [], none)
    expect(graph.nodes.some((n) => n.id === stageNodeId('prod-6'))).toBe(true)
  })

  it('keeps a sibling with an extra warehouse out of the group', () => {
    const stages = fanOut(prod(6), { 'prod-1': { warehouses: ['hotfix'] } })
    expect(findFoldGroups(stages)[0].members).toEqual(prod(6).slice(1))
  })

  it('never folds stages with no upstream and no warehouse', () => {
    const stages = prod(6).map((name) => stage({ name, warehouses: [] }))
    expect(findFoldGroups(stages)).toEqual([])
  })

  it('counts failing members with stageFailing and names every one', () => {
    const stages = fanOut(prod(8), {
      'prod-1': { lastPromotion: failedPromotion },
      'prod-2': { health: { status: 'Unhealthy', issues: ['pods crashing'] } },
      'prod-3': { verificationConfigured: true, verification: { phase: 'Failed', failed: true, message: 'error-rate' } },
      'prod-4': { lastPromotion: { ...failedPromotion, phase: 'Errored' } },
      // Behind because a newer version failed upstream: red text, but the stage itself isn't failing.
      'prod-5': { whyNotHere: [{ origin: 'shop', state: 'behind', reason: 'verificationFailedUpstream', message: 'Failed verification in uat.' }] },
      'prod-7': { whyNotHere: [{ origin: 'shop', state: 'behind', reason: 'autoPromotionOff', message: 'Ready to promote.' }] },
      // Holds a version other than the newest one it ran: not counted as up to date.
      'prod-6': { whyNotHere: [{ origin: 'shop', state: 'current', reason: 'heldBefore', message: 'prod-6 ran b before and now holds a.' }] },
    })
    const group = findFoldGroups(stages)[0]
    const members = stages.filter((s) => group.members.includes(s.name))
    const summary = foldGroupSummary(members)
    expect(summary.failing).toEqual(['prod-1', 'prod-2', 'prod-3', 'prod-4'])
    expect(summary.tone).toBe('unhealthy')
    expect(summary.counts.map((c) => c.label)).toEqual(['4 failing', '1 up to date', '1 ready', '2 other'])
    const other = summary.counts.find((c) => c.key === 'other')
    // Blocked by an upstream failure: red belongs to the upstream stage.
    expect(other?.tone).toBe('neutral')
    expect(other?.detail).toBe('1 newer version failed upstream, 1 moved off the newest version')
  })

  it('names a group by its shared prefix, else by where its versions come from', () => {
    expect(foldGroupLabel(prod(8), ['uat'], [])).toBe('prod-* · 8 stages')
    expect(foldGroupLabel(['prod-us-east', 'prod-us-eu', 'prod-us-west', 'prod-us-x', 'prod-us-y'], ['uat'], [])).toBe('prod-us-* · 5 stages')
    expect(foldGroupLabel(['berlin', 'paris', 'tokyo', 'lima', 'oslo'], ['uat'], [])).toBe('5 stages after uat')
    expect(foldGroupLabel(['berlin', 'paris', 'tokyo', 'lima', 'oslo'], [], ['shop'])).toBe('5 stages from shop')
    expect(commonNamePrefix(['pa', 'pb'])).toBe('')
    expect(commonNamePrefix(['prod1', 'prod2'])).toBe('prod')
  })
})

describe('pipeline map graph', () => {
  const edgesOf = (graph: ReturnType<typeof buildPipelineGraph>, id: string) => ({
    in: graph.edges.filter((e) => e.target === id).map((e) => e.source).sort(),
    out: graph.edges.filter((e) => e.source === id).map((e) => e.target).sort(),
  })

  it('gives a folded group exactly the edges each of its members has', () => {
    const stages = fanOut(prod(5), {}, true)
    const folded = buildPipelineGraph(stages, [], none)
    const group = folded.groups[0]
    expect(folded.nodes.filter((n) => n.kind === 'stage').map((n) => n.id)).toEqual(['test', 'uat', 'final'].map(stageNodeId))
    expect(edgesOf(folded, group.id)).toEqual({ in: [stageNodeId('uat')], out: [stageNodeId('final')] })

    const open = buildPipelineGraph(stages, [], new Set([group.id]))
    for (const m of group.members) {
      expect(edgesOf(open, stageNodeId(m))).toEqual({ in: [stageNodeId('uat')], out: [stageNodeId('final')] })
    }
    expect(open.structureKey).not.toBe(folded.structureKey)
  })

  it('draws warehouses as sources, including ones Radar could not read', () => {
    const graph = buildPipelineGraph([stage({ name: 'test', warehouses: ['shop', 'hidden'] })], [{ name: 'shop', freightCount: 1 }], none)
    expect(graph.nodes.filter((n) => n.kind === 'warehouse').map((n) => n.id)).toEqual([warehouseNodeId('shop'), warehouseNodeId('hidden')])
    expect(edgesOf(graph, stageNodeId('test')).in).toEqual([warehouseNodeId('hidden'), warehouseNodeId('shop')])
  })

  it('draws a stage with a missing upstream, without a dangling edge', () => {
    const stages = [stage({ name: 'test' }), stage({ name: 'prod', depth: 1, warehouses: [], upstream: ['test', 'gone'], missingUpstream: ['gone'] })]
    const graph = buildPipelineGraph(stages, [], none)
    const ids = new Set(graph.nodes.map((n) => n.id))
    expect(ids.has(stageNodeId('prod'))).toBe(true)
    expect(graph.edges.every((e) => ids.has(e.source) && ids.has(e.target))).toBe(true)
    expect(edgesOf(graph, stageNodeId('prod')).in).toEqual([stageNodeId('test')])
  })

  it('keeps the structure key when only text changes', () => {
    const before = buildPipelineGraph(fanOut(prod(3)), [], none)
    const after = buildPipelineGraph(fanOut(prod(3), { 'prod-1': { phase: 'Promoting', current: [] } }), [], none)
    expect(after.structureKey).toBe(before.structureKey)
  })
})

describe('pipeline map selection', () => {
  it('asks to unfold a chosen cause’s stages again when the cause or the fan-outs change, never when the user folds or unfolds', () => {
    const stages = fanOut(prod(5))
    const folded = buildPipelineGraph(stages, [], none)
    const unfolded = buildPipelineGraph(stages, [], new Set([folded.groups[0].id]))
    expect(unfolded.structureKey).not.toBe(folded.structureKey)
    expect(selectionRevealKey('cause-1', unfolded)).toBe(selectionRevealKey('cause-1', folded))

    expect(selectionRevealKey('cause-2', folded)).not.toBe(selectionRevealKey('cause-1', folded))
    // A refetch that puts another stage into the fan-out is a new shape to unfold.
    expect(selectionRevealKey('cause-1', buildPipelineGraph(fanOut(prod(6)), [], none))).not.toBe(selectionRevealKey('cause-1', folded))
    // One that only changes what a stage says is not.
    expect(selectionRevealKey('cause-1', buildPipelineGraph(fanOut(prod(5), { 'prod-1': { phase: 'Promoting', current: [] } }), [], none))).toBe(selectionRevealKey('cause-1', folded))
  })
})

describe('pipeline map search', () => {
  const stages = ['test', 'uat', 'prod-eu', 'prod', 'preprod'].map((name) => stage({ name }))

  it('matches by name, case-insensitive, exact then prefix then pipeline order', () => {
    expect(matchStages(stages, 'PROD').map((s) => s.name)).toEqual(['prod', 'prod-eu', 'preprod'])
    expect(matchStages(stages, '  u ').map((s) => s.name)).toEqual(['uat', 'prod-eu'])
  })

  it('returns nothing for an empty query or no match', () => {
    expect(matchStages(stages, '   ')).toEqual([])
    expect(matchStages(stages, 'staging')).toEqual([])
  })
})

function groupOf(members: string[]): FoldGroup {
  const [g] = findFoldGroups(fanOut(members))
  return g
}

describe('stagesOutOfView', () => {
  it('counts failing stages outside the frame, each failing member of a folded group included', () => {
    const failing = (name: string) => stage({ name, lastPromotion: { ...failedPromotion, name: `${name}.1` } })
    const nodes: PipelineNode[] = [
      { id: 's/a', kind: 'stage', stage: failing('a') },
      { id: 's/b', kind: 'stage', stage: failing('b') },
      { id: 'g', kind: 'group', group: groupOf(['c', 'd', 'e', 'f', 'g']), stages: [failing('c'), failing('d'), stage({ name: 'e' })] },
    ]
    const positions = new Map([['s/a', { x: 0, y: 0 }], ['s/b', { x: 2000, y: 0 }], ['g', { x: 3000, y: 0 }]])
    const out = stagesOutOfView(nodes, positions, { x: 0, y: 0, zoom: 1 }, { width: 1000, height: 600 })
    expect(out.map((o) => [o.node.id, o.count])).toEqual([['s/b', 1], ['g', 2]])
    expect(stagesOutOfView(nodes, positions, { x: 0, y: 0, zoom: 0.2 }, { width: 1000, height: 600 })).toEqual([])
  })

  it('with a cause picked, counts only that cause’s stages out of view, failing or waiting on it', () => {
    const failing = (name: string) => stage({ name, lastPromotion: { ...failedPromotion, name: `${name}.1` } })
    const nodes: PipelineNode[] = [
      { id: 's/a', kind: 'stage', stage: failing('a') },
      { id: 's/b', kind: 'stage', stage: failing('b') },
      { id: 's/w', kind: 'stage', stage: stage({ name: 'w' }) },
      { id: 'g', kind: 'group', group: groupOf(['c', 'd', 'e', 'f', 'g']), stages: [failing('c'), failing('d'), stage({ name: 'e' })] },
    ]
    const positions = new Map([['s/a', { x: 0, y: 0 }], ['s/b', { x: 2000, y: 0 }], ['s/w', { x: 2500, y: 0 }], ['g', { x: 3000, y: 0 }]])
    const view = { x: 0, y: 0, zoom: 1 }
    const frame = { width: 1000, height: 600 }
    expect(stagesOutOfView(nodes, positions, view, frame).reduce((n, o) => n + o.count, 0)).toBe(3)
    const picked = stagesOutOfView(nodes, positions, view, frame, ['a', 'c', 'w'])
    expect(picked.map((o) => [o.node.id, o.count])).toEqual([['s/w', 1], ['g', 1]])
    expect(stagesOutOfView(nodes, positions, view, frame, ['a'])).toEqual([])
    expect(outOfViewLabel(8, false)).toBe('8 failing stages out of view')
    expect(outOfViewLabel(1, false)).toBe('1 failing stage out of view')
    expect(outOfViewLabel(2, true)).toBe('2 of these stages out of view')
  })
})

describe('pipeline map frame', () => {
  const three: PipelineNode[] = [
    { id: 'w', kind: 'warehouse', name: 'shop' },
    { id: 's/test', kind: 'stage', stage: stage({ name: 'test' }) },
    { id: 's/uat', kind: 'stage', stage: stage({ name: 'uat' }) },
  ]
  const row = new Map([['w', { x: 12, y: 26 }], ['s/test', { x: 284, y: 12 }], ['s/uat', { x: 588, y: 12 }]])

  it('is as tall as the laid-out graph needs, never shorter than its minimum', () => {
    const bounds = graphBounds(three, row)!
    expect(bounds).toEqual({ x: 12, y: 12, width: 588 + STAGE_NODE.width - 12, height: STAGE_NODE.height })
    expect(WAREHOUSE_NODE.height).toBeLessThan(STAGE_NODE.height)
    expect(mapHeight(bounds)).toBe(MAP_MIN_HEIGHT)
    expect(mapHeight(undefined)).toBe(MAP_MIN_HEIGHT)
    expect(mapHeight({ x: 0, y: 0, width: 900, height: 400 })).toBe(400 + 2 * VIEW_PAD)
  })

  it('opens with the graph’s top-left corner at the frame’s, padded, at full size when it fits', () => {
    const bounds = graphBounds(three, row)!
    const view = firstViewport(bounds, { width: 1200, height: mapHeight(bounds) })
    expect(view).toEqual({ x: VIEW_PAD - 12, y: VIEW_PAD - 12, zoom: 1 })
  })

  it('opens a graph larger than the frame at its top-left too, no smaller than a readable size', () => {
    const view = firstViewport({ x: 12, y: 12, width: 2400, height: 1500 }, { width: 1200, height: 640 })
    expect(view.zoom).toBe(READABLE_ZOOM)
    expect(view.x).toBeCloseTo(VIEW_PAD - 12 * READABLE_ZOOM)
    expect(view.y).toBeCloseTo(VIEW_PAD - 12 * READABLE_ZOOM)
  })
})

describe('nextFailing', () => {
  it('moves forward through every failure and wraps, never bouncing between two', () => {
    const out = [{ x: 0, y: 0 }, { x: 2000, y: 0 }, { x: 2000, y: 300 }, { x: 4000, y: 0 }]
    let center = { x: 0, y: 0 }
    const seen: string[] = []
    for (let i = 0; i < 5; i++) {
      const n = nextFailing(out, center)!
      seen.push(`${n.x},${n.y}`)
      center = n
    }
    expect(seen).toEqual(['2000,0', '2000,300', '4000,0', '0,0', '2000,0'])
  })
})
