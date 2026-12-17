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
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      const w = widths.get(this) ?? 60
      return { width: w, height: 16, top: 0, left: 0, right: w, bottom: 16, x: 0, y: 0, toJSON: () => ({}) } as DOMRect
    })

    const { MiddleEllipsis } = await import('./MiddleEllipsis')

    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)

    act(() => {
      root!.render(
        <div>
          <MiddleEllipsis text="alpha-long-resource-name" />
          <MiddleEllipsis text="bravo-long-resource-name" />
          <MiddleEllipsis text="charlie-long-resource-name" />
        </div>,
      )
    })

    expect(getContextSpy).toHaveBeenCalledTimes(1)
    expect(MockResizeObserver.instances).toHaveLength(1)

    const observer = MockResizeObserver.instances[0]
    const wrappers = [...host.querySelectorAll('div > span')] as HTMLElement[]
    expect(wrappers).toHaveLength(3)
    expect(observer.observed.size).toBe(3)

    // Each starts truncated at 60px (6 chars at 10px/char).
    expect(wrappers[0].lastElementChild?.textContent).toContain('…')

    // Unmount the first instance and widen the second; only the remaining two stay observed
    // and resizing the second updates its display cleanly.
    act(() => {
      root!.render(
        <div>
          <MiddleEllipsis text="bravo-long-resource-name" />
          <MiddleEllipsis text="charlie-long-resource-name" />
        </div>,
      )
    })
    expect(observer.observed.size).toBe(2)

    const remaining = [...host.querySelectorAll('div > span')] as HTMLElement[]
    widths.set(remaining[0], 300)
    act(() => observer.trigger(remaining[0]))
    expect(remaining[0].lastElementChild?.textContent).toBe('bravo-long-resource-name')
    expect(remaining[1].lastElementChild?.textContent).toContain('…')
  })

  it('does not leak a prior element font when a subsequent element font assignment is silently rejected', async () => {
    const ctx = makeMockCtx((font) => font.includes('BrokenFont'))
    HTMLCanvasElement.prototype.getContext = vi.fn(() => ctx) as unknown as typeof HTMLCanvasElement.prototype.getContext

    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue(
      { width: 60, height: 16, top: 0, left: 0, right: 60, bottom: 16, x: 0, y: 0, toJSON: () => ({}) } as DOMRect,
    )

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
})
