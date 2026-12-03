// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { TrafficNoHttpNote } from './TrafficNoHttpNote'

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

describe('TrafficNoHttpNote', () => {
  it('names the sources that record HTTP and links the comparison', () => {
    act(() => root.render(<TrafficNoHttpNote />))
    expect(container.textContent).toBe('No HTTP detail. Beyla and Istio record request rates.')
    expect(container.querySelector('a')?.getAttribute('href')).toContain('docs/traffic-sources.md')
  })
})
