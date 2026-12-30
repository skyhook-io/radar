// @vitest-environment jsdom
import { act, useState } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { Download } from 'lucide-react'
import { RowActionMenu } from './RowActionMenu'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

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

function Menu({ onAction }: { onAction: () => void }) {
  const [shown, setShown] = useState(false)
  return (
    <RowActionMenu
      items={[
        { key: 'download', label: 'Download', icon: Download, onClick: onAction },
        { key: 'show', label: 'Show Published', checked: shown, onClick: () => setShown(!shown), divider: true },
      ]}
    />
  )
}

const trigger = () => container.querySelector<HTMLButtonElement>('button[aria-haspopup="menu"]')!
const item = (label: string) => Array.from(container.querySelectorAll<HTMLButtonElement>('[role^="menuitem"]')).find((b) => b.textContent === label)

describe('RowActionMenu', () => {
  it('keeps the menu open when a checkbox item is clicked, and closes it for an action', () => {
    const onAction = vi.fn()
    act(() => root.render(<Menu onAction={onAction} />))
    act(() => trigger().click())
    expect(trigger().getAttribute('aria-expanded')).toBe('true')

    const show = item('Show Published')!
    expect(show.getAttribute('role')).toBe('menuitemcheckbox')
    expect(show.getAttribute('aria-checked')).toBe('false')
    act(() => show.click())
    expect(trigger().getAttribute('aria-expanded')).toBe('true')
    expect(item('Show Published')!.getAttribute('aria-checked')).toBe('true')

    act(() => item('Download')!.click())
    expect(onAction).toHaveBeenCalledOnce()
    expect(trigger().getAttribute('aria-expanded')).toBe('false')
  })

  it('shows a hint after the label and describes the item with its tooltip', () => {
    act(() => root.render(<RowActionMenu items={[{ key: 'owner', label: 'Show Owner', hint: 'none found', tooltip: 'Nothing to show.', checked: false, onClick: vi.fn() }]} />))
    act(() => trigger().click())
    const owner = item('Show Ownernone found')!
    expect(document.getElementById(owner.getAttribute('aria-describedby')!)?.textContent).toBe('Nothing to show.')
  })

  it('in portal mode renders outside the row, takes focus, and closes on scroll or Escape', () => {
    const onAction = vi.fn()
    const menu = () => document.body.querySelector<HTMLElement>('[role="menu"]')
    const expanded = () => trigger().getAttribute('aria-expanded')
    act(() => root.render(<RowActionMenu portal items={[{ key: 'a', label: 'Act', onClick: onAction }]} />))

    act(() => trigger().click())
    expect(container.contains(menu())).toBe(false)
    expect(document.activeElement).toBe(menu()!.querySelector('[role=menuitem]'))
    act(() => { menu()!.querySelector('button')!.dispatchEvent(new MouseEvent('mousedown', { bubbles: true })) })
    expect(expanded()).toBe('true')

    act(() => { window.dispatchEvent(new Event('scroll')) })
    expect(expanded()).toBe('false')
    expect(document.activeElement).toBe(trigger())

    act(() => trigger().click())
    act(() => { menu()!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })) })
    expect(expanded()).toBe('false')
    expect(document.activeElement).toBe(trigger())
  })

  it('in portal mode returns focus to the trigger before running a chosen item', () => {
    let focusedOnClick: Element | null = null
    act(() => root.render(<RowActionMenu portal items={[{ key: 'a', label: 'Act', onClick: () => { focusedOnClick = document.activeElement } }]} />))
    act(() => trigger().click())
    const act1 = document.body.querySelector<HTMLElement>('[role="menu"] button')!
    act1.focus()
    act(() => act1.click())
    expect(focusedOnClick).toBe(trigger())
    expect(document.activeElement).toBe(trigger())
  })

  it('in portal mode returns to the trigger when Tab leaves either end of the menu', () => {
    const menu = () => document.body.querySelector<HTMLElement>('[role="menu"]')!
    const tab = (shiftKey = false) => act(() => {
      document.activeElement!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Tab', shiftKey, bubbles: true }))
    })
    act(() => root.render(<RowActionMenu portal items={[
      { key: 'a', label: 'First', onClick: vi.fn() },
      { key: 'b', label: 'Last', onClick: vi.fn() },
    ]} />))

    act(() => trigger().click())
    menu().querySelectorAll('button')[0].focus()
    tab()
    expect(trigger().getAttribute('aria-expanded')).toBe('true')
    menu().querySelectorAll('button')[1].focus()
    tab()
    expect(trigger().getAttribute('aria-expanded')).toBe('false')
    expect(document.activeElement).toBe(trigger())

    act(() => trigger().click())
    tab(true)
    expect(trigger().getAttribute('aria-expanded')).toBe('false')
    expect(document.activeElement).toBe(trigger())
  })
})

