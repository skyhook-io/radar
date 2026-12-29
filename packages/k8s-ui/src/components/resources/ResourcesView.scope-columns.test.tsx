// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { VirtuosoMockContext } from 'react-virtuoso'
import { afterEach, expect, it, vi } from 'vitest'
import { getColumnHeaderWidth, ResourcesView } from './ResourcesView'
import { KeyboardShortcutProvider } from '../../hooks/useKeyboardShortcuts'
import type { APIResource, NodePodSumCoverage } from '../../types'

;(globalThis as any).IS_REACT_ACT_ENVIRONMENT = true
window.matchMedia = vi.fn().mockReturnValue({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() })
Element.prototype.scrollIntoView = vi.fn()
const pods: APIResource = { group: '', version: 'v1', kind: 'Pod', name: 'pods', namespaced: true, isCrd: false, verbs: ['get', 'list'] }
const pod = (name: string, namespace: string, gpus = 0) => ({
  apiVersion: 'v1', kind: 'Pod',
  metadata: { name, namespace, uid: `${namespace}/${name}` },
  spec: { containers: [{ name: 'app', image: 'example', resources: gpus ? { limits: { 'nvidia.com/gpu': String(gpus) } } : {} }] },
  status: { phase: 'Running' },
})
const nodes: APIResource = { ...pods, kind: 'Node', name: 'nodes', namespaced: false }
let root: ReturnType<typeof createRoot> | undefined
let host: HTMLDivElement | undefined

afterEach(() => { act(() => root?.unmount()); host?.remove(); root = undefined; host = undefined; localStorage.clear() })

function render(namespaces: string[], items: any[], kind = pods, props = {}) {
  const view = <VirtuosoMockContext.Provider value={{ viewportHeight: 600, itemHeight: 40 }}><KeyboardShortcutProvider><ResourcesView
    namespaces={namespaces}
    apiResources={[kind]}
    resourceCounts={{ [kind.kind]: items.length }}
    selectedKindQuery={{ isLoading: false, data: items, resourceName: kind.name, group: '' }}
    locationPathname={`/resources/${kind.name}`}
    locationSearch=""
    onNavigate={() => {}}
    {...props}
  /></KeyboardShortcutProvider></VirtuosoMockContext.Provider>
  if (!root) {
    host = document.createElement('div'); document.body.append(host); root = createRoot(host)
  }
  act(() => root!.render(view))
}
const headerKeys = () => [...host!.querySelectorAll<HTMLElement>('thead th[data-column-key]')].map(th => th.dataset.columnKey)

it('leaves Namespace out while one namespace is picked, without touching the saved choice', () => {
  render(['a', 'b'], [pod('p1', 'a'), pod('p2', 'b')])
  expect(headerKeys()).toContain('namespace')
  render(['a'], [pod('p1', 'a')])
  expect(headerKeys()).not.toContain('namespace')
  render([], [pod('p1', 'a'), pod('p2', 'b')])
  expect(headerKeys()).toContain('namespace')
  // Nothing about the scope was written into the saved column choice.
  const saved = localStorage.getItem('radar-columns-pods')
  expect(saved === null || JSON.parse(saved).visible.includes('namespace')).toBe(true)
})

it('shows GPU while a listed pod requests GPUs, hides it otherwise, and keeps a user’s hide', () => {
  render([], [pod('p1', 'a')])
  expect(headerKeys()).not.toContain('gpu')
  render([], [pod('p1', 'a'), pod('trainer', 'ml', 2)])
  expect(headerKeys()).toContain('gpu')
  render(['a'], [pod('p1', 'a')])
  expect(headerKeys()).not.toContain('gpu')

  // Hidden by the user: GPU pods no longer bring it back.
  render([], [pod('p1', 'a'), pod('trainer', 'ml', 2)])
  act(() => { host!.querySelector<HTMLButtonElement>('button[aria-label="Configure columns"]')!.click() })
  const gpuToggle = [...document.querySelectorAll<HTMLInputElement>('[role="region"] input[type="checkbox"]')]
    .find(input => input.closest('label, li, div')?.textContent?.includes('GPU'))!
  expect(gpuToggle.checked).toBe(true)
  act(() => { gpuToggle.click() })
  expect(headerKeys()).not.toContain('gpu')
  expect(JSON.parse(localStorage.getItem('radar-columns-pods')!).hidden).toEqual(['gpu'])

  // Turned back on while GPU pods are listed: the data decides again.
  act(() => { gpuToggleNow().click() })
  expect(headerKeys()).toContain('gpu')
  render(['a'], [pod('p1', 'a')])
  expect(headerKeys()).not.toContain('gpu')
})

