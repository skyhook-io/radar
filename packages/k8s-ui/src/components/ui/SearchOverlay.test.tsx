// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { SearchOverlay } from './SearchOverlay'

let root: Root
let host: HTMLDivElement
let pane: HTMLDivElement
beforeEach(() => {
  vi.useFakeTimers()
  vi.stubGlobal('matchMedia', () => ({ matches: false }))
  host = document.createElement('div')
  pane = document.createElement('div')
  document.body.append(host, pane)
  root = createRoot(host)
})
afterEach(() => {
  act(() => root.unmount())
  host.remove()
  pane.remove()
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

const render = (open: boolean, text: string, onClose = () => {}) => act(() => root.render(
  <SearchOverlay open={open} onClose={onClose} ariaLabel="Search topology" container={pane}>{text}</SearchOverlay>,
))
const panel = () => pane.querySelector<HTMLElement>('[role="dialog"]')

it('opens in its pane, eases in, and keeps its results while it fades', () => {
  render(true, 'three results')
  expect(panel()?.className).toContain('opacity-0')
  act(() => { vi.advanceTimersByTime(50) })
  expect(panel()?.className).toContain('opacity-100')

  render(false, 'nothing typed')
  expect(panel()?.textContent).toBe('three results')
  expect(panel()?.closest('[inert]')).not.toBeNull()
  act(() => { vi.advanceTimersByTime(400) })
  expect(panel()).toBeNull()
})

it('closes on a click outside the panel', () => {
  const onClose = vi.fn()
  render(true, 'results', onClose)
  act(() => (panel()!.previousElementSibling as HTMLElement).click())
  expect(onClose).toHaveBeenCalledOnce()
})

it('closes on Escape before anything behind it, and gives focus back', () => {
  const opener = document.createElement('button')
  const behind = vi.fn()
  document.body.append(opener)
  document.addEventListener('keydown', behind)
  const onClose = vi.fn()
  const show = (open: boolean) => act(() => root.render(
    <SearchOverlay open={open} onClose={onClose} ariaLabel="Search topology" container={pane}><input /></SearchOverlay>,
  ))
  opener.focus()
  show(true)
  act(() => panel()!.querySelector('input')!.focus())
  // Focus can also have dropped to the page, as when a clear button removes itself.
  act(() => (document.activeElement as HTMLElement).blur())
  act(() => { document.body.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })) })
  expect(onClose).toHaveBeenCalledOnce()
  expect(behind).not.toHaveBeenCalled()
  show(false)
  expect(document.activeElement).toBe(opener)
  document.removeEventListener('keydown', behind)
  opener.remove()
})
