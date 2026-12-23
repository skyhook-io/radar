// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

class MockResizeObserver {
  static instances: MockResizeObserver[] = []
  observed = new Set<Element>()
  private cb: ResizeObserverCallback

  constructor(cb: ResizeObserverCallback) {
    this.cb = cb
    MockResizeObserver.instances.push(this)
  }

  observe(el: Element) {
    this.observed.add(el)
  }

  unobserve(el: Element) {
    this.observed.delete(el)
  }

  disconnect() {
    this.observed.clear()
  }

  trigger(target: Element) {
    this.cb([{ target } as ResizeObserverEntry], this as unknown as ResizeObserver)
  }

  triggerBatch(targets: Element[]) {
    this.cb(targets.map((target) => ({ target } as ResizeObserverEntry)), this as unknown as ResizeObserver)
  }
}

function makeMockCtx(rejectFont?: (font: string) => boolean) {
  let currentFont = '10px sans-serif'
  return {
    get font() {
      return currentFont
    },
    set font(v: string) {
      if (rejectFont?.(v)) return
      currentFont = v
    },
    // Fixed 10px per character so width math is deterministic.
    measureText: (s: string) => ({ width: s.length * 10 }) as TextMetrics,
  } as unknown as CanvasRenderingContext2D
}

// The ghost is as wide as its text at 10px per character; a wrapper is boxWidth
// wide. scale stands for anything that enlarges both: zoom or a transform.
function mockLayout(boxWidth: (el: Element) => number, scale = 1) {
  vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
    const isGhost = this.getAttribute('aria-hidden') === 'true'
    return { width: (isGhost ? this.textContent!.length * 10 : boxWidth(this)) * scale } as DOMRect
  })
}

let root: Root | undefined
let host: HTMLDivElement | undefined
let origResizeObserver: typeof globalThis.ResizeObserver | undefined
let origGetContext: typeof HTMLCanvasElement.prototype.getContext

beforeEach(() => {
  vi.resetModules()
  MockResizeObserver.instances = []
  origResizeObserver = globalThis.ResizeObserver
  origGetContext = HTMLCanvasElement.prototype.getContext
  globalThis.ResizeObserver = MockResizeObserver as unknown as typeof ResizeObserver
})

afterEach(() => {
  act(() => root?.unmount())
  host?.remove()
  root = undefined
  host = undefined
  if (origResizeObserver === undefined) {
    delete (globalThis as { ResizeObserver?: unknown }).ResizeObserver
  } else {
    globalThis.ResizeObserver = origResizeObserver
  }
  HTMLCanvasElement.prototype.getContext = origGetContext
  vi.restoreAllMocks()
})