const gpuToggleNow = () => [...document.querySelectorAll<HTMLInputElement>('[role="region"] input[type="checkbox"]')]
  .find(input => input.closest('label, li, div')?.textContent?.includes('GPU'))!

it('lets GPU follow the data again for settings saved by the old one-shot auto-show', () => {
  localStorage.setItem('radar-columns-pods', JSON.stringify({
    visible: ['name', 'namespace', 'containers', 'status', 'cpu', 'memory', 'restarts', 'gpu', 'node', 'age'],
    widths: {},
  }))
  render([], [pod('p1', 'a')])
  expect(headerKeys()).not.toContain('gpu')
  expect(headerKeys()).toContain('restarts')
})

it('keeps a pin on the GPU column across a reload', () => {
  localStorage.setItem('radar-columns-pods', JSON.stringify({
    visible: ['name', 'namespace', 'containers', 'status', 'cpu', 'memory', 'restarts', 'node', 'age'],
    widths: {}, hidden: [], pinned: ['gpu'], order: ['name', 'gpu', 'namespace', 'containers', 'status', 'cpu', 'memory', 'restarts', 'node', 'age'],
  }))
  render([], [pod('p1', 'a'), pod('trainer', 'ml', 2)])
  expect(headerKeys()).toContain('gpu')
  // Any change saves the record again; the pin must still be in it.
  act(() => { host!.querySelector<HTMLButtonElement>('button[aria-label="Configure columns"]')!.click() })
  const ageToggle = [...document.querySelectorAll<HTMLInputElement>('[role="region"] input[type="checkbox"]')]
    .find(input => input.closest('label, li, div')?.textContent?.trim().startsWith('Age'))!
  act(() => { ageToggle.click() })
  expect(JSON.parse(localStorage.getItem('radar-columns-pods')!).pinned).toContain('gpu')
})

const readable = { status: 'complete', scope: { type: 'all_namespaces' }, gaps: [] } as NodePodSumCoverage['podCoverage']
const node = { apiVersion: 'v1', kind: 'Node', metadata: { name: 'n1', uid: 'n1' }, status: {} }
const renderNodes = (certainty?: NodePodSumCoverage['certainty'], nodeMetricsFailure?: string) => render([], [node], nodes, {
  nodeMetricsFailure,
  topNodeMetrics: [{ name: 'n1', cpu: 1e9, memory: 0, cpuAllocatable: 4e9, memoryAllocatable: 0, ...(certainty === 'exact' || certainty === 'lower_bound' ? { cpuRequest: 3e9, memoryRequest: 0, podCount: 1 } : {}) }],
  nodePodSumCoverage: certainty && { certainty, podCoverage: readable },
})
const headerMark = (key: string) => host!.querySelector(`th[data-column-key="${key}"] [role=note]`)?.textContent

it('shows CPU requested by default while requests are known, and marks the headings whose figures are not complete', () => {
  renderNodes('exact')
  expect(headerKeys()).toContain('cpuRequested')
  expect(headerKeys()).not.toContain('memoryRequested')
  expect([headerMark('cpu'), headerMark('memory')]).toEqual([undefined, undefined])
  renderNodes('lower_bound')
  expect(headerKeys()).toContain('cpuRequested')
  expect(['cpu', 'cpuRequested', 'memory', 'pods'].map(headerMark)).toEqual([undefined, '≥', undefined, '≥'])
  renderNodes('lower_bound', 'Last refresh failed.')
  expect(['cpu', 'cpuRequested', 'memory', 'pods'].map(headerMark)).toEqual(['?', '?', '?', '?'])
  renderNodes(undefined, 'Last refresh failed.')
  expect(['cpu', 'memory', 'pods'].map(headerMark)).toEqual(['?', '?', '?'])
  for (const noRequests of ['unknown', undefined] as const) {
    renderNodes(noRequests)
    expect(headerKeys()).not.toContain('cpuRequested')
    // An older Radar's Pod counts are the cluster's own, not partial.
    expect(['cpu', 'memory', 'pods'].map(headerMark)).toEqual(['?', '?', noRequests && '?'])
  }
})

