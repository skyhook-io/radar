// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { setApiBase } from './config'
import { WorkloadGPUTelemetry } from '../components/resource/WorkloadGPUTelemetry'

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

async function mount(radar: 'supported' | 'older', resource: unknown, telemetry: () => Response) {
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
      <QueryClientProvider client={client}>
        <WorkloadGPUTelemetry kind="Deployment" namespace="ml" name="trainer" resource={resource} />
      </QueryClientProvider>,
    )
  })
  const unmount = () => { act(() => root.unmount()); client.clear() }
  return { host, requests, unmount, telemetryRequests: () => requests.filter((p) => p.includes('/prometheus/gpu/')) }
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
    evaluatedAt: 1_700_000_000, physicalDeviceCount: 0, logicalDeviceCount: 0, devices: [],
  }
  const m = await mount('supported', gpuDeployment, () => json(body, 403))
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('GPU metrics not permitted'))
    expect(m.telemetryRequests()).toEqual(['/c/review/api/prometheus/gpu/workloads/Deployment/ml/trainer'])
  } finally {
    m.unmount()
  }
})
