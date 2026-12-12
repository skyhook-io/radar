// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { GitOpsDetailTabBar } from './GitOpsDetailHeader'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function DummyIcon({ className }: { className?: string }) {
  return <svg data-tab-icon className={className} />
}

describe('GitOpsDetailTabBar', () => {
  it('renders through DetailTabStrip with count badges, center and right slots, and compacts when tight', () => {
    const observers = new Set<{ callback: () => void }>()
    vi.stubGlobal('ResizeObserver', class {
      record: { callback: () => void }
      constructor(callback: () => void) {
        this.record = { callback }
        observers.add(this.record)
      }
      observe() {}
      disconnect() {
        observers.delete(this.record)
      }
    })

    let rowWidth = 900
    vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockImplementation(() => rowWidth)
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      const width = this.getAttribute('role') === 'tab' ? 120 : this.querySelector('[data-right]') ? 180 : rowWidth
      return { width, height: 32, top: 0, bottom: 32, left: 0, right: width, x: 0, y: 0, toJSON: () => ({}) }
    })

    const onTabChange = vi.fn()
    const host = document.createElement('div')
    const root = createRoot(host)

    act(() => {
      root.render(
        <GitOpsDetailTabBar
          ariaLabel="Profile view"
          tabs={[
            { id: 'clusters', label: 'Clusters', icon: DummyIcon, count: 7 },
            { id: 'config', label: 'Config', icon: DummyIcon },
            { id: 'yaml', label: 'YAML', icon: DummyIcon },
          ]}
          activeTab="clusters"
          onTabChange={onTabChange}
          center={<div data-center className="min-w-0 flex-1 truncate">prod/my-app</div>}
          right={<button type="button" data-right>Explain</button>}
        />,
      )
    })

    const row = host.firstElementChild!
    expect(row.classList.contains('border-b')).toBe(true)
    expect(row.classList.contains('bg-theme-base')).toBe(true)
    expect(row.classList.contains('px-4')).toBe(true)

    const tablist = row.querySelector('[role="tablist"]')!
    expect(tablist.getAttribute('aria-label')).toBe('Profile view')
    expect(tablist.classList.contains('flex-auto')).toBe(false)

    const tabs = [...tablist.querySelectorAll<HTMLButtonElement>('[role="tab"]')]
    expect(tabs).toHaveLength(3)
    expect(tabs[0].getAttribute('aria-selected')).toBe('true')
    expect(tabs[0].querySelector('.badge-sm.bg-theme-elevated.tabular-nums')?.textContent).toBe('7')
    expect(tabs[0].querySelectorAll('[data-tab-icon]')).toHaveLength(1)
    expect(row.querySelector('[data-center]')?.textContent).toBe('prod/my-app')
    expect(row.querySelector('[data-right]')?.textContent).toBe('Explain')

    act(() => {
      tabs[2].click()
    })
    expect(onTabChange).toHaveBeenCalledWith('yaml')

    // Narrow the container below tabs (360px) + right controls (180px): icons drop in compact mode.
    rowWidth = 420
    act(() => {
      for (const observer of [...observers]) observer.callback()
    })
    expect(host.querySelectorAll('[data-tab-icon]')).toHaveLength(0)

    act(() => root.unmount())
  })
})
