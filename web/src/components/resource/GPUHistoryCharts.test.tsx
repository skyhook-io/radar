// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { setApiBase } from '../../api/config'
import { NavCustomizationProvider } from '../../context/NavCustomization'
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

async function mount(view: 'grid' | 'drawer', opts: { resource?: unknown; kind?: string; features?: Record<string, boolean>; gpu?: () => Response } = {}) {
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
      return (opts.gpu ?? (() => json(answer())))()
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
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  await act(async () => {
    root.render(
      <MemoryRouter>
        <NavCustomizationProvider value={undefined}>
          <QueryClientProvider client={client}>
            <Charts kind={kind} namespace={kind === 'Node' ? '' : 'ml'} name="trainer" resource={opts.resource ?? gpuDeployment} {...(view === 'drawer' && { showEmptyState: true })} />
          </QueryClientProvider>
        </NavCustomizationProvider>
      </MemoryRouter>,
    )
  })
  await vi.waitFor(() => expect(resourceReads).toBeGreaterThan(0))
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)) })
  return { host, gpuRequests, unmount: () => { act(() => root.unmount()); client.clear() } }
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

it('a failed query is shown as a failure, not as no GPU data', async () => {
  const m = await mount('grid', { gpu: () => json(answer({ status: 'query_failed', reason: 'GPU telemetry query timed out.', devices: [] })) })
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('GPU telemetry query timed out.'), 4000)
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
