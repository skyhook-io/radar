// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { setApiBase } from '../../api/config'
import { NavCustomizationProvider, type DisabledFeature } from '../../context/NavCustomization'
import { PrometheusCharts } from './PrometheusCharts'
import { PrometheusChartsGrid } from './PrometheusChartsGrid'

vi.mock('./RightsizingStrip', () => ({ RightsizingStrip: () => null }))

afterEach(() => {
  setApiBase('/api')
  vi.unstubAllGlobals()
})

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
const workload = (limits: Record<string, string>) => ({
  kind: 'Deployment', apiVersion: 'apps/v1', spec: { template: { spec: { containers: [{ name: 'c', resources: { limits } }] } } },
})
const gpuDeployment = workload({ 'nvidia.com/gpu': '1' })
const answer = (patch: Record<string, unknown> = {}) => ({
  status: 'available', target: { scope: 'workload', kind: 'Deployment', namespace: 'ml', name: 'trainer' }, schema: 'openmetrics',
  evaluatedAt: 240, start: 0, end: 240, stepSeconds: 60, pods: 1, podsTotal: 1,
  devices: [{
    node: 'n1', gpu: '0', sharing: 'time_sliced', readingScope: 'device', provenance: 'device_only', computeMetricFamily: 'gr_engine_util_ratio',
    lastSampleTimestamp: 240, sampleAgeSeconds: 0, fresh: true, sampleCount: 2,
    samples: [{ timestamp: 180, computePercent: 40, fbUsedBytes: 1024 }, { timestamp: 240, computePercent: 50, fbUsedBytes: 2048 }],
  }],
  ...patch,
})

async function mount(view: 'grid' | 'drawer', opts: { resource?: unknown; kind?: string; features?: Record<string, boolean>; gpu?: (path: string) => Response | Promise<Response> } = {}) {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  setApiBase('/c/review/api')
  const gpuRequests: string[] = []
  let resourceReads = 0
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const url = new URL(input, 'http://localhost')
    if (url.pathname.endsWith('/capabilities')) return json({ features: opts.features ?? { gpuTelemetry: true, gpuHistory: true } })
    if (url.pathname.endsWith('/version')) return json({ currentVersion: 'v1.20.0' })
    if (url.pathname.endsWith('/prometheus/status')) return json({ available: true, connected: true })
    if (url.pathname.includes('/prometheus/gpu/')) {
      gpuRequests.push(url.pathname + url.search)
      return (opts.gpu ?? (() => json(answer())))(url.pathname + url.search)
    }
    if (url.pathname.includes('/prometheus/resources/')) {
      resourceReads++
      return json({ unit: 'cores', result: { series: [] } })
    }
    if (url.pathname.includes('/prometheus/workload/')) return json({ state: 'available', history: {}, comparison: {}, panels: {}, sources: [], pods: 1, podsTotal: 1 })
    return json({})
  }))
  const kind = opts.kind ?? 'Deployment'
  const Charts = view === 'grid' ? PrometheusChartsGrid : PrometheusCharts
  const host = document.createElement('div')
  const root = createRoot(host)
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
  const render = (next: { resource?: unknown; disabledFeatures?: DisabledFeature[] } = {}) => act(async () => {
    root.render(
      <MemoryRouter>
        <NavCustomizationProvider value={{ disabledFeatures: next.disabledFeatures }}>
          <QueryClientProvider client={client}>
            <Charts kind={kind} namespace={kind === 'Node' ? '' : 'ml'} name="trainer" resource={next.resource ?? opts.resource ?? gpuDeployment} {...(view === 'drawer' && { showEmptyState: true })} />
          </QueryClientProvider>
        </NavCustomizationProvider>
      </MemoryRouter>,
    )
  })
  await render()
  await vi.waitFor(() => expect(resourceReads).toBeGreaterThan(0))
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)) })
  return { host, client, render, gpuRequests, unmount: () => { act(() => root.unmount()); client.clear() } }
}

it('the full page asks for replaced Pods and says which Pods the charts cover', async () => {
  const m = await mount('grid', { gpu: () => json(answer({ history: { mode: 'current-pods', reason: 'No retained ownership.' } })) })
  try {
    expect(m.gpuRequests).toEqual(['/c/review/api/prometheus/gpu/workloads/Deployment/ml/trainer?range=1h&previousPods=true'])
    const gpu = m.host.querySelector('[aria-label="GPU over time"]')!
    expect(gpu.textContent).toContain('GPU compute')
    expect(gpu.textContent).toContain('GPU memory')
    expect(gpu.textContent).toContain('Current Pods only')
    expect(gpu.textContent).toContain('is shared (Time-sliced), so each line covers the whole device')
  } finally {
    m.unmount()
  }
})

