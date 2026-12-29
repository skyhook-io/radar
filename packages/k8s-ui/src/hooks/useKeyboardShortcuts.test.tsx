// @vitest-environment jsdom
import { act } from 'react'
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