it('says above the Nodes list what partial requests cover, and only then', () => {
  const notices = () => [...host!.querySelectorAll('[role=status]')].map(notice => notice.textContent)
  renderNodes('lower_bound')
  expect(notices()).toEqual(['Pods in some namespaces could not be read.'])
  for (const [certainty, failure] of [['exact'], ['unknown'], [undefined], ['lower_bound', 'Last refresh failed.']] as const) {
    renderNodes(certainty, failure)
    expect(notices()).toEqual([])
  }
  // The list's own notice comes first, and the two never stack.
  render([], [node], nodes, {
    topNodeMetrics: [{ name: 'n1', cpu: 1, memory: 1, cpuRequest: 1, podCount: 1 }],
    nodePodSumCoverage: { certainty: 'lower_bound', podCoverage: readable },
    selectedKindQuery: { isLoading: false, data: [node], resourceName: 'nodes', group: '', coverage: { ...readable, narrowedBy: ['namespace_collection'], read: { type: 'namespaces', namespaces: { count: 1, names: ['a'] } } } },
  })
  expect(notices()).toEqual([expect.stringContaining('Radar collects this kind only in')])
})

it.each([['the keyboard', true], ['a click', false]])('focus on a heading mark from %s opens its tooltip: %s', (_, byKeyboard) => {
  renderNodes('lower_bound')
  const mark = host!.querySelector<HTMLElement>('th[data-column-key="cpuRequested"] [role=note]')!
  const matches = mark.matches.bind(mark)
  mark.matches = ((selector: string) => (selector === ':focus-visible' ? byKeyboard : matches(selector))) as typeof mark.matches
  vi.useFakeTimers()
  try {
    act(() => mark.focus())
    act(() => { vi.advanceTimersByTime(1000) })
    expect(document.querySelector('[role=tooltip]') !== null).toBe(byKeyboard)
  } finally {
    vi.useRealTimers()
  }
})

it('keeps CPU requested hidden once the user hides it', () => {
  renderNodes('exact')
  act(() => { host!.querySelector<HTMLButtonElement>('button[aria-label="Configure columns"]')!.click() })
  const toggle = [...document.querySelectorAll<HTMLInputElement>('[role="region"] input[type="checkbox"]')]
    .find(input => input.closest('label, li, div')?.textContent?.includes('CPU requested'))!
  act(() => { toggle.click() })
  renderNodes('lower_bound')
  expect(headerKeys()).not.toContain('cpuRequested')
  expect(JSON.parse(localStorage.getItem('radar-columns-nodes')!).hidden).toEqual(['cpuRequested'])
})

it('gives a marked heading room for its mark', () => {
  const width = vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(500)
  const headingWidth = () => parseInt(host!.querySelectorAll<HTMLTableColElement>('colgroup col')[headerKeys().indexOf('memory')].style.width, 10)
  try {
    render([], [node], nodes, { topNodeMetrics: [] })
    const plain = headingWidth()
    render([], [node], nodes, { topNodeMetrics: [], nodeMetricsFailure: 'refused' })
    expect(headerMark('memory')).toBe('?')
    expect(headingWidth()).toBeGreaterThanOrEqual(plain + 20)
    width.mockReturnValue(1040)
    act(() => root!.unmount()); host!.remove(); root = undefined
    renderNodes('lower_bound')
    const requested = parseInt(host!.querySelectorAll<HTMLTableColElement>('colgroup col')[headerKeys().indexOf('cpuRequested')].style.width, 10)
    expect(requested).toBeGreaterThanOrEqual(getColumnHeaderWidth({ key: 'cpuRequested', label: 'CPU requested' }) + 20)
  } finally {
    width.mockRestore()
  }
})