it('says once, in the Workload history details, that past sharing is unconfirmed', async () => {
  const body = answer({ history: { mode: 'workload-history' } })
  Object.assign(body.devices[0], { sharing: 'unknown', readingScope: 'pod', sharingUnknownFromPreviousPods: true })
  const m = await mount('grid', { gpu: () => json(body) })
  try {
    const gpu = m.host.querySelector('[aria-label="GPU over time"]')!
    expect(gpu.querySelectorAll('.metrics-chart')).toHaveLength(2)
    expect(gpu.textContent).toContain('Workload history')
    expect(gpu.textContent!.split("other Pods' work")).toHaveLength(2)
    expect(gpu.querySelector('.metrics-chart-grid')!.textContent).not.toContain("other Pods' work")
  } finally {
    m.unmount()
  }
})

it('the drawer covers current Pods, as its CPU and memory tabs do', async () => {
  const m = await mount('drawer')
  try {
    expect(m.gpuRequests).toEqual(['/c/review/api/prometheus/gpu/workloads/Deployment/ml/trainer?range=1h'])
    const tabs = [...m.host.querySelectorAll<HTMLButtonElement>('button[aria-pressed]')]
    expect(tabs.map((tab) => tab.textContent)).toEqual(['CPU', 'Memory', 'GPU compute', 'GPU memory', 'Net RX', 'Net TX', 'Disk I/O'])
    await act(async () => { tabs[2].click() })
    expect(m.host.textContent).toContain('1 current pod; pods replaced during the window are not included')
    expect(m.host.textContent).toContain('so each line covers the whole device')
    expect(tabs[2].getAttribute('aria-pressed')).toBe('true')
    expect(tabs[0].getAttribute('aria-pressed')).toBe('false')
  } finally {
    m.unmount()
  }
})

it.each([
  ['a CPU-only Deployment', { resource: workload({ cpu: '1' }) }],
  ['a CPU-only Node', { kind: 'Node', resource: { kind: 'Node', status: { capacity: { cpu: '4' } } } }],
  ['an older Radar', { features: { gpuTelemetry: true } }],
])('%s gets no GPU request and no GPU chart', async (_, opts) => {
  for (const view of ['grid', 'drawer'] as const) {
    const m = await mount(view, opts)
    try {
      expect(m.gpuRequests).toEqual([])
      expect(m.host.textContent).not.toContain('GPU')
    } finally {
      m.unmount()
    }
  }
})

it('a GPU workload without readings gets no empty chart', async () => {
  const m = await mount('grid', { gpu: () => json(answer({ status: 'no_series_for_target', devices: [] })) })
  try {
    expect(m.gpuRequests).toHaveLength(1)
    expect(m.host.textContent).not.toContain('GPU compute')
  } finally {
    m.unmount()
  }
})

const failed = (status = 'query_failed') => answer({
  status, reason: 'GPU telemetry query timed out.', devices: [], history: { mode: 'workload-history' },
  ...(status === 'scope_unprovable' && { clusterScope: { state: 'several_clusters', note: 'More than one cluster writes to this store.' } }),
})
const gpuNode = { kind: 'Node', resource: { kind: 'Node', status: { capacity: { 'nvidia.com/gpu': '1' } } } }
const chartTitles = (host: HTMLElement) => [...host.querySelectorAll('.metrics-chart h3')].map((h) => h.textContent)

it.each([
  ['a workload', {}],
  ['a Node', gpuNode],
])('a failed read of %s says so in place of both charts', async (_, opts) => {
  const m = await mount('grid', { ...opts, gpu: () => json(failed()) })
  try {
    await vi.waitFor(() => expect(m.host.textContent!.split('Could not read GPU history')).toHaveLength(3), 4000)
    expect(chartTitles(m.host)).toEqual(expect.arrayContaining(['GPU compute', 'GPU memory']))
    expect(m.host.textContent).toContain('GPU telemetry query timed out.')
    expect(m.host.querySelector('[aria-label="GPU over time"]')?.textContent ?? '').not.toContain('Workload history')
  } finally {
    m.unmount()
  }
})

it('the drawer says a read failed under its GPU tabs', async () => {
  const m = await mount('drawer', { gpu: () => json(failed()) })
  try {
    const tab = await vi.waitFor(() => {
      const found = [...m.host.querySelectorAll<HTMLButtonElement>('button[aria-pressed]')].find((button) => button.textContent === 'GPU compute')
      expect(found).toBeDefined()
      return found!
    }, 4000)
    await act(async () => { tab.click() })
    expect(m.host.textContent).toContain('Could not read GPU history: GPU telemetry query timed out.')
  } finally {
    m.unmount()
  }
})