describe('toolbar menu with descriptions', () => {
  it('draws the trigger like an action, opens from its start edge, and shows a disabled reason in place of the description', () => {
    const run = vi.fn()
    act(() => root.render(
      <RowActionMenu
        variant="toolbar"
        align="start"
        ariaLabel="More actions"
        items={[
          { key: 'restart', label: 'Restart instances…', description: 'Restart every instance, one at a time', onClick: run },
          { key: 'unfence', label: 'Lift fencing…', description: 'Start PostgreSQL again', disabled: true, disabledReason: 'No instance is fenced', onClick: run },
        ]}
      />,
    ))
    const trigger = container.querySelector<HTMLButtonElement>('[aria-label="More actions"]')!
    expect(trigger.className).toContain('btn-brand-muted')
    act(() => trigger.click())
    const menu = container.querySelector('[role=menu]')!
    expect(menu.className).toContain('left-0')
    expect(menu.className).toContain('w-72')
    const [restart, unfence] = [...menu.querySelectorAll<HTMLButtonElement>('[role=menuitem]')]
    expect(restart.textContent).toBe('Restart instances…Restart every instance, one at a time')
    expect(unfence.textContent).toBe('Lift fencing…No instance is fenced')
    expect(unfence.textContent).not.toContain('Start PostgreSQL again')
    act(() => unfence.click())
    expect(run).not.toHaveBeenCalled()
    act(() => restart.click())
    expect(run).toHaveBeenCalledOnce()
  })
})

describe('keyboard', () => {
  it('focuses the first action on open, moves with the arrows, and gives focus back to the trigger on Escape', () => {
    act(() => root.render(
      <RowActionMenu
        ariaLabel="More actions"
        items={[
          { key: 'a', label: 'First', onClick: () => {} },
          { key: 'b', label: 'Second', onClick: () => {} },
          { key: 'c', label: 'Third', disabled: true, disabledReason: 'Not now', onClick: () => {} },
        ]}
      />,
    ))
    const trigger = container.querySelector<HTMLButtonElement>('[aria-label="More actions"]')!
    act(() => trigger.click())
    const items = [...container.querySelectorAll<HTMLButtonElement>('[role=menuitem]')]
    expect(document.activeElement).toBe(items[0])
    const key = (k: string) => act(() => { document.dispatchEvent(new KeyboardEvent('keydown', { key: k, bubbles: true })) })
    key('ArrowDown')
    expect(document.activeElement).toBe(items[1])
    key('ArrowDown')
    expect(document.activeElement).toBe(items[2])
    key('ArrowDown')
    expect(document.activeElement).toBe(items[0])
    key('ArrowUp')
    expect(document.activeElement).toBe(items[2])
    key('Escape')
    expect(trigger.getAttribute('aria-expanded')).toBe('false')
    expect(document.activeElement).toBe(trigger)
  })

  it('gives focus back to the trigger when an action is chosen', () => {
    let focusedDuringClick: Element | null = null
    act(() => root.render(<RowActionMenu ariaLabel="More actions" items={[{ key: 'a', label: 'First', onClick: () => { focusedDuringClick = document.activeElement } }]} />))
    const trigger = container.querySelector<HTMLButtonElement>('[aria-label="More actions"]')!
    act(() => trigger.click())
    act(() => container.querySelector<HTMLButtonElement>('[role=menuitem]')!.click())
    expect(focusedDuringClick).toBe(trigger)
    expect(document.activeElement).toBe(trigger)
  })

  it('leaves the arrow keys alone once focus has moved out of an open menu', () => {
    act(() => root.render(<RowActionMenu ariaLabel="More actions" items={[{ key: 'a', label: 'First', onClick: () => {} }]} />))
    const outside = document.createElement('input'); document.body.append(outside)
    act(() => container.querySelector<HTMLButtonElement>('[aria-label="More actions"]')!.click())
    outside.focus()
    const ev = new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true, cancelable: true })
    act(() => { outside.dispatchEvent(ev) })
    expect(ev.defaultPrevented).toBe(false)
    expect(document.activeElement).toBe(outside)
    outside.remove()
  })
})

