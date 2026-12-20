// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
import { MemoryRouter, useLocation, useNavigate } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { Node, NodeProps } from '@xyflow/react'
import type { ArchNode } from '../architectureTypes'
import { ArchComponentNode, type ArchFlowNodeData } from './ArchNodes'
import {
  buildScopedResourcesSearch,
  readArchK8sHistoryState,
  type ArchK8sScope,
} from './archK8sScope'
import {
  computeCanvasZoomRect,
  runArchZoomTransition,
  type ArchZoomRect,
} from './archZoomTransition'

vi.mock('@xyflow/react', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@xyflow/react')>()
  return {
    ...actual,
    Handle: () => null,
  }
})

let container: HTMLDivElement | null = null
let root: Root | null = null

afterEach(() => {
  if (root) {
    act(() => root!.unmount())
    root = null
  }
  container?.remove()
  container = null
})

function makeNodeProps(arch: ArchNode, onInspectK8s?: (n: ArchNode) => void, selected = false): NodeProps<Node<ArchFlowNodeData>> {
  return {
    id: arch.id,
    type: 'archComponent',
    data: {
      arch,
      dimmed: false,
      highlighted: false,
      selected,
      onInspectK8s,
    },
    selected,
    dragging: false,
    draggable: false,
    selectable: true,
    deletable: false,
    isConnectable: false,
    zIndex: 0,
    positionAbsoluteX: 0,
    positionAbsoluteY: 0,
  } as NodeProps<Node<ArchFlowNodeData>>
}

describe('ArchComponentNode 1-click K8s affordance', () => {
  it('invokes onInspectK8s and stops click/mousedown propagation on business component cards', () => {
    const parentClick = vi.fn()
    const parentMouseDown = vi.fn()
    const onInspectK8s = vi.fn()

    const serviceNode: ArchNode = {
      id: 'svc:prod/radar-hub',
      name: 'radar-hub',
      namespace: 'prod',
      kind: 'Deployment',
      layer: 'service',
      status: 'healthy',
      reason: 'App service',
    }

    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)

    act(() => {
      root!.render(
        <div onClick={parentClick} onMouseDown={parentMouseDown}>
          <ArchComponentNode {...makeNodeProps(serviceNode, onInspectK8s, true)} />
        </div>,
      )
    })

    const btn = container.querySelector('button[aria-label="Inspect K8s objects for radar-hub"]') as HTMLButtonElement | null
    expect(btn).not.toBeNull()

    act(() => {
      btn!.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
      btn!.click()
    })

    expect(onInspectK8s).toHaveBeenCalledTimes(1)
    expect(onInspectK8s).toHaveBeenCalledWith(serviceNode)
    expect(parentMouseDown).not.toHaveBeenCalled()
    expect(parentClick).not.toHaveBeenCalled()
  })

  it('does not render a K8s button on External nodes', () => {
    const onInspectK8s = vi.fn()
    const externalNode: ArchNode = {
      id: 'ext:stripe',
      name: 'api.stripe.com',
      kind: 'External',
      layer: 'external',
      status: 'neutral',
      reason: 'External API',
    }

    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)

    act(() => {
      root!.render(<ArchComponentNode {...makeNodeProps(externalNode, onInspectK8s, true)} />)
    })

    expect(container.querySelector('button[aria-label^="Inspect K8s objects"]')).toBeNull()
  })
})

describe('Browser Back / Forward history round-trip for archK8sScope', () => {
  it('pushes scoped Resources history entry, pops back to Architecture, and restores on Forward', () => {
    const scope: ArchK8sScope = {
      kind: 'component',
      label: 'radar-hub',
      seeds: [{ kind: 'Deployment', namespace: 'prod', name: 'radar-hub' }],
      namespaces: ['prod'],
      returnContext: {
        domainId: 'dom:prod',
        archView: 'diagram',
        lens: 'structure',
        selectedNodeId: 'svc:prod/radar-hub',
      },
    }

    let navApi!: ReturnType<typeof useNavigate>
    let locApi!: ReturnType<typeof useLocation>

    function Harness() {
      navApi = useNavigate()
      locApi = useLocation()
      return null
    }

    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)

    act(() => {
      root!.render(
        <MemoryRouter initialEntries={['/topology?mode=architecture&namespaces=prod&domain=dom:prod']}>
          <Harness />
        </MemoryRouter>,
      )
    })

    expect(locApi.search).toBe('?mode=architecture&namespaces=prod&domain=dom:prod')
    expect(readArchK8sHistoryState(locApi.state)).toEqual({})

    // Enter scoped K8s objects (push history entry with replace: false)
    act(() => {
      const nextSearch = buildScopedResourcesSearch(locApi.search)
      navApi(
        { pathname: locApi.pathname, search: nextSearch ? `?${nextSearch}` : '' },
        { replace: false, state: { archK8sScope: scope, fromArchitecture: true } },
      )
    })

    expect(locApi.search).toBe('?namespaces=prod')
    expect(readArchK8sHistoryState(locApi.state)).toEqual({
      archK8sScope: scope,
      fromArchitecture: true,
    })

    // Browser Back (or ← Back to Architecture calling navigate(-1))
    act(() => {
      navApi(-1)
    })

    expect(locApi.search).toBe('?mode=architecture&namespaces=prod&domain=dom:prod')
    expect(readArchK8sHistoryState(locApi.state)).toEqual({})

    // Browser Forward restores scoped K8s objects intact
    act(() => {
      navApi(1)
    })

    expect(locApi.search).toBe('?namespaces=prod')
    expect(readArchK8sHistoryState(locApi.state)).toEqual({
      archK8sScope: scope,
      fromArchitecture: true,
    })
  })
})