it('re-renders only the changed row when the list refreshes', () => {
  const renders: string[] = []
  const probe = [{ key: 'probe', label: 'Probe', render: (r: any) => { renders.push(r.metadata.name); return 'x' } }]
  const stable = { namespaces: [], apiResources: [pods], resourceCounts: { Pod: 3 }, extraLeadingColumns: probe, onNavigate: () => {} }
  const items = ['p1', 'p2', 'p3'].map(name => pod(name, 'a'))
  render([], items, pods, stable)
  render([], items, pods, stable)
  renders.length = 0
  render([], [pod('p1', 'a'), ...items.slice(1)], pods, stable)
  expect(renders).toEqual(['p1'])
})

it('makes room for CPU requested by hiding Conditions before Pods', () => {
  const width = vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(1040)
  try {
    renderNodes('exact')
    expect(headerKeys()).toEqual(['name', 'status', 'cpu', 'cpuRequested', 'memory', 'pods', 'age'])
  } finally {
    width.mockRestore()
  }
})

it('offers the limits columns, hidden by default, only on a Radar that reports limits', () => {
  const limitToggles = () => {
    act(() => { host!.querySelector<HTMLButtonElement>('button[aria-label="Configure columns"]')!.click() })
    const found = [...document.querySelectorAll<HTMLInputElement>('[role="region"] input[type="checkbox"]')]
      .filter(input => /(CPU|Memory) limits/.test(input.closest('label, li, div')?.textContent ?? ''))
    return found
  }
  const withLimits = (nodeLimits: boolean) => render([], [node], nodes, {
    nodeLimits,
    topNodeMetrics: [{ name: 'n1', cpu: 1e9, memory: 0, cpuAllocatable: 4e9, memoryAllocatable: 0, cpuRequest: 3e9, memoryRequest: 0, podCount: 4, cpuLimit: 12e9, memoryLimit: 0, cpuUnlimitedPods: 2, memoryUnlimitedPods: 0 }],
    nodePodSumCoverage: { certainty: 'exact', podCoverage: readable },
  })

  withLimits(false)
  expect(headerKeys()).not.toContain('cpuLimits')
  expect(limitToggles()).toHaveLength(0)
  act(() => root!.unmount()); host!.remove(); root = undefined

  withLimits(true)
  expect(headerKeys()).not.toContain('cpuLimits')
  expect(headerKeys()).not.toContain('memoryLimits')
  const toggles = limitToggles()
  expect(toggles).toHaveLength(2)
  act(() => { toggles[0].click() })
  expect(headerKeys()).toContain('cpuLimits')
  expect(headerKeys().indexOf('cpuLimits')).toBe(headerKeys().indexOf('cpuRequested') + 1)
  const cell = host!.querySelector('td[data-column-key="cpuLimits"]')!
  expect(cell.textContent).toContain('300%')
  expect(cell.textContent).toContain('2 no limit')
})

it('names a node problem on the Status icon for screen readers', () => {
  render([], [{ ...node, status: { conditions: [{ type: 'Ready', status: 'True' }, { type: 'DiskPressure', status: 'True' }] } }], nodes, {})
  const icon = host!.querySelector<HTMLElement>('tbody [role=img]')!
  expect(icon.getAttribute('aria-label')).toMatch(/disk ?pressure/i)
})

