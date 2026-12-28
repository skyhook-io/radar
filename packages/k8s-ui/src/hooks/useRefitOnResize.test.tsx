// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { useRefitOnResize } from './useRefitOnResize'

type Callback = (entries: Array<{ contentRect: { width: number; height: number } }>) => void

let callback: Callback | null = null
const disconnect = vi.fn()

beforeEach(() => {
  callback = null
  vi.stubGlobal('ResizeObserver', class {
    constructor(cb: Callback) { callback = cb }
    observe() {}
    disconnect() { disconnect() }
  })
})

afterEach(() => {
  vi.unstubAllGlobals()
  disconnect.mockReset()
})

function resize(width: number, height: number) {
  act(() => callback?.([{ contentRect: { width, height } }]))
}

function mount() {
  const fit = vi.fn()
  const hook = { result: { current: null as unknown as ReturnType<typeof useRefitOnResize> } }
  function Probe() {
    hook.result.current = useRefitOnResize(fit)
    return null
  }
  act(() => createRoot(document.createElement('div')).render(<Probe />))
  act(() => hook.result.current.ref(document.createElement('div')))
  return { fit, hook }
}

describe('useRefitOnResize', () => {
  it('refits when the container changes size', () => {
    const { fit } = mount()
    resize(1400, 900)
    resize(1050, 900)
    expect(fit).toHaveBeenCalledTimes(2)
  })

  it('ignores a repeated size and a hidden (zero) container', () => {
    const { fit } = mount()
    resize(1400, 900)
    resize(1400, 900)
    resize(0, 0)
    expect(fit).toHaveBeenCalledTimes(1)
  })

  it('stops after the user pans or zooms, and resumes once released', () => {
    const { fit, hook } = mount()
    resize(1400, 900)
    act(() => hook.result.current.onUserMove(new MouseEvent('mousedown')))
    resize(1050, 900)
    expect(fit).toHaveBeenCalledTimes(1)
    act(() => hook.result.current.release())
    resize(900, 900)
    expect(fit).toHaveBeenCalledTimes(2)
  })

  it('does not count a programmatic move (no event) as the user', () => {
    const { fit, hook } = mount()
    act(() => hook.result.current.onUserMove(null))
    resize(1050, 900)
    expect(fit).toHaveBeenCalledTimes(1)
  })

  it('disconnects when the container goes away', () => {
    const { hook } = mount()
    act(() => hook.result.current.ref(null))
    expect(disconnect).toHaveBeenCalled()
  })
})
