// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ListSkeleton, LoadErrorState, OffsetPager, pageRangeText } from './shared'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

let container: HTMLDivElement
let root: Root
beforeEach(() => {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})
afterEach(() => {
  act(() => root.unmount())
  container.remove()
})
const render = (ui: React.ReactNode) => act(() => root.render(ui))
const button = (name: string) => [...container.querySelectorAll('button')].find((b) => b.textContent === name)!

describe('pageRangeText', () => {
  it('reads a page as a 1-based inclusive range', () => {
    expect(pageRangeText({ offset: 0, count: 50, total: 240 })).toBe('Showing 1–50 of 240')
    expect(pageRangeText({ offset: 200, count: 40, total: 240 })).toBe('Showing 201–240 of 240')
    expect(pageRangeText({ offset: 0, count: 1, total: 1 })).toBe('Showing 1–1 of 1')
  })

  it('never shows a backwards range for a page past the end of a shrunken list', () => {
    expect(pageRangeText({ offset: 50, count: 0, total: 43 })).toBe('No rows on this page · 43 in total')
  })
})

describe('OffsetPager', () => {
  const base = { total: 240, pageSize: 50 }

  it('renders nothing when everything fits on one page', () => {
    render(<OffsetPager {...base} offset={0} count={12} total={12} hasMore={false} onOffset={vi.fn()} />)
    expect(container.innerHTML).toBe('')
  })

  it('disables Previous on the first page and pages forward by pageSize', () => {
    const onOffset = vi.fn()
    render(<OffsetPager {...base} offset={0} count={50} hasMore onOffset={onOffset} />)
    expect(container.textContent).toContain('Showing 1–50 of 240')
    expect(button('Previous').disabled).toBe(true)
    expect(button('Next').disabled).toBe(false)
    act(() => button('Next').click())
    expect(onOffset).toHaveBeenCalledWith(50)
  })

  it('pages back from the middle and disables Next on the last page', () => {
    const onOffset = vi.fn()
    render(<OffsetPager {...base} offset={200} count={40} hasMore={false} onOffset={onOffset} />)
    expect(container.textContent).toContain('Showing 201–240 of 240')
    expect(button('Next').disabled).toBe(true)
    act(() => button('Previous').click())
    expect(onOffset).toHaveBeenCalledWith(150)
  })

  it('never pages back below zero', () => {
    const onOffset = vi.fn()
    render(<OffsetPager {...base} offset={20} count={50} hasMore onOffset={onOffset} />)
    act(() => button('Previous').click())
    expect(onOffset).toHaveBeenCalledWith(0)
  })

  it('keeps Previous available on an empty page past the end and jumps to the last non-empty page', () => {
    const onOffset = vi.fn()
    render(<OffsetPager {...base} offset={150} count={0} total={43} hasMore={false} onOffset={onOffset} />)
    expect(container.textContent).toContain('No rows on this page · 43 in total')
    expect(button('Previous').disabled).toBe(false)
    act(() => button('Previous').click())
    expect(onOffset).toHaveBeenCalledWith(0)

    onOffset.mockClear()
    render(<OffsetPager {...base} offset={150} count={0} total={80} hasMore={false} onOffset={onOffset} />)
    act(() => button('Previous').click())
    expect(onOffset).toHaveBeenCalledWith(50)

    onOffset.mockClear()
    render(<OffsetPager {...base} offset={50} count={0} total={0} hasMore={false} onOffset={onOffset} />)
    act(() => button('Previous').click())
    expect(onOffset).toHaveBeenCalledWith(0)
  })

  it('stays mounted with Previous enabled while a later page is loading or failed, keeping Next focusable during load', () => {
    const onOffset = vi.fn()
    render(<OffsetPager pageSize={50} offset={50} hasMore={false} loading onOffset={onOffset} />)
    expect(button('Previous').disabled).toBe(false)
    expect(button('Next').disabled).toBe(false)
    expect(button('Next').getAttribute('aria-disabled')).toBe('true')
    act(() => button('Next').click())
    expect(onOffset).not.toHaveBeenCalled()

    render(<OffsetPager pageSize={50} offset={50} hasMore={false} onOffset={onOffset} />)
    expect(button('Next').disabled).toBe(true)
    act(() => button('Previous').click())
    expect(onOffset).toHaveBeenCalledWith(0)
  })
})

describe('LoadErrorState', () => {
  it('shows the error message and retries', () => {
    const onRetry = vi.fn()
    render(<LoadErrorState title="Could not load GPU devices" error={new Error('boom 503')} fallback="fallback" onRetry={onRetry} />)
    expect(container.querySelector('h2')!.textContent).toBe('Could not load GPU devices')
    expect(container.textContent).toContain('boom 503')
    expect(container.textContent).not.toContain('fallback')
    expect(button('Retry').className).toBe('btn-brand mt-4 px-4 py-2 text-sm font-medium')
    act(() => button('Retry').click())
    expect(onRetry).toHaveBeenCalledOnce()
  })

  it('falls back to fixed copy when the error is not an Error', () => {
    render(<LoadErrorState title="t" error="nope" fallback="Unexpected error while reading GPU devices." onRetry={vi.fn()} />)
    expect(container.textContent).toContain('Unexpected error while reading GPU devices.')
  })

  it('keeps the retry button mounted and announces status while retrying or waiting for network', () => {
    const onRetry = vi.fn()
    render(<LoadErrorState title="t" error={new Error('boom')} fallback="fallback" retrying onRetry={onRetry} />)
    const retry = button('Retrying…')
    expect(retry.getAttribute('aria-disabled')).toBe('true')
    expect(retry.getAttribute('aria-busy')).toBe('true')
    expect(container.querySelector('[role="status"]')?.textContent).toContain('Retrying')
    act(() => retry.click())
    expect(onRetry).not.toHaveBeenCalled()

    render(<LoadErrorState title="t" error={new Error('boom')} fallback="fallback" paused onRetry={onRetry} />)
    const waiting = button('Waiting for network…')
    expect(waiting.getAttribute('aria-disabled')).toBe('true')
    expect(container.querySelector('[role="status"]')?.textContent).toContain('Waiting for network')
    act(() => waiting.click())
    expect(onRetry).not.toHaveBeenCalled()
  })
})

describe('ListSkeleton', () => {
  it('renders three themed placeholder bars with loading status semantics', () => {
    render(<ListSkeleton label="Loading GPU devices" />)
    const status = container.querySelector('[role="status"]')!
    expect(status.getAttribute('aria-busy')).toBe('true')
    expect(status.getAttribute('aria-label')).toBe('Loading GPU devices')
    const bars = container.querySelectorAll('.animate-pulse')
    expect(bars).toHaveLength(3)
    bars.forEach((b) => expect(b.className).toBe('h-14 animate-pulse rounded-xl border border-theme-border bg-theme-surface'))
  })
})
