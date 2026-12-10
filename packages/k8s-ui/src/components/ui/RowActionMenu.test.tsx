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
