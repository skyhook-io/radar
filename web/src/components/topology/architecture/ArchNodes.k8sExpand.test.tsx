// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { Node, NodeProps } from '@xyflow/react'
import type { ArchNode } from '../architectureTypes'
import { ArchComponentNode, type ArchFlowNodeData } from './ArchNodes'
import {
  computeCanvasZoomOrigin,
  runArchZoomTransition,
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

describe('focal-point View Transition zoom helpers', () => {
  it('computes clamped canvas-local focal center for component and domain nodes', () => {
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
      ({ left: 850, top: -40, width: 200, height: 100, right: 1050, bottom: 60, x: 850, y: -40, toJSON: () => ({}) })
    pane.appendChild(boxEl)

    // Component dead-center relative to pane: (340 + 122 - 100, 220 + 37 - 60) = (362, 197)
    expect(computeCanvasZoomOrigin(pane, 'svc:prod/radar-hub')).toEqual({ x: 362, y: 197 })

    // Domain box resolved via box:<id> and clamped into [0..800, 0..600]
    expect(computeCanvasZoomOrigin(pane, 'dom:prod')).toEqual({ x: 800, y: 0 })

    // Missing node falls back to pane center
    expect(computeCanvasZoomOrigin(pane, 'missing:node')).toEqual({ x: 400, y: 300 })
  })

  it('sets focal CSS vars, supports rapid superseding, and cleans up after finished', async () => {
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

    try {
      const update1 = vi.fn()
      runArchZoomTransition('zoom-in', { x: 362, y: 197 }, update1)
      expect(update1).toHaveBeenCalledTimes(1)
      expect(document.documentElement.dataset.archTransition).toBe('zoom-in')
      expect(document.documentElement.style.getPropertyValue('--arch-zoom-x')).toBe('362px')
      expect(document.documentElement.style.getPropertyValue('--arch-zoom-y')).toBe('197px')

      // Supersede with zoom-out before zoom-in finishes; finishing #1 must NOT clear #2!
      const update2 = vi.fn()
      runArchZoomTransition('zoom-out', { x: 362, y: 197 }, update2)
      expect(document.documentElement.dataset.archTransition).toBe('zoom-out')

      resolveFirst()
      await finished1
      await Promise.resolve()
      expect(document.documentElement.dataset.archTransition).toBe('zoom-out')

      resolveSecond()
      await finished2
      await Promise.resolve()
      expect(document.documentElement.dataset.archTransition).toBeUndefined()
      expect(document.documentElement.style.getPropertyValue('--arch-zoom-x')).toBe('')
      expect(document.documentElement.style.getPropertyValue('--arch-zoom-y')).toBe('')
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
