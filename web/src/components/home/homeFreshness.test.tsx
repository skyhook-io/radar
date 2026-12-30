// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToString } from 'react-dom/server'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { FreshnessControl } from '@skyhook-io/k8s-ui'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

// Home's freshness: only the refresh icon while it's current, words beside it
// only when the figures may be behind.
const words = (props: Partial<Parameters<typeof FreshnessControl>[0]>) => {
  const host = document.createElement('div')
  host.innerHTML = renderToString(<FreshnessControl compact mode="auto" dataUpdatedAt={Date.now()} onRefresh={() => {}} {...props} />)
  const label = host.querySelector('span.text-xs')
  return { text: label?.textContent ?? '', amber: !!label?.className.includes('text-amber-600'), dot: !!host.querySelector('.rounded-full') }
}

afterEach(() => {
  vi.useRealTimers()
  document.body.innerHTML = ''
})

describe('Home freshness', () => {
  it('stays quiet while auto-updating: the icon alone, no words and no dot', () => {
    expect(words({})).toEqual({ text: '', amber: false, dot: false })
  })

  it('says when it is current only in the refresh icon’s tooltip', () => {
    vi.useFakeTimers()
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    act(() => root.render(<FreshnessControl compact mode="auto" dataUpdatedAt={Date.now()} onRefresh={() => {}} />))
    act(() => host.querySelector('button')!.focus())
    act(() => vi.advanceTimersByTime(500))
    expect(document.querySelector('[role="tooltip"]')?.textContent).toBe('Auto-updating · updated just now')
    act(() => root.unmount())
  })

  it('says in amber when the refresh failed, the link is down or updates are paused', () => {
    expect(words({ refreshFailed: true })).toMatchObject({ text: 'Couldn’t refresh', amber: true })
    expect(words({ connectionState: 'disconnected' })).toMatchObject({ text: 'Reconnecting…', amber: true })
    expect(words({ paused: true })).toMatchObject({ text: 'Paused', amber: true })
  })

  it('shows no success check when the refresh it ran failed', async () => {
    vi.useFakeTimers()
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    act(() => root.render(<FreshnessControl compact mode="auto" dataUpdatedAt={Date.now()} onRefresh={() => Promise.resolve()} refreshFailed />))
    await act(async () => { host.querySelector('button')!.click() })
    await act(async () => { vi.advanceTimersByTime(500) })
    expect(host.querySelector('.text-emerald-500')).toBeNull()
    act(() => root.unmount())
  })

  it('keeps the first sync quiet: progress, not a fault', () => {
    expect(words({ connectionState: 'syncing' })).toMatchObject({ text: 'Loading cluster data…', amber: false })
  })
})

describe('Non-Home freshness', () => {
  it('renders a static green dot without idle pulse when non-compact auto-updating is connected', () => {
    const host = document.createElement('div')
    host.innerHTML = renderToString(<FreshnessControl mode="auto" dataUpdatedAt={Date.now()} />)
    const dot = host.querySelector('.rounded-full')
    expect(dot?.className).toContain('bg-green-500')
    expect(dot?.className).not.toContain('animate-pulse')
  })
})
