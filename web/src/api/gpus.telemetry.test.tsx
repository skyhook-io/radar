// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { setApiBase } from './config'
import { WorkloadGPUTelemetry } from '../components/resource/WorkloadGPUTelemetry'
import { useNodeGPUAdvisory } from './gpus'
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
  opts: {
    caps?: Record<string, unknown>
    advisory?: () => Response
    onOpenScale?: () => void
    disabledFeatures?: DisabledFeature[]
  } = {},
) {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  setApiBase('/c/review/api')
  const requests: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const url = new URL(input, 'http://localhost')
    requests.push(url.pathname)
    if (url.pathname.endsWith('/capabilities')) return json(opts.caps ?? { features: radar === 'supported' ? { gpuTelemetry: true } : {} })
    if (url.pathname.endsWith('/advisory')) return opts.advisory ? opts.advisory() : json({}, 404)
    if (url.pathname.endsWith('/version')) return json({ currentVersion: 'v1.20.0' })
    if (url.pathname.includes('/prometheus/gpu/')) return telemetry()
    return json({})
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
  const host = document.createElement('div')
  const root = createRoot(host)
  await act(async () => {
    root.render(
      <NavCustomizationProvider value={opts.disabledFeatures ? { disabledFeatures: opts.disabledFeatures } : undefined}>
        <QueryClientProvider client={client}>
          <WorkloadGPUTelemetry kind="Deployment" namespace="ml" name="trainer" resource={resource} onOpenScale={opts.onOpenScale} />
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

const quietTelemetry = {
  status: 'available', target: { scope: 'workload', kind: 'Deployment', namespace: 'ml', name: 'trainer' }, schema: 'v4.10',
  evaluatedAt: 1_700_000_000, observedPhysicalDeviceCount: 1, pods: 1,
  devices: [{
    node: 'n1', gpu: '0', sharing: 'exclusive', readingScope: 'pod', provenance: 'uid_verified',
    pod: { namespace: 'ml', name: 'trainer-0', uid: 'u' }, computePercent: 0, computeMetricFamily: 'gr_engine_util_ratio',
    lastSampleTimestamp: 1_700_000_000, sampleAgeSeconds: 5, fresh: true, sampleCount: 1,
  }],
}
const firedAdvisory = {
  status: 'available', windowSeconds: 86400, thresholdPercent: 5, pods: 1,
  devices: [{ node: 'n1', gpu: '0', sharing: 'exclusive', pod: { namespace: 'ml', name: 'trainer-0', uid: 'u' }, computeMetricFamily: 'gr_engine_util_ratio', fire: true, p50Percent: 0, p95Percent: 0.4 }],
}
const advisoryRequests = (m: { requests: string[] }) => m.requests.filter((p) => p.endsWith('/advisory'))

it.each([
  ['a v1.24.0 Radar with the advisory gated off', { features: { gpuTelemetry: true, gpuAdvisory: true } }],
  ['a Radar that does not advertise the advisory route', { gpuAdvisory: true, features: { gpuTelemetry: true } }],
])('no advisory request when %s', async (_name, caps) => {
  const m = await mount('supported', gpuDeployment, () => json(quietTelemetry), {
    caps,
    advisory: () => json(firedAdvisory),
  })
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('trainer-0'))
    await act(async () => { await new Promise((r) => setTimeout(r, 20)) })
    expect(advisoryRequests(m)).toEqual([])
    expect(m.host.textContent).not.toContain('Efficiency advisory')
  } finally {
    m.unmount()
  }
})

it('WorkloadGPUTelemetry neither fetches nor renders GPU activity when gpus feature is disabled', async () => {
  const m = await mount('supported', gpuDeployment, () => json(availableBody()), {
    caps: { gpuAdvisory: true, features: { gpuTelemetry: true, gpuAdvisory: true } },
    advisory: () => json(firedAdvisory),
    disabledFeatures: ['gpus'],
  })
  try {
    await vi.waitFor(() => expect(m.requests.some((p) => p.endsWith('/capabilities'))).toBe(true))
    await act(async () => { await new Promise((r) => setTimeout(r, 20)) })
    expect(m.telemetryRequests()).toEqual([])
    expect(advisoryRequests(m)).toEqual([])
    expect(m.host.textContent).toBe('')
  } finally {
    m.unmount()
  }
})

it('reads and shows firing GPUs when the Radar advertises the advisory route', async () => {
  const mixedAdvisory = {
    ...firedAdvisory,
    devices: [...firedAdvisory.devices, { node: 'n1', gpu: '1', sharing: 'exclusive', pod: { namespace: 'ml', name: 'trainer-1', uid: 'u1' }, computeMetricFamily: 'gr_engine_util_ratio', fire: false, reason: 'activity_above_threshold' }],
  }
  const telemetry = { ...quietTelemetry, devices: [...quietTelemetry.devices, { ...quietTelemetry.devices[0], gpu: '1', pod: { namespace: 'ml', name: 'trainer-1', uid: 'u1' }, computePercent: 60 }] }
  const m = await mount('supported', gpuDeployment, () => json(telemetry), {
    caps: { gpuAdvisory: true, features: { gpuTelemetry: true, gpuAdvisory: true } },
    advisory: () => json(mixedAdvisory),
  })
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('Compute-quiet: GPU compute under 5% for 24h'))
    expect(advisoryRequests(m)).toEqual(['/c/review/api/prometheus/gpu/workloads/Deployment/ml/trainer/advisory'])
    expect(m.host.textContent).not.toContain('No advisory:')
  } finally {
    m.unmount()
  }
})

