// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { setApiBase } from './config'
import { WorkloadGPUTelemetry } from '../components/resource/WorkloadGPUTelemetry'
import { NodeRenderer } from '../components/resources/renderers/NodeRenderer'
import { NavCustomizationProvider, type DisabledFeature } from '../context/NavCustomization'

afterEach(() => {
  setApiBase('/api')
  vi.unstubAllGlobals()
})

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const gpuDeployment = {
  kind: 'Deployment',
  metadata: { name: 'trainer', namespace: 'ml' },
  spec: { template: { spec: { containers: [{ name: 'c', resources: { limits: { 'nvidia.com/gpu': '1' } } }] } } },
}

async function mount(
  radar: 'supported' | 'older',
  resource: unknown,
  telemetry: () => Response,
  disabledFeatures?: DisabledFeature[],
) {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  setApiBase('/c/review/api')
  const requests: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const url = new URL(input, 'http://localhost')
    requests.push(url.pathname)
    if (url.pathname.endsWith('/capabilities')) return json({ features: radar === 'supported' ? { gpuTelemetry: true } : {} })
    if (url.pathname.endsWith('/version')) return json({ currentVersion: 'v1.20.0' })
    if (url.pathname.includes('/prometheus/gpu/')) return telemetry()
    return json({})
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const host = document.createElement('div')
  const root = createRoot(host)
  await act(async () => {
    root.render(
      <NavCustomizationProvider value={disabledFeatures ? { disabledFeatures } : undefined}>
        <QueryClientProvider client={client}>
          <WorkloadGPUTelemetry kind="Deployment" namespace="ml" name="trainer" resource={resource} />
        </QueryClientProvider>
      </NavCustomizationProvider>,
    )
  })
  const unmount = () => { act(() => root.unmount()); client.clear() }
  return { host, requests, unmount, client, telemetryRequests: () => requests.filter((p) => p.includes('/prometheus/gpu/')) }
}

it('an older Radar gets no strip and no GPU telemetry request', async () => {
  const m = await mount('older', gpuDeployment, () => json({}))
  try {
    await vi.waitFor(() => expect(m.requests.some((p) => p.endsWith('/capabilities'))).toBe(true))
    await act(async () => { await new Promise((r) => setTimeout(r, 20)) })
    expect(m.telemetryRequests()).toEqual([])
    expect(m.host.textContent).toBe('')
  } finally {
    m.unmount()
  }
})

it('a workload without GPU requests makes no request', async () => {
  const cpuOnly = { ...gpuDeployment, spec: { template: { spec: { containers: [{ name: 'c' }] } } } }
  const m = await mount('supported', cpuOnly, () => json({}))
  try {
    await vi.waitFor(() => expect(m.requests.some((p) => p.endsWith('/capabilities'))).toBe(true))
    await act(async () => { await new Promise((r) => setTimeout(r, 20)) })
    expect(m.telemetryRequests()).toEqual([])
    expect(m.host.textContent).toBe('')
  } finally {
    m.unmount()
  }
})

it('reads the workload route and shows access_denied from its 403 body', async () => {
  const body = {
    status: 'access_denied', reason: 'GPU telemetry for a workload requires permission to get the workload and list Pods in its namespace.',
    error: 'GPU telemetry for a workload requires permission to get the workload and list Pods in its namespace.',
    target: { scope: 'workload', kind: 'Deployment', namespace: 'ml', name: 'trainer' }, schema: 'none',
    evaluatedAt: 1_700_000_000, devices: [],
  }
  const m = await mount('supported', gpuDeployment, () => json(body, 403))
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('GPU activity not permitted'))
    expect(m.telemetryRequests()).toEqual(['/c/review/api/prometheus/gpu/workloads/Deployment/ml/trainer'])
  } finally {
    m.unmount()
  }
})

