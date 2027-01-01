// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { Tooltip } from './Tooltip'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

let root: Root
let host: HTMLDivElement
let trigger: Element
beforeEach(() => {
  vi.useFakeTimers()
  // jsdom lays nothing out, and a tooltip with no trigger box never gets a position.
  vi.spyOn(Element.prototype, 'getBoundingClientRect').mockReturnValue({ top: 100, left: 100, width: 80, height: 20 } as DOMRect)
  host = document.body.appendChild(document.createElement('div'))
  root = createRoot(host)
  act(() => root.render(<Tooltip content="Why" delay={0}><button type="button">Open</button></Tooltip>))
  trigger = host.querySelector('span')!
  enter()
})
afterEach(() => {
  act(() => root.unmount())
  host.remove()
  vi.useRealTimers()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
})

const wait = (ms: number) => act(() => { vi.advanceTimersByTime(ms) })
const move = (type: 'mouseover' | 'mouseout') => act(() => { trigger.dispatchEvent(new MouseEvent(type, { bubbles: true, relatedTarget: document.body })) })
// Shown on the first step, positioned on the second.
const enter = () => { move('mouseover'); wait(10); wait(60) }
const box = () => [...document.body.querySelectorAll<HTMLElement>('.fixed')].find((el) => el.textContent === 'Why')

it('fades once the pointer has left, and is no longer a tooltip while it does', () => {
  expect(box()?.getAttribute('role')).toBe('tooltip')
  expect(box()?.className).toContain('opacity-100')
  move('mouseout')
  wait(90)
  expect(box()?.className).toContain('opacity-0')
  expect(box()?.className).toContain('pointer-events-none')
  expect(box()?.getAttribute('role')).toBeNull()
  wait(100)
  expect(box()).toBeUndefined()
})

it('goes at once on a press, so nothing the press opens sits under it', () => {
  expect(box()).toBeDefined()
  act(() => { trigger.dispatchEvent(Object.assign(new Event('pointerdown', { bubbles: true }), { pointerType: 'mouse' })) })
  expect(box()).toBeUndefined()
})

it('comes back when the pointer returns during the fade', () => {
  move('mouseout')
  wait(90)
  enter()
  wait(300)
  expect(box()?.getAttribute('role')).toBe('tooltip')
  expect(box()?.className).toContain('opacity-100')
})

it('goes without a fade under reduced motion', () => {
  vi.stubGlobal('matchMedia', () => ({ matches: true }))
  move('mouseout')
  wait(81)
  expect(box()).toBeUndefined()
})
