// @vitest-environment jsdom
import { act, lazy, Suspense, type ComponentType } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { LazyEntrance } from './LazyEntrance'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

let root: Root
beforeEach(() => {
  vi.useFakeTimers()
  root = createRoot(document.createElement('div'))
})
afterEach(() => {
  act(() => root.unmount())
  vi.useRealTimers()
})

function lazyDrawer(seen: boolean[]) {
  let arrive!: () => void
  const Drawer = lazy(() => new Promise<{ default: ComponentType<{ isOpen: boolean }> }>((resolve) => {
    arrive = () => resolve({ default: ({ isOpen }) => { seen.push(isOpen); return null } })
  }))
  const render = (isOpen: boolean, skip?: boolean) => act(() => root.render(
    <Suspense fallback={null}>
      <LazyEntrance isOpen={isOpen} skip={skip}>{(open) => <Drawer isOpen={open} />}</LazyEntrance>
    </Suspense>,
  ))
  return { render, arrive: () => act(async () => arrive()) }
}

it('starts closed when the chunk arrives after the overlay was opened', async () => {
  const seen: boolean[] = []
  const drawer = lazyDrawer(seen)
  drawer.render(true)
  act(() => { vi.advanceTimersByTime(500) })
  await drawer.arrive()
  expect(seen).not.toHaveLength(0)
  expect(seen.every((isOpen) => !isOpen)).toBe(true)
  act(() => { vi.advanceTimersByTime(50) })
  expect(seen.at(-1)).toBe(true)
  drawer.render(false)
  expect(seen.at(-1)).toBe(false)
})

it('opens at once when it takes over from a full-screen loader', async () => {
  const seen: boolean[] = []
  const drawer = lazyDrawer(seen)
  drawer.render(true, true)
  await drawer.arrive()
  expect(seen.every(Boolean)).toBe(true)
})