it('keeps the last readings but says so when a refresh fails', async () => {
  const available = {
    status: 'available', target: { scope: 'workload', kind: 'Deployment', namespace: 'ml', name: 'trainer' }, schema: 'openmetrics',
    evaluatedAt: 1_700_000_000, observedPhysicalDeviceCount: 1, pods: 1,
    devices: [{
      node: 'n1', gpu: '0', sharing: 'exclusive', readingScope: 'pod', provenance: 'uid_verified',
      pod: { namespace: 'ml', name: 'trainer-0', uid: 'u' }, computePercent: 41, computeMetricFamily: 'gr_engine_util_ratio',
      lastSampleTimestamp: 1_700_000_000, sampleAgeSeconds: 5, fresh: true, sampleCount: 1,
    }],
  }
  let fail = false
  const m = await mount('supported', gpuDeployment, () => (fail ? json({ error: 'upstream proxy error' }, 502) : json(available)))
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('41%'))
    expect(m.host.textContent).not.toContain('Last refresh failed')
    fail = true
    await act(async () => { await m.client.refetchQueries({ queryKey: ['gpu-telemetry'] }) })
    await vi.waitFor(() => expect(m.host.textContent).toContain('Last refresh failed: upstream proxy error'))
    expect(m.host.textContent).toContain('41%')
  } finally {
    m.unmount()
  }
})

const availableBody = (sampleAgeSeconds = 5) => ({
  status: 'available', target: { scope: 'workload', kind: 'Deployment', namespace: 'ml', name: 'trainer' }, schema: 'openmetrics',
  evaluatedAt: 1_700_000_000, observedPhysicalDeviceCount: 1, pods: 1,
  devices: [{
    node: 'n1', gpu: '0', sharing: 'exclusive', readingScope: 'pod', provenance: 'uid_verified',
    pod: { namespace: 'ml', name: 'trainer-0', uid: 'u' }, computePercent: 41, computeMetricFamily: 'gr_engine_util_ratio',
    lastSampleTimestamp: 1_700_000_000, sampleAgeSeconds, fresh: true, sampleCount: 1,
  }],
})
const queryFailedBody = {
  status: 'query_failed', reason: 'Prometheus query timed out', error: 'Prometheus query timed out',
  target: { scope: 'workload', kind: 'Deployment', namespace: 'ml', name: 'trainer' }, schema: 'none',
  evaluatedAt: 1_700_000_030, devices: [],
}

it.each([200, 502])('a query_failed answer (HTTP %i) keeps the last readings under the refresh notice', async (status) => {
  let fail = false
  const m = await mount('supported', gpuDeployment, () => (fail ? json(queryFailedBody, status) : json(availableBody())))
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('41%'))
    fail = true
    await act(async () => { await m.client.refetchQueries({ queryKey: ['gpu-telemetry'] }) })
    await vi.waitFor(() => expect(m.host.textContent).toContain('Last refresh failed: Prometheus query timed out'))
    expect(m.host.textContent).toContain('41%')
  } finally {
    m.unmount()
  }
})

it('a query_failed first answer names the failure', async () => {
  const m = await mount('supported', gpuDeployment, () => json(queryFailedBody))
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('GPU activity unavailable'), { timeout: 3000 })
    expect(m.host.textContent).toContain('Prometheus query timed out')
  } finally {
    m.unmount()
  }
})

it('a fresh reading turns stale as time passes without a new answer', async () => {
  vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'] })
  let answered = false
  // Later polls never answer, as when the tab is offline.
  const m = await mount('supported', gpuDeployment, () => {
    if (answered) return new Promise<Response>(() => {}) as unknown as Response
    answered = true
    return json(availableBody(280))
  })
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('41%'))
    expect(m.host.textContent).not.toContain('stale')
    await act(async () => { vi.advanceTimersByTime(60_000) })
    expect(m.host.textContent).toContain('stale · 5m ago')
    expect(m.host.textContent).toContain('41%')
  } finally {
    vi.useRealTimers()
    m.unmount()
  }
})