it.each([200, 502])('a failed advisory refresh (HTTP %i) keeps the last decision under a notice and drops the scale pointer', async (status) => {
  let fail = false
  const pointer = { ...firedAdvisory, reviewedActions: [{ action_id: 'apps/Deployment/scale', target: { namespace: 'ml', name: 'trainer' }, evidence: ['gpu_advisory:compute_quiet'] }] }
  const m = await mount('supported', gpuDeployment, () => json(quietTelemetry), {
    caps: { gpuAdvisory: true, features: { gpuTelemetry: true, gpuAdvisory: true } },
    advisory: () => (fail ? json({ ...queryFailedBody, windowSeconds: 86400, thresholdPercent: 5 }, status) : json(pointer)),
    onOpenScale: () => {},
  })
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('Scale on Overview'))
    fail = true
    await act(async () => { await m.client.refetchQueries({ queryKey: ['gpu-advisory'] }) })
    await vi.waitFor(() => expect(m.host.textContent).toContain('Last refresh failed: Prometheus query timed out'))
    expect(m.host.textContent).toContain('Compute-quiet: GPU compute under 5% for 24h')
    expect(m.host.textContent).not.toContain('Scale on Overview')
  } finally {
    m.unmount()
  }
})

function NodeAdvisoryProbe() {
  const advisory = useNodeGPUAdvisory('n1', true)
  return <span>{advisory.data?.devices.length ?? 'none'}</span>
}

it.each([
  ['an older Radar without the route', { gpuAdvisory: true, features: { gpuTelemetry: true } }, undefined, []],
  ['a v1.24.0 Radar with the advisory gated off', { features: { gpuTelemetry: true, gpuAdvisory: true } }, undefined, []],
  ['gpus feature is disabled', { gpuAdvisory: true, features: { gpuTelemetry: true, gpuAdvisory: true } }, ['gpus'] as DisabledFeature[], []],
  ['a Radar advertising the route', { gpuAdvisory: true, features: { gpuTelemetry: true, gpuAdvisory: true } }, undefined, ['/c/review/api/prometheus/gpu/nodes/n1/advisory']],
])('node advisory requests when %s', async (_name, caps, disabledFeatures, want) => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  setApiBase('/c/review/api')
  const requests: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const url = new URL(input, 'http://localhost')
    requests.push(url.pathname)
    if (url.pathname.endsWith('/capabilities')) return json(caps)
    if (url.pathname.endsWith('/version')) return json({ currentVersion: 'v1.20.0' })
    if (url.pathname.endsWith('/advisory')) return json(firedAdvisory)
    return json({})
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
  const host = document.createElement('div')
  const root = createRoot(host)
  await act(async () => {
    root.render(
      <NavCustomizationProvider value={disabledFeatures ? { disabledFeatures } : undefined}>
        <QueryClientProvider client={client}><NodeAdvisoryProbe /></QueryClientProvider>
      </NavCustomizationProvider>,
    )
  })
  try {
    await vi.waitFor(() => expect(requests.some((p) => p.endsWith('/capabilities'))).toBe(true))
    if (want.length) await vi.waitFor(() => expect(host.textContent).toBe('1'))
    else await act(async () => { await new Promise((r) => setTimeout(r, 20)) })
    expect(requests.filter((p) => p.endsWith('/advisory'))).toEqual(want)
  } finally {
    act(() => root.unmount())
    client.clear()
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
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, retryDelay: 0 } } })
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
