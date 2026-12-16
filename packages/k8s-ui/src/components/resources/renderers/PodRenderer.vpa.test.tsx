// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { PodRenderer } from './PodRenderer'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const pod = {
  metadata: { name: 'web-1', namespace: 'shop' },
  spec: { containers: [
    { name: 'app', image: 'shop/app:1', resources: { requests: { cpu: '500m', memory: '1Gi' } } },
    { name: 'proxy', image: 'envoy' },
  ] },
  status: { phase: 'Running', containerStatuses: [
    { name: 'app', state: { running: {} }, ready: true, restartCount: 0 },
    { name: 'proxy', state: { running: {} }, ready: true, restartCount: 0 },
  ] },
}
const vpa = { kind: 'VerticalPodAutoscaler', group: 'autoscaling.k8s.io', namespace: 'shop', name: 'web' }

let container: HTMLDivElement
let root: Root
beforeEach(() => { container = document.createElement('div'); document.body.appendChild(container); root = createRoot(container) })
afterEach(() => { act(() => root.unmount()); container.remove() })

const vpaChips = () => [...container.querySelectorAll('button')].filter(b => b.textContent?.startsWith('VPA'))

describe('PodRenderer VPA recommendation', () => {
  it('shows the target beside the container it was recommended for, linking to the VPA', () => {
    const onNavigate = vi.fn()
    act(() => root.render(<PodRenderer data={pod} onCopy={() => {}} copied={null} onNavigate={onNavigate}
      vpaRecommendation={{ vpa, targets: { app: { cpu: '120m', memory: '314572800' } } }} />))
    const chips = vpaChips()
    expect(chips).toHaveLength(1)
    expect(chips[0].textContent).toBe('VPACPU: 0.12 cores, Mem: 300 MiB')
    act(() => chips[0].click())
    expect(onNavigate).toHaveBeenCalledWith(vpa)
  })
  it('shows nothing without a recommendation', () => {
    act(() => root.render(<PodRenderer data={pod} onCopy={() => {}} copied={null} />))
    expect(vpaChips()).toHaveLength(0)
  })
})
