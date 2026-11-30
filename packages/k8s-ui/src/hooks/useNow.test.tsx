// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'
import { useNow } from './useNow'

function Clock({ active }: { active: boolean }) {
  return <span>{useNow(active, 5000)}</span>
}

afterEach(() => vi.useRealTimers())

it('shares one timer across every active card and stops it when none is left', async () => {
  vi.useFakeTimers()
  const setIntervalSpy = vi.spyOn(globalThis, 'setInterval')
  const element = document.createElement('div')
  const root = createRoot(element)
  await act(async () => root.render(<>{Array.from({ length: 50 }, (_, i) => <Clock key={i} active />)}<Clock active={false} /></>))
  expect(setIntervalSpy.mock.calls.filter(([, ms]) => ms === 5000)).toHaveLength(1)
  const first = element.querySelector('span')!.textContent
  await act(async () => { vi.advanceTimersByTime(5000) })
  expect(Number(element.querySelector('span')!.textContent)).toBeGreaterThan(Number(first))
  const clearIntervalSpy = vi.spyOn(globalThis, 'clearInterval')
  await act(async () => root.unmount())
  expect(clearIntervalSpy).toHaveBeenCalledTimes(1)
})

it('starts a card mounted after the clock stopped at the current time', async () => {
  vi.useFakeTimers()
  const element = document.createElement('div')
  let root = createRoot(element)
  await act(async () => root.render(<Clock active />))
  await act(async () => root.unmount())
  vi.advanceTimersByTime(60_000)
  const seen: number[] = []
  function Recorder() {
    seen.push(useNow(true, 5000))
    return null
  }
  root = createRoot(element)
  await act(async () => root.render(<Recorder />))
  expect(seen[0]).toBe(Date.now())
  await act(async () => root.unmount())
})
