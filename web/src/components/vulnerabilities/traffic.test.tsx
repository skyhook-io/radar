// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { SeeTrafficLink, liveTrafficSearch } from './traffic'

const traffic = vi.hoisted(() => ({ available: true }))
vi.mock('../../api/traffic', () => ({ useTrafficAvailable: (enabled = true) => enabled && traffic.available }))

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let container: HTMLDivElement
let root: Root
function Where() {
  const location = useLocation()
  return <output data-testid="location">{location.pathname + location.search}</output>
}
const at = () => container.querySelector('[data-testid="location"]')!.textContent

function render(kind: string, container_?: string) {
  act(() => root.render(
    <MemoryRouter initialEntries={['/checks/vulnerabilities?by=workload&namespaces=shop']}>
      <Routes><Route path="*" element={<><Where /><SeeTrafficLink workload={{ kind, group: 'apps', namespace: 'shop', name: 'web', container: container_ }} /></>} /></Routes>
    </MemoryRouter>,
  ))
}

beforeEach(() => {
  traffic.available = true
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})
afterEach(() => {
  act(() => root.unmount())
  container.remove()
})

describe('See traffic', () => {
  it('opens Live Traffic focused on the workload, keeping the namespace scope', () => {
    render('Deployment')
    const link = container.querySelector('button')!
    expect(link.textContent).toBe('See traffic')
    act(() => link.click())
    expect(at()).toBe('/traffic?namespaces=shop&focus=shop%2Fweb')
  })

  it('is not offered without an available traffic source', () => {
    traffic.available = false
    render('Deployment')
    expect(container.querySelector('button')).toBeNull()
  })

  it('is not offered for a kind the map does not draw as one node, or for a container', () => {
    render('Job')
    expect(container.querySelector('button')).toBeNull()
    render('Deployment', 'app')
    expect(container.querySelector('button')).toBeNull()
  })

  it('builds the focus without a scope when the page has none', () => {
    expect(liveTrafficSearch({ kind: 'Deployment', group: 'apps', namespace: 'a', name: 'b' }, null)).toBe('focus=a%2Fb')
  })
})