it.each(['grid', 'drawer'] as const)('the %s keeps its GPU charts in place while a failed read is retried', async (view) => {
  let hang = false
  const m = await mount(view, { gpu: () => (hang ? new Promise<Response>(() => {}) : json(failed())) })
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('GPU compute'), 4000)
    hang = true
    await act(async () => { void m.client.refetchQueries({ queryKey: ['gpu-history'] }); await new Promise((resolve) => setTimeout(resolve, 20)) })
    expect(m.host.textContent).toContain('GPU compute')
    expect(m.host.textContent).toContain('GPU memory')
  } finally {
    m.unmount()
  }
})

const empty = () => answer({ status: 'no_series_for_target', devices: [] })
const pending = () => new Promise<Response>(() => {})
const settle = () => new Promise((resolve) => setTimeout(resolve, 20))

it.each(['grid', 'drawer'] as const)('the %s says a refresh failed after a read with nothing to show', async (view) => {
  let fail = false
  const m = await mount(view, { gpu: () => json(fail ? failed() : empty()) })
  try {
    expect(m.gpuRequests).toHaveLength(1)
    expect(m.host.textContent).not.toContain('GPU compute')
    fail = true
    await act(async () => { await m.client.refetchQueries({ queryKey: ['gpu-history'] }) })
    await vi.waitFor(() => expect(m.host.textContent).toContain('GPU compute'))
    if (view === 'drawer') await act(async () => { [...m.host.querySelectorAll('button')].find((b) => b.textContent === 'GPU compute')!.click() })
    expect(m.host.textContent).toContain('Could not read GPU history')
  } finally {
    m.unmount()
  }
})

async function pickRange(host: HTMLElement, range: string) {
  const select = [...host.querySelectorAll('select')].find((el) => [...el.options].some((option) => option.value === range))!
  await act(async () => {
    select.value = range
    select.dispatchEvent(new Event('change', { bubbles: true }))
    await settle()
  })
}

it('while a new range loads, only charts the previous range had are shown, as loading', async () => {
  for (const [first, panels] of [[answer(), 2], [empty(), 0]] as const) {
    const m = await mount('grid', { gpu: (path) => (path.includes('range=6h') ? pending() : json(first)) })
    try {
      await pickRange(m.host, '6h')
      expect(m.gpuRequests.at(-1)).toContain('range=6h')
      const gpu = m.host.querySelector('[aria-label="GPU over time"]')
      expect(gpu?.querySelectorAll('.metrics-chart') ?? []).toHaveLength(panels)
      expect(gpu?.querySelectorAll('.metrics-chart .animate-spin') ?? []).toHaveLength(panels)
      expect(m.host.textContent).not.toContain('Could not read GPU history')
    } finally {
      m.unmount()
    }
  }
})

it('a failed new range stays in place while retried, even after a range with nothing to show', async () => {
  let hang = false
  const m = await mount('grid', { gpu: (path) => (!path.includes('range=6h') ? json(empty()) : hang ? pending() : json(failed())) })
  try {
    await pickRange(m.host, '6h')
    await vi.waitFor(() => expect(m.host.textContent).toContain('Could not read GPU history'), 4000)
    hang = true
    await act(async () => { void m.client.refetchQueries({ queryKey: ['gpu-history'], type: 'active' }); await settle() })
    expect(m.host.textContent).toContain('GPU compute')
  } finally {
    m.unmount()
  }
})

it('a failed refresh does not claim the failed charts cover the workload history', async () => {
  let fail = false
  const m = await mount('grid', { gpu: () => json(fail ? failed() : answer({ history: { mode: 'workload-history' } })) })
  try {
    const gpu = () => m.host.querySelector('[aria-label="GPU over time"]')!.textContent
    expect(gpu()).toContain('Workload history')
    fail = true
    await act(async () => { await m.client.refetchQueries({ queryKey: ['gpu-history'] }) })
    await vi.waitFor(() => expect(gpu()).toContain('Could not read GPU history'))
    expect(gpu()).not.toContain('Workload history')
  } finally {
    m.unmount()
  }
})

it.each([
  'prometheus_unavailable',
  'access_denied',
])('%s is explained on the Node page, and left to the GPU activity strip elsewhere', async (status) => {
  const node = await mount('grid', { ...gpuNode, gpu: () => json(failed(status)) })
  try {
    expect(node.host.textContent!.split('GPU telemetry query timed out.')).toHaveLength(3)
    expect(chartTitles(node.host)).toEqual(['CPU', 'Memory', 'GPU compute', 'GPU memory', 'Disk'])
  } finally {
    node.unmount()
  }
  for (const [view, opts] of [['grid', {}], ['drawer', {}], ['drawer', gpuNode]] as const) {
    const m = await mount(view, { ...opts, gpu: () => json(failed(status)) })
    try {
      expect(m.gpuRequests).toHaveLength(1)
      expect(m.host.textContent).not.toContain('GPU compute')
    } finally {
      m.unmount()
    }
  }
})

