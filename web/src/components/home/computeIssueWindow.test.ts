// @vitest-environment jsdom
import { describe, expect, it } from 'vitest'
import { computeIssueWindow, measureIssueRowStride, readElementZoomScale } from './issueWindow'

describe('computeIssueWindow', () => {
  it('starts at index 0 at the top of the list', () => {
    expect(computeIssueWindow({ scrollTop: 0, listOffsetTop: 0, viewHeight: 480, rowHeight: 48, totalCount: 100 })).toEqual({
      start: 0,
      end: 22,
    })
  })

  it('subtracts notice banner height above the list so early issues are never skipped', () => {
    // 400px of stacked notices (> 6 * 48px overscan) sits above the list.
    // Scrolling 380px down to just above row 0 must still keep row 0 mounted.
    const win = computeIssueWindow({ scrollTop: 380, listOffsetTop: 400, viewHeight: 480, rowHeight: 48, totalCount: 100 })
    expect(win.start).toBe(0)
    expect(win.end).toBe(22)

    // Scrolling 10 rows past the notices starts at 10 - 6 = 4.
    const scrolled = computeIssueWindow({ scrollTop: 400 + 480, listOffsetTop: 400, viewHeight: 480, rowHeight: 48, totalCount: 100 })
    expect(scrolled.start).toBe(4)
    expect(scrolled.end).toBe(26)
  })

  it('respects measured row heights under zoom or font scaling and clamps to totalCount', () => {
    const win = computeIssueWindow({ scrollTop: 5000, listOffsetTop: 0, viewHeight: 600, rowHeight: 60, totalCount: 95 })
    expect(win.start).toBe(77)
    expect(win.end).toBe(95)
  })

  it('never yields an empty window when totalCount shrinks below the current scrollTop', () => {
    const win = computeIssueWindow({ scrollTop: 4800, listOffsetTop: 0, viewHeight: 480, rowHeight: 48, totalCount: 30 })
    expect(win.start).toBe(14)
    expect(win.end).toBe(30)
    expect(win.end - win.start).toBeGreaterThan(0)
  })
})

describe('measureIssueRowStride', () => {
  it('preserves fractional stride and skips pinned-focus rows', () => {
    const container = document.createElement('div')
    const pinned = document.createElement('div')
    pinned.dataset.pinnedFocus = 'true'
    pinned.getBoundingClientRect = () => ({ top: -3000, bottom: -2954.375, height: 45.625 } as DOMRect)

    const row0 = document.createElement('div')
    row0.getBoundingClientRect = () => ({ top: 100, bottom: 145.625, height: 45.625 } as DOMRect)

    const row1 = document.createElement('div')
    row1.getBoundingClientRect = () => ({ top: 145.625, bottom: 191.25, height: 45.625 } as DOMRect)

    container.append(pinned, row0, row1)
    expect(measureIssueRowStride(container, 48)).toBe(45.625)
  })

  it('normalizes bounding rects under non-100% desktop CSS zoom back to layout pixels', () => {
    const scroller = document.createElement('div')
    Object.defineProperty(scroller, 'offsetHeight', { configurable: true, value: 426 })
    scroller.getBoundingClientRect = () => ({ height: 383.4 } as DOMRect)
    const zoomScale = readElementZoomScale(scroller)
    expect(zoomScale).toBeCloseTo(0.9, 5)

    const container = document.createElement('div')
    const row0 = document.createElement('div')
    row0.getBoundingClientRect = () => ({ top: 90, bottom: 132.75, height: 42.75 } as DOMRect)
    const row1 = document.createElement('div')
    row1.getBoundingClientRect = () => ({ top: 132.75, bottom: 175.5, height: 42.75 } as DOMRect)
    container.append(row0, row1)

    expect(measureIssueRowStride(container, 48, zoomScale)).toBeCloseTo(47.5, 5)
  })
})