describe('portal menu keyboard and pointer', () => {
  const portalItems = () => [...document.body.querySelectorAll<HTMLButtonElement>('[role=menu] [role=menuitem]')]

  it('runs a clicked item instead of closing on its mousedown, and gives focus back to the trigger', () => {
    const run = vi.fn()
    act(() => root.render(<RowActionMenu portal items={[{ key: 'a', label: 'Act', onClick: run }]} />))
    act(() => trigger().click())
    const [a] = portalItems()
    act(() => { a.dispatchEvent(new MouseEvent('mousedown', { bubbles: true })) })
    // jsdom still delivers a click to an inert menu, so check it stayed open.
    expect(trigger().getAttribute('aria-expanded')).toBe('true')
    act(() => a.click())
    expect(run).toHaveBeenCalledOnce()
    expect(trigger().getAttribute('aria-expanded')).toBe('false')
    expect(document.activeElement).toBe(trigger())
  })

  it('skips a disabled or pending item for initial focus and moves with the arrows', () => {
    act(() => root.render(<RowActionMenu portal items={[
      { key: 'p', label: 'Pending', pending: true, onClick: vi.fn() },
      { key: 'd', label: 'Disabled', disabled: true, onClick: vi.fn() },
      { key: 'a', label: 'First', onClick: vi.fn() },
      { key: 'b', label: 'Second', onClick: vi.fn() },
    ]} />))
    act(() => trigger().click())
    const items = portalItems()
    expect(document.activeElement).toBe(items[2])
    const key = (k: string) => act(() => { document.activeElement!.dispatchEvent(new KeyboardEvent('keydown', { key: k, bubbles: true })) })
    key('ArrowDown')
    expect(document.activeElement).toBe(items[3])
    key('Home')
    expect(document.activeElement).toBe(items[2])
    key('Escape')
    expect(trigger().getAttribute('aria-expanded')).toBe('false')
    expect(document.activeElement).toBe(trigger())
  })
})

describe('placement in a short window', () => {
  const MENU_HEIGHT = 216
  const TRIGGER_HEIGHT = 24
  const menu = () => document.body.querySelector<HTMLElement>('[role="menu"]')!
  let triggerTop = 0

  beforeEach(() => {
    vi.stubGlobal('innerHeight', 380)
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(() => new DOMRect(300, triggerTop, 24, TRIGGER_HEIGHT))
    // Two border pixels sit outside scrollHeight, as in a browser.
    vi.spyOn(HTMLElement.prototype, 'scrollHeight', 'get').mockReturnValue(MENU_HEIGHT - 2)
    vi.spyOn(HTMLElement.prototype, 'offsetHeight', 'get').mockReturnValue(MENU_HEIGHT)
    vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(MENU_HEIGHT - 2)
  })

  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  const openAt = (top: number, props: { portal?: boolean; variant?: 'row' | 'toolbar' } = { portal: true }) => {
    triggerTop = top
    act(() => root.render(<RowActionMenu {...props} items={[
      { key: 'a', label: 'First', onClick: vi.fn() },
      { key: 'b', label: 'Last', onClick: vi.fn() },
    ]} />))
    act(() => trigger().click())
  }

  it.each([
    ['opens down when the whole menu fits below', 100, 'top', 380 - 124 - 8],
    ['opens up when the whole menu fits only above', 300, 'bottom', 300 - 8],
    ['opens toward the roomier side, below, when it fits on neither', 150, 'top', 380 - 174 - 8],
    ['opens toward the roomier side, above, when it fits on neither', 200, 'bottom', 200 - 8],
  ] as const)('%s', (_name, top, edge, maxHeight) => {
    openAt(top)
    expect(menu().style[edge]).not.toBe('')
    expect(menu().style[edge === 'top' ? 'bottom' : 'top']).toBe('')
    expect(menu().style.maxHeight).toBe(`${maxHeight}px`)
  })

  it.each(['row', 'toolbar'] as const)('never caps a %s menu to more than the room it has', (variant) => {
    vi.stubGlobal('innerHeight', 220)
    openAt(98, { variant })
    expect(menu().style.maxHeight).toContain(`${220 - 98 - TRIGGER_HEIGHT - 8}px`)
  })

  it('places an inline menu again when the window is resized', () => {
    openAt(100, {})
    expect(menu().className).toContain('top-full')
    triggerTop = 200
    act(() => { window.dispatchEvent(new Event('resize')) })
    expect(trigger().getAttribute('aria-expanded')).toBe('true')
    expect(menu().className).toContain('bottom-full')
    expect(menu().style.maxHeight).toBe(`${200 - 8}px`)
  })

  it('starts at the top when reopened before its exit finishes', () => {
    openAt(150)
    const first = menu()
    first.scrollTop = 40
    act(() => { first.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })) })
    act(() => trigger().click())
    expect(menu()).toBe(first)
    expect(first.scrollTop).toBe(0)
  })

  it('leaves a menu that just fits uncapped', () => {
    openAt(380 - TRIGGER_HEIGHT - MENU_HEIGHT - 8)
    expect(menu().style.top).not.toBe('')
    expect(parseFloat(menu().style.maxHeight)).toBeGreaterThanOrEqual(MENU_HEIGHT)
  })

  it('stays open while it scrolls inside and closes when the page scrolls', () => {
    openAt(150)
    act(() => { menu().dispatchEvent(new Event('scroll')) })
    expect(trigger().getAttribute('aria-expanded')).toBe('true')
    act(() => { document.dispatchEvent(new Event('scroll')) })
    expect(trigger().getAttribute('aria-expanded')).toBe('false')
  })
})
