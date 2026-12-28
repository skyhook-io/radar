import { renderToStaticMarkup } from 'react-dom/server'
import { ReactFlowProvider } from '@xyflow/react'
import { describe, expect, it } from 'vitest'
import { stage } from './kargo.fixtures'
import { PipelineCanvas, pipelineFlowNodes } from './PipelineMap'
import { buildPipelineGraph, foldedGroupsOf, nodeSize, selectionRevealKey } from './pipelineGraph'

const actions = { openStage: () => {}, openWarehouse: () => {}, expandGroup: () => {}, openStageInGroup: () => {} }

const failed = { name: 'p.01', phase: 'Failed', failedStep: 'git-push', failure: 'authentication required' }

function canvas(marked: (string | null)[] = [], { expanded = new Set<string>(), warehousesUnread }: { expanded?: ReadonlySet<string>; warehousesUnread?: string } = {}) {
  const stages = [
    stage({ name: 'test', warehouses: ['shop'] }),
    stage({ name: 'uat', depth: 1, warehouses: [], upstream: ['test'] }),
    ...['a', 'b', 'c', 'd', 'e'].map((n) => stage({ name: `prod-${n}`, depth: 2, warehouses: [], upstream: ['uat'], ...(n === 'a' ? { lastPromotion: failed } : {}) })),
  ]
  const graph = buildPipelineGraph(stages, [], expanded)
  const positions = new Map(graph.nodes.map((n, i) => [n.id, { x: i * 300, y: 0 }]))
  const nodes = pipelineFlowNodes(graph, positions, { marked, actions, warehousesUnread })
  const html = renderToStaticMarkup(<ReactFlowProvider initialNodes={nodes} initialEdges={[]} initialWidth={1600} initialHeight={400}><PipelineCanvas nodes={nodes} edges={[]} /></ReactFlowProvider>)
  return { graph, nodes, html }
}

/** Each node as React Flow wraps it: the wrapper's inline style and the markup inside it. */
function wrappers(html: string): { style: string; inner: string }[] {
  return html.split('<div class="react-flow__node ').slice(1).map((part) => ({
    style: part.match(/^[^>]*style="([^"]*)"/)?.[1] ?? '',
    inner: part.slice(part.indexOf('>') + 1),
  }))
}

describe('pipeline map canvas', () => {
  // React Flow gives a node that can't be dragged or selected `pointer-events: none`, and the node's
  // buttons inherit it. It applies those props in an effect, so without a browser the wrapper still
  // reads `all`; what can be pinned here is that each node's own content turns pointer events back on.
  it('turns pointer events back on in every node, so its buttons take clicks on a canvas whose nodes can’t be dragged or selected', () => {
    const { graph, html } = canvas()
    const nodes = wrappers(html)
    expect(nodes).toHaveLength(graph.nodes.length)
    expect(graph.nodes.map((n) => n.kind).sort()).toEqual(['group', 'stage', 'stage', 'warehouse'])
    for (const node of nodes) {
      expect(node.style).toMatch(/pointer-events:/)
      expect(node.inner).toMatch(/^<div class="pointer-events-auto[ "]/)
      expect(node.inner).toContain('<button')
    }
  })

  it('keeps the stage, fold and warehouse controls as buttons a keyboard reaches', () => {
    const { html } = canvas()
    expect(html).toContain('aria-label="Stage test: Up to date"')
    expect(html).toContain('aria-label="Warehouse shop: Not found"')
    expect(canvas([], { warehousesUnread: 'You don’t have access to warehouses in shop' }).html).toContain('aria-label="Warehouse shop: Status not shown"')
    expect(html).toContain('aria-label="prod-* · 5 stages. Show each stage"')
    expect(html).toMatch(/<button type="button"[^>]*>(?:(?!<\/button>).)*>prod-a</)
    expect(html).not.toMatch(/<button[^>]*(tabindex="-1"|disabled)/)
  })

  it('marks the stage a search found with the selection ring, and only that stage', () => {
    const { nodes, html } = canvas(['uat'])
    expect(nodes.filter((n) => n.data.highlighted).map((n) => n.id)).toEqual(['stage:uat'])
    expect(html.match(/ring-2 ring-accent/g)).toHaveLength(1)
    expect(canvas([null]).html).not.toContain('ring-2 ring-accent')
    expect(canvas().nodes.every((n) => n.width === nodeSize(n.data.item).width)).toBe(true)
  })

  // The page keeps the reveal key of the stage it last unfolded for and unfolds again only when the key changes.
  it('unfolds the fan-out holding the stage a search found, and lets a later fold by hand hide it again', () => {
    const folded = canvas(['prod-c'])
    expect(folded.html).not.toContain('ring-2 ring-accent')
    const toUnfold = foldedGroupsOf(folded.graph.groups, new Set(), ['prod-c'])
    expect(toUnfold).toHaveLength(1)
    expect(toUnfold[0].members).toContain('prod-c')
    expect(foldedGroupsOf(folded.graph.groups, new Set(), ['uat'])).toEqual([])

    const expanded = new Set(toUnfold.map((g) => g.id))
    const unfolded = canvas(['prod-c'], { expanded })
    expect(unfolded.nodes.filter((n) => n.data.highlighted).map((n) => n.id)).toEqual(['stage:prod-c'])
    expect(unfolded.html.match(/ring-2 ring-accent/g)).toHaveLength(1)
    expect(foldedGroupsOf(unfolded.graph.groups, expanded, ['prod-c'])).toEqual([])

    expect(selectionRevealKey('prod-c', folded.graph)).toBe(selectionRevealKey('prod-c', unfolded.graph))
    expect(selectionRevealKey('prod-d', folded.graph)).not.toBe(selectionRevealKey('prod-c', folded.graph))
  })
})