describe('MiddleEllipsis shared resources', () => {
  it('shares one Canvas2D context and one ResizeObserver across many instances and cleans up on unmount', async () => {
    const getContextSpy = vi.fn(() => makeMockCtx())
    HTMLCanvasElement.prototype.getContext = getContextSpy as unknown as typeof HTMLCanvasElement.prototype.getContext

    const widths = new WeakMap<Element, number>()
    mockLayout((el) => widths.get(el) ?? 60)

    const { MiddleEllipsis } = await import('./MiddleEllipsis')

    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)

    act(() => {
      root!.render(
        <div>
          <MiddleEllipsis key="alpha" text="alpha-long-resource-name" />
          <MiddleEllipsis key="bravo" text="bravo-long-resource-name" />
          <MiddleEllipsis key="charlie" text="charlie-long-resource-name" />
        </div>,
      )
    })

    expect(getContextSpy).toHaveBeenCalledTimes(1)
    expect(MockResizeObserver.instances).toHaveLength(1)

    const observer = MockResizeObserver.instances[0]
    const [alphaEl, bravoEl, charlieEl] = [...host.querySelectorAll('div > span')] as HTMLElement[]
    expect([alphaEl, bravoEl, charlieEl]).toHaveLength(3)
    expect(observer.observed.size).toBe(3)

    // Each starts truncated at 60px (6 chars at 10px/char).
    expect(alphaEl.lastElementChild?.textContent).toContain('…')

    // Unmount the first instance while preserving sibling identities; only the
    // unmounted element is unobserved and resizing a surviving sibling still updates it.
    act(() => {
      root!.render(
        <div>
          <MiddleEllipsis key="bravo" text="bravo-long-resource-name" />
          <MiddleEllipsis key="charlie" text="charlie-long-resource-name" />
        </div>,
      )
    })
    expect(observer.observed.has(alphaEl)).toBe(false)
    expect(observer.observed.has(bravoEl)).toBe(true)
    expect(observer.observed.has(charlieEl)).toBe(true)
    expect(observer.observed.size).toBe(2)

    const remaining = [...host.querySelectorAll('div > span')] as HTMLElement[]
    expect(remaining[0]).toBe(bravoEl)
    expect(remaining[1]).toBe(charlieEl)
    widths.set(bravoEl, 300)
    act(() => observer.trigger(bravoEl))
    expect(bravoEl.lastElementChild?.textContent).toBe('bravo-long-resource-name')
    expect(charlieEl.lastElementChild?.textContent).toContain('…')
  })

  it('does not leak a prior element font when a subsequent element font assignment is silently rejected', async () => {
    const ctx = makeMockCtx((font) => font.includes('BrokenFont'))
    HTMLCanvasElement.prototype.getContext = vi.fn(() => ctx) as unknown as typeof HTMLCanvasElement.prototype.getContext

    mockLayout(() => 60)

    const { MiddleEllipsis } = await import('./MiddleEllipsis')

    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)

    act(() => {
      root!.render(
        <div>
          <span style={{ fontSize: '12px', fontFamily: 'Inter' }}>
            <MiddleEllipsis text="first-element-truncated" />
          </span>
          <span style={{ fontSize: '12px', fontFamily: 'BrokenFont' }}>
            <MiddleEllipsis text="second-element-falls-back" />
          </span>
        </div>,
      )
    })

    const wrappers = [...host.querySelectorAll('div > span > span')] as HTMLElement[]
    expect(wrappers).toHaveLength(2)
    // First element has a valid font and truncates to fit 60px.
    expect(wrappers[0].lastElementChild?.textContent).toContain('…')
    // Second element's font assignment is rejected: shared ctx must reset to default
    // and bail out to full-text render rather than inheriting "Inter".
    expect(wrappers[1].lastElementChild?.textContent).toBe('second-element-falls-back')
  })

  it.each([0.5, 0.97, 1, 1.5])('fits text to its box when both are drawn at %s times their size', async (scale) => {
    HTMLCanvasElement.prototype.getContext = vi.fn(() => makeMockCtx()) as unknown as typeof HTMLCanvasElement.prototype.getContext
    const widths = new WeakMap<Element, number>()
    mockLayout((el) => widths.get(el) ?? 95, scale)
    const { MiddleEllipsis } = await import('./MiddleEllipsis')
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)
    act(() => root!.render(<MiddleEllipsis text="ten-chars!" />))
    const wrapper = host.querySelector('span')!
    expect(wrapper.lastElementChild?.textContent).toBe('ten-…ars!')
    widths.set(wrapper, 100)
    act(() => MockResizeObserver.instances[0].trigger(wrapper))
    expect(wrapper.lastElementChild?.textContent).toBe('ten-chars!')
  })

  it.each([
    { boxWidth: 100, shown: 'ten-chars!' },
    { boxWidth: 99.99999, shown: 'ten-chars!' },
    { boxWidth: 99, shown: 'ten-…ars!' },
  ])('shows a 100px name as $shown in a box of $boxWidth px, though the canvas measures it wider', async ({ boxWidth, shown }) => {
    const ctx = makeMockCtx()
    ctx.measureText = (s: string) => ({ width: s.length * 10.02 }) as TextMetrics
    HTMLCanvasElement.prototype.getContext = vi.fn(() => ctx) as unknown as typeof HTMLCanvasElement.prototype.getContext
    mockLayout(() => boxWidth)
    const { MiddleEllipsis } = await import('./MiddleEllipsis')
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)
    act(() => root!.render(<MiddleEllipsis text="ten-chars!" />))
    expect(host.querySelector('span')?.lastElementChild?.textContent).toBe(shown)
  })

  it('unmounts cleanly when ResizeObserver omits unobserve (minimal test stubs)', async () => {
    HTMLCanvasElement.prototype.getContext = vi.fn(() => makeMockCtx()) as unknown as typeof HTMLCanvasElement.prototype.getContext
    globalThis.ResizeObserver = class {
      observe() {}
      disconnect() {}
    } as unknown as typeof ResizeObserver

    const { MiddleEllipsis } = await import('./MiddleEllipsis')

    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)

    act(() => {
      root!.render(<MiddleEllipsis text="stub-observer-name" />)
    })
    expect(() => act(() => root!.unmount())).not.toThrow()
    root = undefined
  })

  it('retries getContext if an earlier mount received null', async () => {
    const getContextSpy = vi.fn<() => CanvasRenderingContext2D | null>()
      .mockReturnValueOnce(null)
      .mockReturnValue(makeMockCtx())
    HTMLCanvasElement.prototype.getContext = getContextSpy as unknown as typeof HTMLCanvasElement.prototype.getContext

    mockLayout(() => 60)

    const { MiddleEllipsis } = await import('./MiddleEllipsis')

    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)

    act(() => {
      root!.render(<MiddleEllipsis key="first" text="first-long-resource-name" />)
    })
    expect(host.querySelector('span')?.lastElementChild?.textContent).toBe('first-long-resource-name')

    act(() => {
      root!.render(
        <div>
          <MiddleEllipsis key="first" text="first-long-resource-name" />
          <MiddleEllipsis key="second" text="second-long-resource-name" />
        </div>,
      )
    })
    const wrappers = [...host.querySelectorAll('div > span')] as HTMLElement[]
    expect(wrappers[1].lastElementChild?.textContent).toContain('…')
    expect(getContextSpy).toHaveBeenCalledTimes(2)
  })

  it('isolates exceptions in one observer entry so sibling entries in the same batch still resize', async () => {
    HTMLCanvasElement.prototype.getContext = vi.fn(() => makeMockCtx()) as unknown as typeof HTMLCanvasElement.prototype.getContext
    const widths = new WeakMap<Element, number>()
    mockLayout((el) => widths.get(el) ?? 60)
    const errSpy = typeof reportError === 'function'
      ? vi.spyOn(globalThis, 'reportError').mockImplementation(() => {})
      : vi.spyOn(console, 'error').mockImplementation(() => {})

    const { MiddleEllipsis } = await import('./MiddleEllipsis')

    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)

    let shouldThrow = false
    act(() => {
      root!.render(
        <div>
          <MiddleEllipsis
            key="a"
            text="first-long-resource-name"
            onTruncatedChange={() => { if (shouldThrow) throw new Error('boom') }}
          />
          <MiddleEllipsis key="b" text="second-long-resource-name" />
        </div>,
      )
    })

    const [elA, elB] = [...host.querySelectorAll('div > span')] as HTMLElement[]
    shouldThrow = true
    widths.set(elA, 300)
    widths.set(elB, 300)

    act(() => MockResizeObserver.instances[0].triggerBatch([elA, elB]))

    expect(errSpy).toHaveBeenCalledTimes(1)
    expect(elB.lastElementChild?.textContent).toBe('second-long-resource-name')
  })
})
