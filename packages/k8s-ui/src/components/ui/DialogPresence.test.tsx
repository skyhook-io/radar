// @vitest-environment jsdom
import { act, useState } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { DialogHostOpenContext, DialogPortal } from './DialogPortal'
import { DialogPresence } from './DialogPresence'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

function Rename({ name }: { name: string }) {
  const [draft, setDraft] = useState(name)
  return (
    <DialogPortal open onClose={() => {}} ariaLabel="Rename">
      <button onClick={() => setDraft('edited')}>{draft}</button>
    </DialogPortal>
  )
}

let root: Root
const show = (name: string | null) => act(async () => root.render(<DialogPresence>{name && <Rename name={name} />}</DialogPresence>))
const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]')

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'requestAnimationFrame', 'cancelAnimationFrame'] })
  const host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
})
afterEach(async () => {
  await act(async () => root.unmount())
  document.body.replaceChildren()
  vi.useRealTimers()
})

it('keeps a dialog its parent stopped rendering until it has faded out', async () => {
  await show('web-1')
  expect(dialog()?.closest('[inert]')).toBeNull()
  await show(null)
  expect(dialog()?.textContent).toBe('web-1')
  expect(dialog()?.closest('[inert]')).not.toBeNull()
  await act(async () => vi.advanceTimersByTime(1000))
  expect(dialog()).toBeNull()
})

it('starts a new dialog when it opens again during the fade', async () => {
  await show('web-1')
  await act(async () => dialog()!.querySelector('button')!.click())
  expect(dialog()?.textContent).toBe('edited')
  await show(null)
  await show('web-1')
  expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1)
  expect(dialog()?.textContent).toBe('web-1')
  expect(dialog()?.closest('[inert]')).toBeNull()
})

it('closes with the surface it was opened from', async () => {
  const inHost = (open: boolean) => act(async () => root.render(
    <DialogHostOpenContext.Provider value={open}><DialogPresence><Rename name="web-1" /></DialogPresence></DialogHostOpenContext.Provider>,
  ))
  await inHost(true)
  expect(dialog()?.closest('[inert]')).toBeNull()
  await inHost(false)
  expect(dialog()?.closest('[inert]')).not.toBeNull()
  await act(async () => vi.advanceTimersByTime(1000))
  expect(dialog()).toBeNull()
})
