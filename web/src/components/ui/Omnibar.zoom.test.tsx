// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { Omnibar } from './Omnibar'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
let root: Root
let host: HTMLDivElement

beforeEach(() => {
  vi.useFakeTimers()
  Element.prototype.scrollIntoView = vi.fn()
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
})

afterEach(() => {
  act(() => root.unmount())
  document.body.innerHTML = ''
  delete (HTMLElement.prototype as { currentCSSZoom?: number }).currentCSSZoom
  vi.restoreAllMocks()
  vi.useRealTimers()
})

// A 1440px window with the search box at 800..1200 on screen, 90px down.
// Reset Zoom after a start at 150% or 80% leaves a CSS zoom of 0.667 or 1.25.
it.each([
  { zoom: 1, onScreen: { left: 680, top: 98, width: 640 } },
  { zoom: 1 / 1.5, onScreen: { left: 787, top: 95, width: 427 } },
  { zoom: 1.25, onScreen: { left: 600, top: 100, width: 800 } },
  { zoom: 2, onScreen: { left: 128, top: 106, width: 1280 } },
])('opens the search list under its box at a CSS zoom of $zoom', ({ zoom, onScreen }) => {
  Object.defineProperty(HTMLElement.prototype, 'currentCSSZoom', { configurable: true, get: () => zoom })
  vi.spyOn(document.documentElement, 'clientWidth', 'get').mockReturnValue(1440)
  vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({ left: 800, right: 1200, width: 400, top: 50, bottom: 90, height: 40 } as DOMRect)
  act(() => {
    root.render(<Omnibar onOpenResource={vi.fn()} commandItems={[]} searchData={{ hits: [{ score: 1, kind: 'Pod', group: '', namespace: 'shop', name: 'checkout' }] }} />)
  })
  const input = host.querySelector('input')!
  act(() => input.focus())
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, 'checkout')
    input.dispatchEvent(new Event('input', { bubbles: true }))
  })
  act(() => { vi.advanceTimersByTime(200) })

  const { left, top, width } = document.body.querySelector<HTMLElement>('body > .dialog')!.style
  expect({ left: Math.round(parseFloat(left) * zoom), top: Math.round(parseFloat(top) * zoom), width: Math.round(parseFloat(width) * zoom) }).toEqual(onScreen)
})
