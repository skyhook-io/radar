// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Issue } from '@skyhook-io/k8s-ui'
import { ProblemsPanel } from './HomeView'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

vi.mock('../diagnose/LocalDiagnoseAction', () => ({
  IssueDiagnoseButton: () => <button type="button">Investigate</button>,
  useIssueDiagnoseShown: () => true,
}))

function makeIssue(i: number, opts?: { firstSeen?: string }): Issue {
  return {
    id: `iss-${i}`,
    severity: i % 3 === 0 ? 'critical' : 'warning',
    source: 'problem',
    category: 'workload',
    category_group: 'workload',
    grouping_scope: 'resource',
    kind: 'Pod',
    group: '',
    namespace: 'default',
    name: `pod-${i}`,
    reason: 'CrashLoopBackOff',
    message: 'Container keeps crashing',
    ...(opts?.firstSeen ? { first_seen: opts.firstSeen } : {}),
  }
}

function mockScrollerGeometry(scroller: HTMLElement, rowHeight: number, viewHeight: number, zoomScale = 1, totalCount?: number) {
  Object.defineProperty(scroller, 'clientHeight', { configurable: true, value: viewHeight })
  Object.defineProperty(scroller, 'offsetHeight', { configurable: true, value: viewHeight })
  if (totalCount !== undefined) {
    Object.defineProperty(scroller, 'scrollHeight', { configurable: true, value: Math.round(totalCount * rowHeight - 1) })
  }
  scroller.getBoundingClientRect = () => ({
    top: 0,
    bottom: viewHeight * zoomScale,
    height: viewHeight * zoomScale,
    left: 0,
    right: 360 * zoomScale,
    width: 360 * zoomScale,
    x: 0,
    y: 0,
    toJSON: () => {},
  })
  const listWrap = scroller.querySelector('[data-issue-list-wrap="true"]') as HTMLElement | null
  if (listWrap) {
    listWrap.getBoundingClientRect = () => ({
      top: -scroller.scrollTop * zoomScale,
      bottom: (viewHeight - scroller.scrollTop) * zoomScale,
      height: viewHeight * zoomScale,
      left: 0,
      right: 360 * zoomScale,
      width: 360 * zoomScale,
      x: 0,
      y: -scroller.scrollTop * zoomScale,
      toJSON: () => {},
    })
  }
  const list = scroller.querySelector('[role="list"]')
  if (list) {
    let flowIdx = 0
    for (let i = 0; i < list.children.length; i++) {
      const child = list.children[i] as HTMLElement
      if (child.dataset.pinnedFocus === 'true') continue
      const top = flowIdx * rowHeight * zoomScale
      child.getBoundingClientRect = () => ({
        top,
        bottom: top + rowHeight * zoomScale,
        height: rowHeight * zoomScale,
        left: 0,
        right: 360 * zoomScale,
        width: 360 * zoomScale,
        x: 0,
        y: top,
        toJSON: () => {},
      })
      flowIdx++
    }
  }
}

