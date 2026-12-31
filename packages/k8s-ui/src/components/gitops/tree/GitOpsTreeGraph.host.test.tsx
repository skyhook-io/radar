// @vitest-environment jsdom
import { act, type ComponentProps } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { GitOpsResourceTree, GitOpsTreeNode } from '../../../types'
import { GitOpsTreeGraph } from './GitOpsTreeGraph'

const node = (id: string, kind: string, role: GitOpsTreeNode['role'] = 'declared'): GitOpsTreeNode => ({ id, ref: { kind, name: id, namespace: 'shop' }, role, tool: 'fluxcd' })
const root = node('apps', 'Kustomization', 'root')
const configs = ['web-a', 'web-b', 'api-a', 'api-b'].map((id) => node(id, 'ConfigMap'))
const tree: GitOpsResourceTree = {
  root,
  nodes: [root, ...configs],
  edges: configs.map((c) => ({ source: root.id, target: c.id, type: 'owns' })),
}

let host: HTMLDivElement
let reactRoot: Root
const show = (query: string, props: Partial<ComponentProps<typeof GitOpsTreeGraph>> = {}) => act(async () => reactRoot.render(<GitOpsTreeGraph tree={tree} query={query} onQueryChange={() => {}} showToolbar={false} {...props} />))
const openGroup = () => act(async () => host.querySelector<HTMLElement>('[data-id="apps/compact/ConfigMap"]')!.click())
const cards = () => [...host.querySelectorAll('.react-flow__node')].map((n) => n.getAttribute('data-id')).sort()

beforeEach(() => {
  ;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  host = document.body.appendChild(document.createElement('div'))
  reactRoot = createRoot(host)
})
afterEach(async () => {
  await act(async () => reactRoot.unmount())
  host.remove()
  vi.unstubAllGlobals()
})

describe('GitOpsTreeGraph text filter', () => {
  it('folds a group opened inside a search again once the search is cleared', async () => {
    await show('web-')
    expect(cards()).toEqual(['apps', 'apps/compact/ConfigMap'])
    await openGroup()
    expect(cards()).toEqual(['apps', 'web-a', 'web-b'])
    await show('')
    expect(cards()).toEqual(['apps', 'apps/compact/ConfigMap'])
  })

  it('folds an opened group again when a facet or the preset changes', async () => {
    const folded = ['apps', 'apps/compact/ConfigMap']
    await show('web-')
    await openGroup()
    await show('web-', { filters: { namespaces: ['shop'] } })
    expect(cards()).toEqual(folded)
    const filters = { kinds: ['ConfigMap'] }
    await show('web-', { filters })
    await openGroup()
    await show('web-', { filters, preset: 'full' })
    await show('web-', { filters, preset: 'compact' })
    expect(cards()).toEqual(folded)
  })

  it('says so when nothing matches', async () => {
    await show('nope')
    expect(cards()).toEqual(['apps'])
    expect(host.querySelector('[role="status"]')?.textContent).toBe('No resources in this view match the filters')
    await show('web-a')
    expect(host.querySelector('[role="status"]')).toBeNull()
  })
})