it('marks a pod whose container is near its memory limit, and leaves other rows and CPU alone', () => {
  const Mi = 1024 * 1024
  const multiPod = (name: string, containerStates: Array<{ name: string; running?: boolean; ready?: boolean; waiting?: boolean; terminated?: boolean; isSidecar?: boolean }>) => ({
    apiVersion: 'v1', kind: 'Pod',
    metadata: { name, namespace: 'app', uid: `app/${name}` },
    spec: {
      containers: containerStates.filter(c => !c.isSidecar).map(c => ({ name: c.name, image: 'example' })),
      initContainers: containerStates.filter(c => c.isSidecar).map(c => ({ name: c.name, image: 'example', restartPolicy: 'Always' })),
    },
    status: {
      phase: 'Running',
      containerStatuses: containerStates.filter(c => !c.isSidecar).map(c => ({
        name: c.name,
        ready: c.ready ?? Boolean(c.running),
        state: c.running ? { running: { startedAt: '2026-01-01T00:00:00Z' } } : c.waiting ? { waiting: { reason: 'CrashLoopBackOff' } } : { terminated: { reason: 'OOMKilled' } },
      })),
      initContainerStatuses: containerStates.filter(c => c.isSidecar).map(c => ({
        name: c.name,
        ready: c.ready ?? Boolean(c.running),
        state: c.running ? { running: { startedAt: '2026-01-01T00:00:00Z' } } : { terminated: { reason: 'Completed' } },
      })),
    },
  })

  const items = [
    multiPod('hot-limit', [{ name: 'worker', running: true }, { name: 'idle', running: true }]),
    multiPod('hot-partial', [{ name: 'app', running: true }, { name: 'idle', running: true }]),
    multiPod('hot-multi', [{ name: 'worker', running: true }, { name: 'cache', running: true }, { name: 'idle', running: true }]),
    {
      ...multiPod('hot-pod-budget', [{ name: 'app', running: true }, { name: 'sidecar', running: true }]),
      spec: {
        resources: { limits: { memory: '1Gi' } },
        containers: [{ name: 'app', image: 'example' }, { name: 'sidecar', image: 'example' }],
        initContainers: [],
      },
    },
    {
      ...multiPod('pod-budget-only', [{ name: 'app', running: true }, { name: 'sidecar', running: true }]),
      spec: {
        resources: { limits: { memory: '1Gi' } },
        containers: [{ name: 'app', image: 'example' }, { name: 'sidecar', image: 'example' }],
        initContainers: [],
      },
    },
    multiPod('request-only', [{ name: 'app', running: true }, { name: 'idle', running: true }]),
    multiPod('already-red', [{ name: 'a', running: true }, { name: 'b', running: true }]),
    multiPod('single-hot', [{ name: 'solo', running: true }]),
    multiPod('stopped-hot', [{ name: 'crashed', waiting: true }, { name: 'idle', running: true }]),
    multiPod('terminated-hot', [{ name: 'job', terminated: true }, { name: 'sidecar', running: true }]),
    multiPod('unready-hot', [{ name: 'warming', running: true, ready: false }, { name: 'idle', running: true }]),
    multiPod('sidecar-hot', [{ name: 'app', running: true }, { name: 'istio-proxy', running: true, isSidecar: true }]),
    multiPod('older-radar', [{ name: 'a', running: true }, { name: 'b', running: true }]),
  ]

  const topPodMetrics = [
    {
      namespace: 'app', name: 'hot-limit',
      cpu: 950_000_000, cpuRequest: 0, cpuLimit: 2_000_000_000,
      memory: 115 * Mi, memoryRequest: 0, memoryLimit: 1000 * Mi,
      containers: [
        { name: 'worker', cpu: 950_000_000, cpuRequest: 0, cpuLimit: 1_000_000_000, memory: 95 * Mi, memoryRequest: 0, memoryLimit: 100 * Mi },
        { name: 'idle', cpu: 0, cpuRequest: 0, cpuLimit: 1_000_000_000, memory: 20 * Mi, memoryRequest: 0, memoryLimit: 900 * Mi },
      ],
    },
    {
      namespace: 'app', name: 'hot-partial',
      cpu: 10_000_000, cpuRequest: 0, cpuLimit: 0,
      memory: 60 * Mi, memoryRequest: 0, memoryLimit: 60 * Mi,
      containers: [
        { name: 'app', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: 57 * Mi, memoryRequest: 0, memoryLimit: 60 * Mi },
        { name: 'idle', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: 3 * Mi, memoryRequest: 0, memoryLimit: 0 },
      ],
    },
    {
      namespace: 'app', name: 'hot-multi',
      cpu: 10_000_000, cpuRequest: 0, cpuLimit: 0,
      memory: 204 * Mi, memoryRequest: 0, memoryLimit: 1100 * Mi,
      containers: [
        { name: 'worker', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: 95 * Mi, memoryRequest: 0, memoryLimit: 100 * Mi },
        { name: 'cache', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: 89 * Mi, memoryRequest: 0, memoryLimit: 100 * Mi },
        { name: 'idle', cpu: 0, cpuRequest: 0, cpuLimit: 0, memory: 20 * Mi, memoryRequest: 0, memoryLimit: 900 * Mi },
      ],
    },
    {
      namespace: 'app', name: 'hot-pod-budget',
      cpu: 10_000_000, cpuRequest: 0, cpuLimit: 0,
      memory: 115 * Mi, memoryRequest: 0, memoryLimit: 1024 * Mi,
      containers: [
        { name: 'app', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: 95 * Mi, memoryRequest: 0, memoryLimit: 100 * Mi },
        { name: 'sidecar', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: 20 * Mi, memoryRequest: 0, memoryLimit: 0 },
      ],
    },
    {
      namespace: 'app', name: 'pod-budget-only',
      cpu: 10_000_000, cpuRequest: 0, cpuLimit: 0,
      memory: 500 * Mi, memoryRequest: 0, memoryLimit: 1024 * Mi,
      containers: [
        { name: 'app', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: 450 * Mi, memoryRequest: 0, memoryLimit: 0 },
        { name: 'sidecar', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: 50 * Mi, memoryRequest: 0, memoryLimit: 0 },
      ],
    },
    {
      namespace: 'app', name: 'request-only',
      cpu: 10_000_000, cpuRequest: 0, cpuLimit: 0,
      memory: 310 * Mi, memoryRequest: 200 * Mi, memoryLimit: 0,
      containers: [
        { name: 'app', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: 300 * Mi, memoryRequest: 100 * Mi, memoryLimit: 0 },
        { name: 'idle', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: 10 * Mi, memoryRequest: 100 * Mi, memoryLimit: 0 },
      ],
    },
    {
      namespace: 'app', name: 'already-red',
      cpu: 10_000_000, cpuRequest: 0, cpuLimit: 0,
      memory: 895 * Mi, memoryRequest: 0, memoryLimit: 1000 * Mi,
      containers: [
        { name: 'a', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: 95 * Mi, memoryRequest: 0, memoryLimit: 100 * Mi },
        { name: 'b', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: 800 * Mi, memoryRequest: 0, memoryLimit: 900 * Mi },
      ],
    },
    {
      namespace: 'app', name: 'single-hot',
      cpu: 10_000_000, cpuRequest: 0, cpuLimit: 0,
      memory: 95 * Mi, memoryRequest: 0, memoryLimit: 100 * Mi,
    },
    {
      namespace: 'app', name: 'stopped-hot',
      cpu: 10_000_000, cpuRequest: 0, cpuLimit: 0,
      memory: 115 * Mi, memoryRequest: 0, memoryLimit: 1000 * Mi,
      containers: [
        { name: 'crashed', cpu: 0, cpuRequest: 0, cpuLimit: 0, memory: 95 * Mi, memoryRequest: 0, memoryLimit: 100 * Mi },
        { name: 'idle', cpu: 10_000_000, cpuRequest: 0, cpuLimit: 0, memory: 20 * Mi, memoryRequest: 0, memoryLimit: 900 * Mi },
      ],
    },
    {
      namespace: 'app', name: 'terminated-hot',
      cpu: 10_000_000, cpuRequest: 0, cpuLimit: 0,
      memory: 115 * Mi, memoryRequest: 0, memoryLimit: 1000 * Mi,
      containers: [
        { name: 'job', cpu: 0, cpuRequest: 0, cpuLimit: 0, memory: 95 * Mi, memoryRequest: 0, memoryLimit: 100 * Mi },
        { name: 'sidecar', cpu: 10_000_000, cpuRequest: 0, cpuLimit: 0, memory: 20 * Mi, memoryRequest: 0, memoryLimit: 900 * Mi },
      ],
    },
    {
      namespace: 'app', name: 'unready-hot',
      cpu: 10_000_000, cpuRequest: 0, cpuLimit: 0,
      memory: 115 * Mi, memoryRequest: 0, memoryLimit: 1000 * Mi,
      containers: [
        { name: 'warming', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: 95 * Mi, memoryRequest: 0, memoryLimit: 100 * Mi },
        { name: 'idle', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: 20 * Mi, memoryRequest: 0, memoryLimit: 900 * Mi },
      ],
    },
    {
      namespace: 'app', name: 'sidecar-hot',
      cpu: 10_000_000, cpuRequest: 0, cpuLimit: 0,
      memory: 115 * Mi, memoryRequest: 0, memoryLimit: 1000 * Mi,
      containers: [
        { name: 'app', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: 20 * Mi, memoryRequest: 0, memoryLimit: 900 * Mi },
        { name: 'istio-proxy', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: 95 * Mi, memoryRequest: 0, memoryLimit: 100 * Mi },
      ],
    },
    {
      // Older Radar: no containers breakdown.
      namespace: 'app', name: 'older-radar',
      cpu: 10_000_000, cpuRequest: 0, cpuLimit: 0,
      memory: 115 * Mi, memoryRequest: 0, memoryLimit: 1000 * Mi,
    },
  ]

  render(['app'], items, pods, { topPodMetrics })
  // The cell's text, the fill of its bar, then what the triangle names.
  const cell = (podName: string, column: string) => {
    const row = [...host!.querySelectorAll<HTMLTableRowElement>('tbody tr')].find(r => r.textContent?.includes(podName))!
    const td = row.querySelectorAll('td')[headerKeys().indexOf(column)]
    const text = [...td.querySelectorAll('span')].filter(s => !s.querySelector('span')).map(s => s.textContent).filter(Boolean).join(' ')
    const bars = [...td.querySelectorAll<HTMLElement>('[style*="width"]')].map(b => ` [${b.className.includes('bg-red-') ? 'red ' : ''}${Math.round(parseFloat(b.style.width))}]`)
    const mark = td.querySelector('svg')?.getAttribute('aria-label')?.replace('Near memory limit:', ' !')
    return `${text}${bars.join('')}${mark ?? ''}`
  }

  // The text and the bar stay the pod's; the triangle is the container's.
  expect(cell('hot-limit', 'memory')).toBe('115Mi / 1000Mi 12% [12] ! worker 95%')
  expect(cell('hot-partial', 'memory')).toBe('60Mi 1 unbounded ! app 95%')
  // In a narrow column the tag gives way, so the triangle stays in view.
  expect([...host!.querySelectorAll('tbody span')].find(s => s.textContent === '1 unbounded')!.className).toContain('truncate')
  expect(cell('hot-multi', 'memory')).toBe('204Mi / 1.1Gi 19% [19] ! worker 95%, cache 89%')
  expect(cell('hot-pod-budget', 'memory')).toMatch(/^115Mi \/ 1\.0Gi 11% \[11\] ! \w+ 95%$/)
  expect(cell('unready-hot', 'memory')).toBe('115Mi / 1000Mi 12% [12] ! warming 95%')
  expect(cell('sidecar-hot', 'memory')).toBe('115Mi / 1000Mi 12% [12] ! istio-proxy 95%')

  // CPU near its limit kills nothing.
  expect(cell('hot-limit', 'cpu')).toBe('950m / 2000m 48% [48]')

  // A red bar says it already.
  expect(cell('already-red', 'memory')).toBe('895Mi / 1000Mi 90% [red 90]')
  expect(cell('single-hot', 'memory')).toBe('95Mi / 100Mi 95% [red 95]')
  expect(cell('request-only', 'memory')).toBe('310Mi / 200Mi 155% [100]')
  expect(cell('pod-budget-only', 'memory')).toBe('500Mi / 1.0Gi 49% [49]')
  for (const quiet of ['stopped-hot', 'terminated-hot', 'older-radar']) {
    expect(cell(quiet, 'memory')).toBe('115Mi / 1000Mi 12% [12]')
  }

  // The same row follows its container between refreshes.
  const metricFor = (workerMi: number) => [{
    namespace: 'app', name: 'hot-limit',
    cpu: 10_000_000, cpuRequest: 0, cpuLimit: 0,
    memory: (workerMi + 20) * Mi, memoryRequest: 0, memoryLimit: 1000 * Mi,
    containers: [
      { name: 'worker', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: workerMi * Mi, memoryRequest: 0, memoryLimit: 100 * Mi },
      { name: 'idle', cpu: 5_000_000, cpuRequest: 0, cpuLimit: 0, memory: 20 * Mi, memoryRequest: 0, memoryLimit: 900 * Mi },
    ],
  }]
  const running = [multiPod('hot-limit', [{ name: 'worker', running: true }, { name: 'idle', running: true }])]
  const crashed = [multiPod('hot-limit', [{ name: 'worker', waiting: true }, { name: 'idle', running: true }])]
  render(['app'], running, pods, { topPodMetrics: metricFor(95) })
  expect(cell('hot-limit', 'memory')).toBe('115Mi / 1000Mi 12% [12] ! worker 95%')
  render(['app'], running, pods, { topPodMetrics: metricFor(70) })
  expect(cell('hot-limit', 'memory')).toBe('90Mi / 1000Mi 9% [9]')
  render(['app'], crashed, pods, { topPodMetrics: metricFor(95) })
  expect(cell('hot-limit', 'memory')).toBe('115Mi / 1000Mi 12% [12]')
})