it('renders exactly the returned MIG slices across refreshes', async () => {
  const slice = (gpu: string, ci: string) => ({
    node: 'n1', gpu, uuid: `GPU-${gpu}`, migInstanceId: '1', migComputeInstanceId: ci, migProfile: '1g.5gb',
    sharing: 'mig', readingScope: 'device', provenance: 'device_only', computePercent: 10,
    lastSampleTimestamp: 1_700_000_000, sampleAgeSeconds: 5, fresh: true, sampleCount: 1,
  })
  const body = (devices: unknown[]) => ({
    status: 'available', target: { scope: 'workload', kind: 'Deployment', namespace: 'ml', name: 'trainer' }, schema: 'openmetrics',
    evaluatedAt: 1_700_000_000, observedPhysicalDeviceCount: 1, pods: 1, devices,
  })
  let devices = [slice('1', '0'), slice('1', '1')]
  const m = await mount('supported', gpuDeployment, () => json(body(devices)))
  const rows = () => m.host.querySelectorAll('[data-reading-scope="device"]').length
  try {
    await vi.waitFor(() => expect(rows()).toBe(2))
    devices = [slice('0', '0'), slice('1', '0'), slice('1', '1')]
    await act(async () => { await m.client.refetchQueries({ queryKey: ['gpu-telemetry'] }) })
    await vi.waitFor(() => expect(rows()).toBe(3))
    devices = [slice('1', '1')]
    await act(async () => { await m.client.refetchQueries({ queryKey: ['gpu-telemetry'] }) })
    await vi.waitFor(() => expect(rows()).toBe(1))
  } finally {
    m.unmount()
  }
})

it('WorkloadGPUTelemetry neither fetches nor renders GPU activity when gpus feature is disabled', async () => {
  const m = await mount('supported', gpuDeployment, () => json(availableBody()), ['gpus'])
  try {
    await vi.waitFor(() => expect(m.requests.some((p) => p.endsWith('/capabilities'))).toBe(true))
    await act(async () => { await new Promise((r) => setTimeout(r, 20)) })
    expect(m.telemetryRequests()).toEqual([])
    expect(m.host.textContent).toBe('')
  } finally {
    m.unmount()
  }
})

it('NodeRenderer fetches GPU telemetry when enabled, and neither fetches nor renders when gpus feature is disabled', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  setApiBase('/c/review/api')
  const gpuNode = {
    metadata: { name: 'gpu-node-1', uid: 'uid-gpu-node-1', labels: {} },
    spec: {},
    status: {
      nodeInfo: {},
      capacity: { cpu: '96', memory: '1100Gi', pods: '110', 'nvidia.com/gpu': '8' },
      allocatable: { cpu: '96', memory: '1100Gi', pods: '110', 'nvidia.com/gpu': '8' },
      conditions: [],
    },
  }
  const mountNode = async (disabledFeatures?: DisabledFeature[]) => {
    const requests: string[] = []
    vi.stubGlobal('fetch', vi.fn(async (input: string) => {
      const url = new URL(input, 'http://localhost')
      requests.push(url.pathname)
      if (url.pathname.endsWith('/capabilities')) return json({ features: { gpuTelemetry: true } })
      if (url.pathname.endsWith('/version')) return json({ currentVersion: 'v1.20.0' })
      if (url.pathname.includes('/prometheus/gpu/')) return json(availableBody())
      return json({})
    }))
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const host = document.createElement('div')
    const root = createRoot(host)
    await act(async () => {
      root.render(
        <MemoryRouter>
          <NavCustomizationProvider value={disabledFeatures ? { disabledFeatures } : undefined}>
            <QueryClientProvider client={client}>
              <NodeRenderer data={gpuNode} />
            </QueryClientProvider>
          </NavCustomizationProvider>
        </MemoryRouter>,
      )
    })
    return {
      host,
      requests,
      unmount: () => { act(() => root.unmount()); client.clear() },
    }
  }

  // Control: when gpus is enabled, the same GPU node fixture fetches telemetry and renders GPU activity.
  const enabledMount = await mountNode()
  try {
    await vi.waitFor(() =>
      expect(enabledMount.requests).toContain('/c/review/api/prometheus/gpu/nodes/gpu-node-1'),
    )
    expect(enabledMount.host.textContent).toContain('GPU activity')
  } finally {
    enabledMount.unmount()
  }

  // Disabled: when gpus is in disabledFeatures, zero telemetry fetch and no empty GPU activity strip.
  const disabledMount = await mountNode(['gpus'])
  try {
    await vi.waitFor(() => expect(disabledMount.requests.some((p) => p.endsWith('/capabilities'))).toBe(true))
    await act(async () => { await new Promise((r) => setTimeout(r, 20)) })
    expect(disabledMount.requests.filter((p) => p.includes('/prometheus/gpu/'))).toEqual([])
    expect(disabledMount.host.textContent).not.toContain('GPU activity')
  } finally {
    disabledMount.unmount()
  }
})
