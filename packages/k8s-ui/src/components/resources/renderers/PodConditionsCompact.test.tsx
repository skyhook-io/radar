// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { PodConditionsCompact } from './PodDetailHelpers'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let container: HTMLDivElement
let root: Root

beforeEach(() => {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})

afterEach(() => {
  act(() => root.unmount())
  container.remove()
})

describe('PodConditionsCompact attention escalation', () => {
  it('re-expands when a collapsed Deferred resize warning escalates to an Infeasible failure', () => {
    const deferred = [
      { type: 'Ready', status: 'True' },
      { type: 'PodResizePending', status: 'True', reason: 'Deferred', message: 'Waiting for headroom' },
    ]
    const infeasible = [
      { type: 'Ready', status: 'True' },
      { type: 'PodResizePending', status: 'True', reason: 'Infeasible', message: 'Exceeds node capacity' },
    ]

    act(() => {
      root.render(<PodConditionsCompact phase="Running" conditions={deferred} />)
    })
    const toggle = () => container.querySelector('button[aria-expanded]') as HTMLButtonElement
    expect(toggle().getAttribute('aria-expanded')).toBe('true')

    // Operator collapses the warning panel.
    act(() => {
      toggle().click()
    })
    expect(toggle().getAttribute('aria-expanded')).toBe('false')

    // Resize escalates from Deferred warning to Infeasible failure -> auto-reopens.
    act(() => {
      root.render(<PodConditionsCompact phase="Running" conditions={infeasible} />)
    })
    expect(toggle().getAttribute('aria-expanded')).toBe('true')
  })
})