it("explains the triangle in the popup, and never shows a stopped container's last reading there", () => {
  vi.useFakeTimers()
  try {
    const Mi = 1024 * 1024
    const onePod = (name: string, state: object) => {
      const p = pod(name, 'app')
      return { ...p, status: { ...p.status, containerStatuses: [{ name: 'app', state }] } }
    }
    const reading = (name: string, used: number, limit: number) => ({ name, cpu: 0, cpuRequest: 0, cpuLimit: 0, memory: used * Mi, memoryRequest: 0, memoryLimit: limit * Mi })
    const hot = onePod('hot', { running: {} })
    hot.spec.containers.push({ ...hot.spec.containers[0], name: 'idle' })
    const items = [onePod('up', { running: {} }), onePod('down', { waiting: { reason: 'CrashLoopBackOff' } }), hot]
    const topPodMetrics = [
      { namespace: 'app', ...reading('up', 95, 100) },
      { namespace: 'app', ...reading('down', 95, 100) },
      { namespace: 'app', ...reading('hot', 115, 1000), containers: [reading('app', 95, 100), reading('idle', 20, 900)] },
    ]
    const popup = (name: string) => {
      const row = [...host!.querySelectorAll('tbody tr')].find(r => r.textContent!.includes(name))!
      const numbers = [...row.querySelectorAll('span')].find(s => /^\d+Mi \/ \d+Mi$/.test(s.textContent!))!
      act(() => { numbers.dispatchEvent(new MouseEvent('mouseover', { bubbles: true, relatedTarget: document.body })); vi.advanceTimersByTime(1000) })
      const text = [...document.querySelectorAll('[role="tooltip"]')].at(-1)?.textContent
      act(() => { numbers.dispatchEvent(new MouseEvent('mouseout', { bubbles: true, relatedTarget: document.body })); vi.advanceTimersByTime(1000) })
      return text
    }
    render(['app'], items, pods, { topPodMetrics })
    expect(popup('hot')).toContain('A container is near its memory limitIt can be OOMKilled')
    expect(popup('hot')).toContain('app95Mi / 100Mi 95%')
    // The red bar needs no explanation.
    expect(popup('up')).toContain('95Mi / 100Mi')
    expect(popup('up')).not.toContain('OOMKilled')
    expect(popup('down')).toContain('not running')
    expect(popup('down')).not.toContain('95Mi')
  } finally { vi.useRealTimers() }
})
