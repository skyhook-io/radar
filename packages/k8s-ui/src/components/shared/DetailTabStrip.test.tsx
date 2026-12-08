// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { DetailTabStrip } from './DetailShell'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe('DetailTabStrip', () => {
  it('renders tablist with aria-selected, omits hidden tabs, renders badges, and invokes onTabChange', () => {
    const onTabChange = vi.fn()
    const host = document.createElement('div')
    const root = createRoot(host)

    act(() => {
      root.render(
        <DetailTabStrip
          ariaLabel="Resource sections"
          tabs={[
            { id: 'overview', label: 'Overview', icon: <span data-icon="overview" /> },
            { id: 'secret', label: 'Secret', hidden: true },
            {
              id: 'timeline',
              label: 'Timeline',
              badge: <span className="ml-1 badge-sm bg-theme-elevated">4</span>,
            },
          ]}
          activeTab="overview"
          onTabChange={onTabChange}
        />,
      )
    })

    const tablist = host.querySelector('[role="tablist"]')!
    expect(tablist).not.toBeNull()
    expect(tablist.getAttribute('aria-label')).toBe('Resource sections')

    const tabs = [...tablist.querySelectorAll<HTMLButtonElement>('[role="tab"]')]
    expect(tabs.map((t) => t.textContent)).toEqual(['Overview', 'Timeline4'])
    expect(tabs[0].getAttribute('aria-selected')).toBe('true')
    expect(tabs[1].getAttribute('aria-selected')).toBe('false')
    expect(tabs[0].querySelector('[data-icon="overview"]')).not.toBeNull()
    expect(tabs[1].querySelector('.badge-sm')?.textContent).toBe('4')

    act(() => {
      tabs[1].click()
    })
    expect(onTabChange).toHaveBeenCalledTimes(1)
    expect(onTabChange).toHaveBeenCalledWith('timeline')

    act(() => root.unmount())
  })

  it('leaves free space for center between the tablist and trailing controls', () => {
    const host = document.createElement('div')
    const root = createRoot(host)

    act(() => {
      root.render(
        <DetailTabStrip
          tabs={[
            { id: 'topology', label: 'Topology' },
            { id: 'yaml', label: 'YAML' },
          ]}
          activeTab="topology"
          onTabChange={() => {}}
          center={<div data-center className="min-w-0 flex-1 truncate">prod/long-app-name</div>}
          end={<button type="button" data-end>Fullscreen</button>}
          wrapEnd
        />,
      )
    })

    const row = host.firstElementChild!
    const tablist = row.children[0]
    const center = row.children[1]
    const endWrapper = row.children[2]

    expect(tablist.getAttribute('role')).toBe('tablist')
    expect(tablist.classList.contains('flex-auto')).toBe(false)
    expect(tablist.classList.contains('flex-[1_0_max-content]')).toBe(false)
    expect(center.hasAttribute('data-center')).toBe(true)
    expect(endWrapper.querySelector('[data-end]')).not.toBeNull()

    act(() => root.unmount())
  })
})