describe('ProblemsPanel windowing behavior', () => {
  let host: HTMLDivElement | null = null
  let root: Root | null = null
  let origGetContext: typeof HTMLCanvasElement.prototype.getContext

  beforeEach(() => {
    origGetContext = HTMLCanvasElement.prototype.getContext
    HTMLCanvasElement.prototype.getContext = (() => null) as unknown as typeof HTMLCanvasElement.prototype.getContext
  })

  afterEach(() => {
    HTMLCanvasElement.prototype.getContext = origGetContext
    if (root) {
      act(() => { root!.unmount() })
      root = null
    }
    if (host) {
      host.remove()
      host = null
    }
  })

  function mount(issues: Issue[]) {
    if (!host) {
      host = document.createElement('div')
      document.body.appendChild(host)
      root = createRoot(host)
    }
    act(() => {
      root!.render(
        <ProblemsPanel
          issues={issues}
          issueCount={issues.length}
          onRetryIssues={() => {}}
          hasData
          isLoading={false}
          isRefreshing={false}
          error={null}
          totalReturned={issues.length}
          onNavigateToIssues={() => {}}
          onResourceClick={() => {}}
        />,
      )
    })
    return host.querySelector('.overflow-y-auto') as HTMLDivElement
  }

  it('keeps the focused row mounted and focused when scrolled outside the active window', () => {
    const issues = Array.from({ length: 120 }, (_, i) => makeIssue(i, { firstSeen: '2026-12-16T00:00:00Z' }))
    const scroller = mount(issues)
    mockScrollerGeometry(scroller, 48, 480)

    const firstRowButton = scroller.querySelector('[role="listitem"] button') as HTMLButtonElement
    act(() => { firstRowButton.focus() })
    expect(document.activeElement).toBe(firstRowButton)

    act(() => {
      scroller.scrollTop = 3000
      scroller.dispatchEvent(new Event('scroll'))
    })

    expect(document.activeElement).toBe(firstRowButton)
    expect(scroller.querySelectorAll('[data-pinned-focus="true"]').length).toBe(1)

    act(() => { firstRowButton.blur() })
    expect(scroller.querySelectorAll('[data-pinned-focus="true"]').length).toBe(0)
  })

  it('preserves the anchored issue position when new issues are prepended on refresh', () => {
    const initial = Array.from({ length: 200 }, (_, i) => makeIssue(i, { firstSeen: '2026-12-16T00:00:00Z' }))
    const scroller = mount(initial)
    mockScrollerGeometry(scroller, 48, 480)

    act(() => {
      scroller.scrollTop = 80 * 48
      scroller.dispatchEvent(new Event('scroll'))
    })
    expect(scroller.scrollTop).toBe(3840)

    // Prepend 30 new issues (keeping total at 200): iss-80 moves from index 80 to index 110.
    const refreshed = [
      ...Array.from({ length: 30 }, (_, i) => makeIssue(9000 + i, { firstSeen: '2026-12-16T00:00:00Z' })),
      ...initial.slice(0, 170),
    ]
    mount(refreshed)
    expect(scroller.scrollTop).toBe(110 * 48)
    const mountedPositions = Array.from(scroller.querySelectorAll('[role="listitem"]')).map((el) =>
      Number(el.getAttribute('aria-posinset')),
    )
    expect(mountedPositions).toContain(111) // 1-based position of iss-80
  })

  it('mounts the trailing rows when a long list shrinks while scrolled to the bottom', () => {
    const initial = Array.from({ length: 200 }, (_, i) => makeIssue(i, { firstSeen: '2026-12-16T00:00:00Z' }))
    const scroller = mount(initial)
    mockScrollerGeometry(scroller, 48, 480)

    act(() => {
      scroller.scrollTop = 8000
      scroller.dispatchEvent(new Event('scroll'))
    })

    const shrunk = Array.from({ length: 40 }, (_, i) => makeIssue(i, { firstSeen: '2026-12-16T00:00:00Z' }))
    mount(shrunk)
    const rows = Array.from(scroller.querySelectorAll('[role="listitem"]'))
    expect(rows.length).toBeGreaterThan(0)
    expect(rows[rows.length - 1].getAttribute('aria-posinset')).toBe('40')
    expect(rows[rows.length - 1].textContent).toContain('pod-39')
  })

  it('resets stale window state when the list empties between scope switches', () => {
    const initial = Array.from({ length: 100 }, (_, i) => makeIssue(i))
    const scroller = mount(initial)
    mockScrollerGeometry(scroller, 48, 480)

    act(() => {
      scroller.scrollTop = 70 * 48
      scroller.dispatchEvent(new Event('scroll'))
    })

    // Cold namespace switch empties the list and resets scrollTop to 0.
    mount([])
    scroller.scrollTop = 0

    // New data arrives: first row must be index 1, not stale index 70.
    const nextScope = Array.from({ length: 100 }, (_, i) => makeIssue(500 + i))
    const nextScroller = mount(nextScope)
    const firstRow = nextScroller.querySelector('[role="listitem"]')
    expect(firstRow?.getAttribute('aria-posinset')).toBe('1')
    expect(firstRow?.textContent).toContain('pod-500')
  })

  it('re-establishes a replacement anchor when the anchored issue disappears on refresh', () => {
    const initial = Array.from({ length: 200 }, (_, i) => makeIssue(i, { firstSeen: '2026-12-16T00:00:00Z' }))
    const scroller = mount(initial)
    mockScrollerGeometry(scroller, 48, 480, 1, 200)

    act(() => {
      scroller.scrollTop = 80 * 48
      scroller.dispatchEvent(new Event('scroll'))
    })

    // Remove iss-80 (the anchor): replacement anchor should bind to iss-81.
    const without80 = initial.filter((item) => item.id !== 'iss-80')
    mount(without80)
    mockScrollerGeometry(scroller, 48, 480, 1, without80.length)

    // Prepend 30 new issues: iss-81 moves from index 80 to index 110.
    const prepended = [
      ...Array.from({ length: 30 }, (_, i) => makeIssue(9000 + i, { firstSeen: '2026-12-16T00:00:00Z' })),
      ...without80.slice(0, 170),
    ]
    mount(prepended)
    expect(scroller.scrollTop).toBe(110 * 48)
  })

  it('preserves sequential Tab and Shift+Tab adjacency from a pinned-focus row', () => {
    const issues = Array.from({ length: 200 }, (_, i) => makeIssue(i))
    const scroller = mount(issues)
    mockScrollerGeometry(scroller, 48, 480, 1, 200)

    // Focus the Investigate button (last focusable) on issue 0, scroll far down, press Tab -> issue 1.
    const row0Buttons = scroller.querySelectorAll('[data-issue-id="iss-0"] button')
    const row0Last = row0Buttons[row0Buttons.length - 1] as HTMLButtonElement
    act(() => { row0Last.focus() })
    act(() => {
      scroller.scrollTop = 3200
      scroller.dispatchEvent(new Event('scroll'))
    })
    expect(scroller.querySelector('[data-issue-id="iss-0"]')?.getAttribute('data-pinned-focus')).toBe('true')

    act(() => {
      row0Last.dispatchEvent(new KeyboardEvent('keydown', { key: 'Tab', bubbles: true, cancelable: true }))
    })
    expect((document.activeElement as HTMLElement | null)?.closest('[data-issue-id]')?.getAttribute('data-issue-id')).toBe('iss-1')

    // Reverse from a boundary row: scroll down so window starts > 0, focus first mounted row, Shift+Tab -> previous issue.
    act(() => {
      scroller.scrollTop = 12 * 48
      scroller.dispatchEvent(new Event('scroll'))
    })
    const firstMountedRow = scroller.querySelector('[role="listitem"]:not([data-pinned-focus="true"])') as HTMLElement
    const firstMountedIdx = Number(firstMountedRow.getAttribute('aria-posinset')) - 1
    expect(firstMountedIdx).toBeGreaterThan(0)
    const firstMountedBtn = firstMountedRow.querySelector('button') as HTMLButtonElement
    act(() => { firstMountedBtn.focus() })
    act(() => {
      firstMountedBtn.dispatchEvent(new KeyboardEvent('keydown', { key: 'Tab', shiftKey: true, bubbles: true, cancelable: true }))
    })
    expect((document.activeElement as HTMLElement | null)?.closest('[data-issue-id]')?.getAttribute('data-issue-id')).toBe(`iss-${firstMountedIdx - 1}`)

    // Forward from last mounted row: Tab -> next unmounted issue.
    const mountedRows = Array.from(scroller.querySelectorAll('[role="listitem"]:not([data-pinned-focus="true"])')) as HTMLElement[]
    const lastMountedRow = mountedRows[mountedRows.length - 1]
    const lastMountedIdx = Number(lastMountedRow.getAttribute('aria-posinset')) - 1
    expect(lastMountedIdx).toBeLessThan(issues.length - 1)
    const lastMountedBtns = lastMountedRow.querySelectorAll('button')
    const lastMountedBtn = lastMountedBtns[lastMountedBtns.length - 1] as HTMLButtonElement
    act(() => { lastMountedBtn.focus() })
    act(() => {
      lastMountedBtn.dispatchEvent(new KeyboardEvent('keydown', { key: 'Tab', bubbles: true, cancelable: true }))
    })
    expect((document.activeElement as HTMLElement | null)?.closest('[data-issue-id]')?.getAttribute('data-issue-id')).toBe(`iss-${lastMountedIdx + 1}`)

    // Entering the list from after it (e.g. Shift+Tab from footer) lands on the final issue.
    act(() => {
      scroller.scrollTop = 0
      scroller.dispatchEvent(new Event('scroll'))
    })
    const endSentinel = scroller.querySelector('[data-window-sentinel="end"]') as HTMLElement
    expect(endSentinel).not.toBeNull()
    act(() => { endSentinel.focus() })
    expect((document.activeElement as HTMLElement | null)?.closest('[data-issue-id]')?.getAttribute('data-issue-id')).toBe('iss-199')
  })

  it('does not leave a stale pendingScrollTop after ResizeObserver grows the viewport at the bottom', () => {
    const origRO = globalThis.ResizeObserver
    let roCallback: (() => void) | null = null
    globalThis.ResizeObserver = class {
      constructor(cb: () => void) { roCallback = cb }
      observe() {}
      disconnect() {}
      unobserve() {}
    } as unknown as typeof ResizeObserver

    try {
      const issues = Array.from({ length: 120 }, (_, i) => makeIssue(i))
      const scroller = mount(issues)
      mockScrollerGeometry(scroller, 48, 480, 1, 120)

      act(() => {
        scroller.scrollTop = 120 * 48 - 1 - 480
        scroller.dispatchEvent(new Event('scroll'))
      })

      // Grow viewport slightly at bottom; browser clamps scrollTop down.
      mockScrollerGeometry(scroller, 48, 500, 1, 120)
      scroller.scrollTop = 120 * 48 - 1 - 500
      act(() => { roCallback?.() })

      // User scrolls up: must NOT be yanked back to the bottom.
      const scrollUpTarget = scroller.scrollTop - 300
      act(() => {
        scroller.scrollTop = scrollUpTarget
        scroller.dispatchEvent(new Event('scroll'))
      })
      expect(scroller.scrollTop).toBe(scrollUpTarget)
    } finally {
      globalThis.ResizeObserver = origRO
    }
  })

  it('preserves the anchored row when notice height grows via ResizeObserver without prop changes', () => {
    const origRO = globalThis.ResizeObserver
    let roCallback: (() => void) | null = null
    globalThis.ResizeObserver = class {
      constructor(cb: () => void) { roCallback = cb }
      observe() {}
      disconnect() {}
      unobserve() {}
    } as unknown as typeof ResizeObserver

    try {
      const issues = Array.from({ length: 120 }, (_, i) => makeIssue(i))
      const scroller = mount(issues)
      mockScrollerGeometry(scroller, 48, 480, 1, 120)

      act(() => {
        scroller.scrollTop = 60 * 48
        scroller.dispatchEvent(new Event('scroll'))
      })
      expect(scroller.scrollTop).toBe(2880)

      // Simulate a notice banner re-wrapping 80px taller above listWrap.
      const listWrap = scroller.querySelector('[data-issue-list-wrap="true"]') as HTMLElement
      listWrap.getBoundingClientRect = () => ({
        top: 80 - scroller.scrollTop,
        bottom: 80 + 480 - scroller.scrollTop,
        height: 480,
        left: 0,
        right: 360,
        width: 360,
        x: 0,
        y: 80 - scroller.scrollTop,
        toJSON: () => {},
      })
      act(() => { roCallback?.() })
      expect(scroller.scrollTop).toBe(2960)
    } finally {
      globalThis.ResizeObserver = origRO
    }
  })
})