describe('card-portal View Transition dive helpers', () => {
  it('computes exact card insets, clamps out-of-bounds boxes, and falls back to centered 36% rect', () => {
    const pane = document.createElement('div')
    pane.getBoundingClientRect = () =>
      ({ left: 100, top: 60, width: 800, height: 600, right: 900, bottom: 660, x: 100, y: 60, toJSON: () => ({}) })

    const nodeEl = document.createElement('div')
    nodeEl.setAttribute('data-id', 'svc:prod/radar-hub')
    nodeEl.getBoundingClientRect = () =>
      ({ left: 340, top: 220, width: 244, height: 74, right: 584, bottom: 294, x: 340, y: 220, toJSON: () => ({}) })
    pane.appendChild(nodeEl)

    const boxEl = document.createElement('div')
    boxEl.setAttribute('data-id', 'box:dom:prod')
    boxEl.getBoundingClientRect = () =>
      ({ left: 850, top: 20, width: 200, height: 100, right: 1050, bottom: 120, x: 850, y: 20, toJSON: () => ({}) })
    pane.appendChild(boxEl)

    // Component rect relative to pane (left=240, top=160, w=244, h=74 -> right=316, bottom=366, center=(362, 197))
    expect(computeCanvasZoomRect(pane, 'svc:prod/radar-hub')).toEqual({
      x: 362,
      y: 197,
      top: 160,
      right: 316,
      bottom: 366,
      left: 240,
      width: 244,
      height: 74,
    })

    // Partially off-screen domain box clamped to pane edges: left=750..800 (w=50), top=0..60 (h=60)
    expect(computeCanvasZoomRect(pane, 'dom:prod')).toEqual({
      x: 775,
      y: 30,
      top: 0,
      right: 0,
      bottom: 540,
      left: 750,
      width: 50,
      height: 60,
    })

    // Missing node falls back to centered 36% x 36% portal rect (288 x 216)
    expect(computeCanvasZoomRect(pane, 'missing:node')).toEqual({
      x: 400,
      y: 300,
      top: 192,
      right: 256,
      bottom: 192,
      left: 256,
      width: 288,
      height: 216,
    })
  })

  it('sets all card-portal CSS vars, supports rapid superseding, and cleans up after finished', async () => {
    let resolveFirst!: () => void
    let resolveSecond!: () => void
    const finished1 = new Promise<void>((r) => { resolveFirst = r })
    const finished2 = new Promise<void>((r) => { resolveSecond = r })
    const orig = Reflect.get(document, 'startViewTransition')
    let callCount = 0

    Reflect.set(
      document,
      'startViewTransition',
      vi.fn((cb: () => void | Promise<void>) => {
        callCount += 1
        void cb()
        return {
          finished: callCount === 1 ? finished1 : finished2,
          ready: Promise.resolve(),
          updateCallbackDone: Promise.resolve(),
          skipTransition: () => {},
        }
      }),
    )

    const rect: ArchZoomRect = {
      x: 362,
      y: 197,
      top: 160,
      right: 316,
      bottom: 366,
      left: 240,
      width: 244,
      height: 74,
    }

    try {
      const update1 = vi.fn()
      runArchZoomTransition('zoom-in', rect, update1)
      expect(update1).toHaveBeenCalledTimes(1)
      expect(document.documentElement.dataset.archTransition).toBe('zoom-in')
      expect(document.documentElement.style.getPropertyValue('--arch-zoom-x')).toBe('362px')
      expect(document.documentElement.style.getPropertyValue('--arch-card-top')).toBe('160px')
      expect(document.documentElement.style.getPropertyValue('--arch-card-right')).toBe('316px')
      expect(document.documentElement.style.getPropertyValue('--arch-card-bottom')).toBe('366px')
      expect(document.documentElement.style.getPropertyValue('--arch-card-left')).toBe('240px')
      expect(document.documentElement.style.getPropertyValue('--arch-card-width')).toBe('244px')
      expect(document.documentElement.style.getPropertyValue('--arch-card-height')).toBe('74px')

      // Supersede with zoom-out before zoom-in finishes; finishing #1 must NOT clear #2!
      const update2 = vi.fn()
      runArchZoomTransition('zoom-out', rect, update2)
      expect(document.documentElement.dataset.archTransition).toBe('zoom-out')

      resolveFirst()
      await finished1
      await Promise.resolve()
      expect(document.documentElement.dataset.archTransition).toBe('zoom-out')

      resolveSecond()
      await finished2
      await Promise.resolve()
      expect(document.documentElement.dataset.archTransition).toBeUndefined()
      expect(document.documentElement.style.getPropertyValue('--arch-card-top')).toBe('')
    } finally {
      Reflect.set(document, 'startViewTransition', orig)
    }
  })

  it('runs update synchronously when startViewTransition is unavailable', () => {
    const orig = Reflect.get(document, 'startViewTransition')
    Reflect.deleteProperty(document, 'startViewTransition')
    const update = vi.fn()

    try {
      runArchZoomTransition('zoom-out', undefined, update)
      expect(update).toHaveBeenCalledTimes(1)
      expect(document.documentElement.dataset.archTransition).toBeUndefined()
    } finally {
      Reflect.set(document, 'startViewTransition', orig)
    }
  })
})
