// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { KeyboardShortcutProvider, useRegisterShortcut } from '../../hooks/useKeyboardShortcuts'
import { ShortcutHelpOverlay } from './ShortcutHelpOverlay'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

let root: Root
let host: HTMLElement
afterEach(() => {
  act(() => root.unmount())
  host.remove()
})

function Drawer({ onClose }: { onClose: () => void }) {
  useRegisterShortcut({ id: 'drawer-close', keys: 'Escape', description: 'Close', category: 'Drawer', scope: 'drawer', handler: onClose })
  return null
}

function setup(props: { open?: boolean; isOpen: boolean }) {
  const closeHelp = vi.fn()
  const closeDrawer = vi.fn()
  host = document.body.appendChild(document.createElement('div'))
  root = createRoot(host)
  act(() => root.render(
    <KeyboardShortcutProvider>
      <Drawer onClose={closeDrawer} />
      <ShortcutHelpOverlay {...props} onClose={closeHelp} />
    </KeyboardShortcutProvider>,
  ))
  act(() => { document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true })) })
  return { closeHelp, closeDrawer }
}

it('takes Escape before its entrance has started, not the drawer under it', () => {
  const { closeHelp, closeDrawer } = setup({ open: true, isOpen: false })
  expect(closeHelp).toHaveBeenCalledOnce()
  expect(closeDrawer).not.toHaveBeenCalled()
})

it('leaves Escape to the drawer while it fades out', () => {
  const { closeHelp, closeDrawer } = setup({ open: false, isOpen: false })
  expect(closeHelp).not.toHaveBeenCalled()
  expect(closeDrawer).toHaveBeenCalledOnce()
})
