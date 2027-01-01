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

it('places a menu by its full size while it is still scaled down', () => {
  Object.defineProperty(document.documentElement, 'clientWidth', { configurable: true, value: 1024 })
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  const el = render(1)
  // 400px wide at 97%, growing from its left edge at 620: its right edge ends at 1020, 4px past the margin.
  Object.defineProperty(el, 'offsetWidth', { configurable: true, value: 400 })
  el.style.transformOrigin = '0px 0px'
  el.getBoundingClientRect = () => ({ left: 620, right: 1008, top: 0, bottom: 0, width: 388, height: 0, x: 620, y: 0, toJSON: () => ({}) })
  render(2)
  expect(el.style.translate).toContain('-4px')
})
