// @vitest-environment jsdom
import { act, Suspense } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { lazyNamed } from './lazyNamed'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

let host: HTMLDivElement
let root: Root
beforeEach(() => {
  host = document.createElement('div')
  root = createRoot(host)
})
afterEach(() => act(() => root.unmount()))

const mod = { Panel: () => <p>panel</p> }
const show = (Panel: React.ComponentType) => act(() => root.render(<Suspense fallback="waiting"><Panel /></Suspense>))

it('waits behind the fallback when nothing was preloaded', async () => {
  const Panel = lazyNamed(() => Promise.resolve(mod), 'Panel')
  show(Panel)
  expect(host.textContent).toBe('waiting')
  await act(async () => {})
  expect(host.textContent).toBe('panel')
})

it('renders a preloaded component without showing the fallback', async () => {
  const loader = vi.fn(() => Promise.resolve(mod))
  const Panel = lazyNamed(loader, 'Panel')
  Panel.preload()
  Panel.preload()
  await act(async () => {})
  show(Panel)
  expect(host.textContent).toBe('panel')
  expect(loader).toHaveBeenCalledTimes(1)
})

it('loads again on open after a failed preload', async () => {
  const loader = vi.fn(() => Promise.resolve(mod)).mockRejectedValueOnce(new Error('offline'))
  const Panel = lazyNamed(loader, 'Panel')
  Panel.preload()
  await act(async () => {})
  show(Panel)
  await act(async () => {})
  expect(host.textContent).toBe('panel')
})
