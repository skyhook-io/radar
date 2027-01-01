// @vitest-environment jsdom
import { act, createRef, useEffect, type ReactNode, type Ref } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { renderToString } from 'react-dom/server'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { PopoverSurface } from './PopoverSurface'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

let root: Root
let host: HTMLElement
beforeEach(() => {
  vi.useFakeTimers()
  host = document.body.appendChild(document.createElement('div'))
  root = createRoot(host)
})
afterEach(() => {
  act(() => root.unmount())
  host.remove()
  vi.useRealTimers()
  vi.unstubAllGlobals()
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
})

const wait = (ms: number) => act(() => { vi.advanceTimersByTime(ms) })
const box = () => document.querySelector<HTMLElement>('[data-testid="menu"]')
const show = (open: boolean, children: ReactNode = 'Items', extra: { top?: number; portal?: boolean; ref?: Ref<HTMLDivElement> } = {}) =>
  act(() => root.render(
    <PopoverSurface ref={extra.ref} open={open} origin="top-left" portal={extra.portal} data-testid="menu" style={{ top: extra.top }}>{children}</PopoverSurface>,
  ))

it('eases in, then fades before it leaves the page', () => {
  show(false)
  expect(box()).toBeNull()
  show(true)
  expect(box()?.className).toContain('opacity-0')
  wait(50)
  expect(box()?.className).toContain('opacity-100')
  show(false)
  expect(box()?.className).toContain('opacity-0')
  expect(box()?.hasAttribute('inert')).toBe(true)
  wait(200)
  expect(box()).toBeNull()
})

it('keeps what it showed and where while it leaves', () => {
  show(true, 'Items', { top: 40 })
  wait(50)
  show(false, null, { top: undefined })
  expect(box()?.textContent).toBe('Items')
  expect(box()?.style.top).toBe('40px')
})

it('is there for an effect that runs on open', () => {
  const ref = createRef<HTMLDivElement>()
  const seen: boolean[] = []
  function Host({ open }: { open: boolean }) {
    useEffect(() => { if (open) seen.push(ref.current !== null) }, [open])
    return <PopoverSurface ref={ref} open={open} origin="top-left">Items</PopoverSurface>
  }
  act(() => root.render(<Host open={false} />))
  act(() => root.render(<Host open />))
  expect(seen).toEqual([true])
})

it('focuses its autoFocus field again when reopened during the exit', () => {
  const field = <input autoFocus aria-label="Filter" />
  show(true, field)
  wait(50)
  show(false, field)
  act(() => (document.activeElement as HTMLElement).blur())
  show(true, field)
  expect(document.activeElement?.getAttribute('aria-label')).toBe('Filter')
  wait(300)
  expect(box()?.className).toContain('opacity-100')
})

it('lets go of focus as it closes, before the caller looks where focus is', () => {
  const seen: (Element | null)[] = []
  function Host({ open }: { open: boolean }) {
    useEffect(() => { if (!open) seen.push(document.activeElement) }, [open])
    return <PopoverSurface open={open} origin="top-left"><button type="button" autoFocus>Pick</button></PopoverSurface>
  }
  act(() => root.render(<Host open />))
  expect(document.activeElement?.textContent).toBe('Pick')
  act(() => root.render(<Host open={false} />))
  expect(seen).toEqual([document.body])
})

it('calls a callback ref once per opening, not on every render', () => {
  const calls: boolean[] = []
  const onRef = (el: HTMLDivElement | null) => { calls.push(!!el) }
  const at = (open: boolean, text: string) => act(() => root.render(<PopoverSurface ref={onRef} open={open} origin="top-left">{text}</PopoverSurface>))
  at(false, 'a')
  at(true, 'a')
  at(true, 'b')
  at(true, 'c')
  expect(calls).toEqual([true])
})

it('runs the cleanup a callback ref returns, once per opening', () => {
  let live = 0
  const onRef = () => { live++; return () => { live-- } }
  const at = (open: boolean) => { act(() => root.render(<PopoverSurface ref={onRef} open={open} origin="top-left">x</PopoverSurface>)); act(() => { vi.advanceTimersByTime(400) }) }
  for (const open of [true, false, true, false, true]) at(open)
  expect(live).toBe(1)
  at(false)
  expect(live).toBe(0)
})

it('leaves at once under reduced motion', () => {
  show(true)
  wait(50)
  vi.stubGlobal('matchMedia', () => ({ matches: true }))
  show(false)
  expect(box()).toBeNull()
})

it('renders nothing on the server while closed, portal or not', () => {
  expect(renderToString(<PopoverSurface open={false} origin="top" portal>Items</PopoverSurface>)).toBe('')
})
