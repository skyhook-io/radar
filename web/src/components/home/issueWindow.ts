export const ISSUE_WINDOW_THRESHOLD = 24
export const ISSUE_ROW_ESTIMATED_HEIGHT = 48
export const ISSUE_WINDOW_OVERSCAN = 6
export const ISSUE_WINDOW_INITIAL_END = 24

export interface IssueWindowRange {
  start: number
  end: number
}

/** Returns the effective CSS zoom scale of `el` (e.g. `0.9` under Radar Desktop's
 *  90% CSS zoom), so `getBoundingClientRect()` deltas can be normalized back into
 *  the layout pixel space used by `scrollTop`, `clientHeight`, and spacer heights. */
export function readElementZoomScale(el: HTMLElement): number {
  const layoutHeight = el.offsetHeight
  if (layoutHeight <= 0) return 1
  const rectHeight = el.getBoundingClientRect().height
  return rectHeight > 0 ? rectHeight / layoutHeight : 1
}

/** Measures the exact per-row vertical stride in CSS layout pixels from
 *  consecutive in-flow rows (skipping any `data-pinned-focus` rows positioned
 *  outside the normal flow). Measuring `row[1].top - row[0].top` preserves full
 *  subpixel precision and includes each row's bottom border without double-counting
 *  or omitting it. */
export function measureIssueRowStride(container: HTMLElement | null, fallback: number, zoomScale = 1): number {
  if (!container) return fallback
  const safeScale = zoomScale > 0 ? zoomScale : 1
  const flowRows: HTMLElement[] = []
  for (let i = 0; i < container.children.length; i++) {
    const child = container.children[i] as HTMLElement
    if (child.dataset.pinnedFocus === 'true') continue
    flowRows.push(child)
    if (flowRows.length === 2) break
  }
  if (flowRows.length === 0) return fallback
  if (flowRows.length >= 2) {
    const stride = flowRows[1].getBoundingClientRect().top - flowRows[0].getBoundingClientRect().top
    if (stride > 0) return stride / safeScale
    if (flowRows[0].offsetHeight > 0) return flowRows[0].offsetHeight
  }
  const rectHeight = flowRows[0].getBoundingClientRect().height
  if (rectHeight > 0) return rectHeight / safeScale
  return flowRows[0].offsetHeight > 0 ? flowRows[0].offsetHeight : fallback
}

/** Pure window-range calculation for ProblemsPanel's fixed-height issue list.
 *  Subtracts `listOffsetTop` (notices rendered above the list inside the same
 *  scroll container) so early issues are never skipped past row 0, and clamps
 *  `start` so shrinking the list while scrolled down never yields an empty slice. */
export function computeIssueWindow({
  scrollTop,
  listOffsetTop,
  viewHeight,
  rowHeight = ISSUE_ROW_ESTIMATED_HEIGHT,
  totalCount,
  overscan = ISSUE_WINDOW_OVERSCAN,
}: {
  scrollTop: number
  listOffsetTop: number
  viewHeight: number
  rowHeight?: number
  totalCount: number
  overscan?: number
}): IssueWindowRange {
  if (totalCount <= 0) return { start: 0, end: 0 }
  const safeRowHeight = rowHeight > 0 ? rowHeight : ISSUE_ROW_ESTIMATED_HEIGHT
  const listScrollTop = Math.max(0, scrollTop - Math.max(0, listOffsetTop))
  const visibleCount = Math.ceil(Math.max(0, viewHeight) / safeRowHeight)
  const maxStart = Math.max(0, totalCount - visibleCount - overscan)
  const rawStart = Math.max(0, Math.floor(listScrollTop / safeRowHeight) - overscan)
  const start = Math.min(rawStart, maxStart)
  const end = Math.min(totalCount, start + visibleCount + overscan * 2)
  return { start, end }
}
