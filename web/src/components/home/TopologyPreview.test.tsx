// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { DashboardResourceCounts } from '../../api/client'
import { TopologyPreview } from './TopologyPreview'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const workloads = (total: number) => ({ total, ready: total, unready: 0 })
const counts = (over: Partial<DashboardResourceCounts> = {}) => ({
  services: 12,
  deployments: { total: 7, available: 7, unavailable: 0 },
  statefulSets: workloads(2),
  daemonSets: workloads(3),
  ...over,
}) as DashboardResourceCounts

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

function render(resourceCounts: DashboardResourceCounts, onNavigate = vi.fn()) {
  act(() => root.render(<TopologyPreview counts={resourceCounts} onNavigate={onNavigate} />))
  return onNavigate
}

const header = () => container.querySelector('button > div > div')!.textContent

describe('TopologyPreview', () => {
  it('counts the services and workloads the picture connects', () => {
    render(counts())
    expect(header()).toContain('12 services · 12 workloads')
    expect(container.textContent).toContain('How ingresses, services and workloads connect, grouped by namespace.')
  })

  it('shows an empty scope as an honest zero, in the singular where it reads so', () => {
    render(counts({ services: 1, deployments: { total: 0, available: 0, unavailable: 0 }, statefulSets: workloads(0), daemonSets: workloads(1) }))
    expect(header()).toContain('1 service · 1 workload')
    render(counts({ services: 0, deployments: { total: 0, available: 0, unavailable: 0 }, statefulSets: workloads(0), daemonSets: workloads(0) }))
    expect(header()).toContain('0 services · 0 workloads')
  })

  it('leaves out a count the user cannot fully list rather than showing it short', () => {
    render(counts({ restricted: ['statefulsets'] }))
    expect(header()).toContain('12 services')
    expect(header()).not.toContain('workload')
    render(counts({ restricted: ['services', 'deployments'] }))
    expect(header()).toBe('Topology')
  })

  it('draws the same picture whatever the cluster holds', () => {
    render(counts())
    const drawing = container.querySelector('svg')!.innerHTML.replace(/_r_\w+_/g, '')
    render(counts({ services: 900 }))
    expect(container.querySelector('svg')!.innerHTML.replace(/_r_\w+_/g, '')).toBe(drawing)
  })

  it('opens Topology from anywhere on the card', () => {
    const onNavigate = render(counts())
    act(() => container.querySelector('svg')!.dispatchEvent(new MouseEvent('click', { bubbles: true })))
    expect(onNavigate).toHaveBeenCalledTimes(1)
  })
})