it.each([
  ['a workload', {}],
  ['a Node', gpuNode],
])('a range whose cluster cannot be proven says so in both charts of %s', async (_, opts) => {
  const m = await mount('grid', { ...opts, gpu: () => json(failed('scope_unprovable')) })
  try {
    expect(chartTitles(m.host)).toEqual(expect.arrayContaining(['GPU compute', 'GPU memory']))
    expect(m.host.querySelectorAll('[data-cluster-scope="several_clusters"]')).toHaveLength(2)
    expect(m.host.textContent).toContain('More than one cluster writes to this store.')
    expect(m.host.textContent).not.toContain('Could not read GPU history')
    expect(m.host.querySelector('[aria-label="GPU over time"]')?.textContent ?? '').not.toContain('Workload history')
  } finally {
    m.unmount()
  }
})

it.each([
  ['a workload', {}],
  ['a Node', gpuNode],
])('the drawer of %s says the cluster of a range cannot be proven', async (_, opts) => {
  const m = await mount('drawer', { ...opts, gpu: () => json(failed('scope_unprovable')) })
  try {
    const tab = [...m.host.querySelectorAll('button')].find((button) => button.textContent === 'GPU memory')
    expect(tab).toBeDefined()
    await act(async () => { tab!.click() })
    expect(m.host.querySelectorAll('[data-cluster-scope="several_clusters"]')).toHaveLength(1)
  } finally {
    m.unmount()
  }
})

it('a failed refresh after an unproven cluster reports the failure', async () => {
  let fail = false
  const m = await mount('grid', { gpu: () => json(failed(fail ? 'query_failed' : 'scope_unprovable')) })
  try {
    fail = true
    await act(async () => { await m.client.refetchQueries({ queryKey: ['gpu-history'] }) })
    await vi.waitFor(() => expect(m.host.textContent).toContain('Could not read GPU history'))
    expect(m.host.querySelector('[data-cluster-scope]')).toBeNull()
  } finally {
    m.unmount()
  }
})

it.each([
  ['the host turns GPUs off', { disabledFeatures: ['gpus' as const] }],
  ['the workload stops requesting GPUs', { resource: workload({ cpu: '1' }) }],
])('loaded or failed GPU charts go away when %s', async (_, change) => {
  for (const view of ['grid', 'drawer'] as const) {
    for (const body of [answer(), failed()]) {
      const m = await mount(view, { gpu: () => json(body) })
      try {
        await vi.waitFor(() => expect(m.host.textContent).toContain('GPU compute'), 4000)
        if (view === 'drawer') await act(async () => { [...m.host.querySelectorAll('button')].find((button) => button.textContent === 'GPU compute')!.click() })
        await m.render(change)
        expect(m.host.textContent).not.toContain('GPU')
        if (view === 'drawer') expect(m.host.querySelector('button[aria-pressed="true"]')?.textContent).toBe('CPU')
      } finally {
        m.unmount()
      }
    }
  }
}, 10_000)

it.each(['no_dcgm_series', 'no_series_for_target', 'no_gpu_requested'])('%s leaves the Node page without GPU charts', async (status) => {
  const m = await mount('grid', { ...gpuNode, gpu: () => json(failed(status)) })
  try {
    expect(m.gpuRequests).toHaveLength(1)
    expect(chartTitles(m.host)).toEqual(['CPU', 'Memory', 'Disk'])
  } finally {
    m.unmount()
  }
})

it('a GPU Node draws its GPU charts beside CPU and memory', async () => {
  const m = await mount('grid', {
    kind: 'Node',
    resource: { kind: 'Node', status: { capacity: { 'nvidia.com/gpu': '1' } } },
    gpu: () => json(answer({ target: { scope: 'node', kind: 'Node', name: 'trainer' }, pods: undefined, podsTotal: undefined })),
  })
  try {
    expect(m.gpuRequests).toEqual(['/c/review/api/prometheus/gpu/nodes/trainer?range=1h'])
    expect([...m.host.querySelectorAll('.metrics-chart h3')].map((h) => h.textContent)).toEqual(['CPU', 'Memory', 'GPU compute · graphics engine active', 'GPU memory', 'Disk'])
  } finally {
    m.unmount()
  }
})
