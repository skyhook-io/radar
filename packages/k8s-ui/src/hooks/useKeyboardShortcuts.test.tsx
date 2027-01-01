// @vitest-environment jsdom
import { act, type ReactNode } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { KeyboardShortcutProvider, useRegisterShortcut } from './useKeyboardShortcuts'

Reflect.set(globalThis, 'IS_REACT_ACT_ENVIRONMENT', true)
let root: Root
let host: HTMLDivElement
afterEach(() => { act(() => root.unmount()); host.remove() })

function Page({ onKey }: { onKey: () => void }) {
  useRegisterShortcut({ id: 'test', keys: 'n', description: 'Test', category: 'General', scope: 'global', handler: onKey })
  return <>
    <table><tbody><tr><td><input id="row" type="checkbox" /></td></tr></tbody></table>
    <div role="dialog"><input id="option" type="checkbox" /></div>
  </>
}

it('keeps keys on for a table row checkbox, and off for one in a dialog', () => {
  const onKey = vi.fn()
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  act(() => root.render(<KeyboardShortcutProvider><Page onKey={onKey} /></KeyboardShortcutProvider>))
  const press = (id: string) => act(() => { host.querySelector(id)!.dispatchEvent(new KeyboardEvent('keydown', { key: 'n', bubbles: true })) })
  press('#option')
  expect(onKey).not.toHaveBeenCalled()
  press('#row')
  expect(onKey).toHaveBeenCalledOnce()
})

function Table({ onRow, onDrawer, onGlobal }: { onRow: () => void; onDrawer: () => void; onGlobal: () => void }) {
  useRegisterShortcut({ id: 'drawer', keys: 'y', description: 'YAML', category: 'Drawer', scope: 'drawer', handler: onDrawer })
  useRegisterShortcut({ id: 'row', keys: 'x', description: 'Select', category: 'Table', scope: 'resources', handler: onRow })
  useRegisterShortcut({ id: 'global', keys: '?', description: 'Help', category: 'General', scope: 'global', handler: onGlobal })
  return null
}

it('turns the page and drawer keys off behind an open modal dialog, and back on once it closes', () => {
  const onRow = vi.fn()
  const onDrawer = vi.fn()
  const onGlobal = vi.fn()
  host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  const press = (key: string) => act(() => { document.body.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true })) })
  const show = (dialog: ReactNode) => act(() => root.render(
    <KeyboardShortcutProvider><Table onRow={onRow} onDrawer={onDrawer} onGlobal={onGlobal} />{dialog}</KeyboardShortcutProvider>,
  ))

  show(<div role="dialog" aria-modal="true" />)
  press('x')
  press('y')
  expect(onRow).not.toHaveBeenCalled()
  expect(onDrawer).not.toHaveBeenCalled()
  press('?')
  expect(onGlobal).toHaveBeenCalledOnce()

  // Closed, but still animating out.
  show(<div inert><div role="dialog" aria-modal="true" /></div>)
  press('x')
  press('y')
  expect(onRow).toHaveBeenCalledOnce()
  expect(onDrawer).toHaveBeenCalledOnce()

  // A popover or corner card doesn't cover the page.
  show(<div role="dialog" />)
  press('x')
  expect(onRow).toHaveBeenCalledTimes(2)
})
