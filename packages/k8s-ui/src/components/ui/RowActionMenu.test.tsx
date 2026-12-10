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
    expect(document.activeElement).toBe(menu())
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
