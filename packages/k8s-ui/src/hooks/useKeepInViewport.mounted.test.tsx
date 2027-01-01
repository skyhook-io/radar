// @vitest-environment jsdom
//
// The hook must leave a caller's own width constraints alone unless the menu
// can't fit, and put them back exactly once it fits again.
import { act, useRef } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { useKeepInViewport } from './useKeepInViewport'

let root: Root | undefined
let host: HTMLDivElement | undefined
afterEach(() => {
  act(() => root?.unmount())
  host?.remove()
})

function Menu({ tick }: { tick: number }) {
  const ref = useRef<HTMLDivElement>(null)
  useKeepInViewport(ref, true)
  return <div ref={ref} data-tick={tick} style={{ minWidth: 240 }} />
}

function setMenuWidth(el: HTMLElement, width: number) {
  Object.defineProperty(el, 'offsetWidth', { configurable: true, value: width })
  el.getBoundingClientRect = () => ({ left: 0, right: width, top: 0, bottom: 0, width, height: 0, x: 0, y: 0, toJSON: () => ({}) })
}

function render(tick: number) {
  act(() => root!.render(<Menu tick={tick} />))
  return host!.querySelector('div')!
}

it('keeps the caller min-width when the menu fits, and restores it after a squeeze', () => {
  Object.defineProperty(document.documentElement, 'clientWidth', { configurable: true, value: 1024 })
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  let el = render(1)
  setMenuWidth(el, 260)
  el = render(2)
  expect(el.style.minWidth).toBe('240px')
  expect(el.style.maxWidth).toBe('')

  Object.defineProperty(document.documentElement, 'clientWidth', { configurable: true, value: 200 })
  el = render(3)
  expect(el.style.minWidth).toBe('0px')
  expect(el.style.maxWidth).toBe('184px')

  Object.defineProperty(document.documentElement, 'clientWidth', { configurable: true, value: 1024 })
  el = render(4)
  expect(el.style.minWidth).toBe('240px')
  expect(el.style.maxWidth).toBe('')
})

function measureDurations(reducedMotion: boolean) {
  vi.stubGlobal('matchMedia', () => ({ matches: reducedMotion }))
  Object.defineProperty(document.documentElement, 'clientWidth', { configurable: true, value: 1024 })
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  let el = render(1)
  el.style.transitionDuration = '100ms'
  const seen: string[] = []
  el.getBoundingClientRect = () => {
    seen.push(el.style.transitionDuration)
    return { left: 410, right: 650, top: 0, bottom: 0, width: 240, height: 0, x: 410, y: 0, toJSON: () => ({}) }
  }
  el = render(2)
  vi.unstubAllGlobals()
  expect(el.style.transitionDuration).toBe('100ms')
  expect(el.style.translate).toBe('')
  return seen
}

it('lets an entrance start, then measures with no transition time', () => {
  const [first, ...rest] = measureDurations(false)
  expect(first).toBe('100ms')
  expect(rest.length).toBeGreaterThan(0)
  expect(rest.every((d) => d === '0s')).toBe(true)
})

it('never measures mid-transition under reduced motion', () => {
  const seen = measureDurations(true)
  expect(seen.length).toBeGreaterThan(0)
  expect(seen.every((d) => d === '0s')).toBe(true)
})

it.each([
  ['at 100%', 1],
  ['in a zoomed desktop window', 1.25],
])('places a menu by its full size while it is still scaled down, %s', (_, zoom) => {
  const clientWidth = 1024
  Object.defineProperty(document.documentElement, 'clientWidth', { configurable: true, value: clientWidth })
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  const el = render(1)
  // Growing from its left edge at 97%. At full size its right edge is 4px past the margin.
  const width = 300 * zoom
  const left = clientWidth - 8 + 4 - width
  Object.defineProperty(el, 'offsetWidth', { configurable: true, value: 300 })
  Object.defineProperty(el, 'currentCSSZoom', { configurable: true, value: zoom })
  el.getBoundingClientRect = () => ({ left, right: left + width * 0.97, top: 0, bottom: 0, width: width * 0.97, height: 0, x: left, y: 0, toJSON: () => ({}) })
  const computed = window.getComputedStyle.bind(window)
  const spy = vi.spyOn(window, 'getComputedStyle').mockImplementation((target) => target === el
    ? { scale: '0.97', transformOrigin: '0px 0px', overflowX: 'visible' } as CSSStyleDeclaration
    : computed(target))
  render(2)
  spy.mockRestore()
  expect(parseFloat(el.style.translate) * zoom).toBeCloseTo(-4, 5)
})

it('narrows a menu to what fits on screen in a zoomed desktop window', () => {
  Object.defineProperty(document.documentElement, 'clientWidth', { configurable: true, value: 1024 })
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  const el = render(1)
  setMenuWidth(el, 600) // 1200 on screen
  Object.defineProperty(el, 'currentCSSZoom', { configurable: true, value: 2 })
  render(2)
  expect(el.style.maxWidth).toBe('504px') // 1008 on screen
})
