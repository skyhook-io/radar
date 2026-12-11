// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { CapacityCard } from './CapacityCard'
import { advisoryFixture } from '../gpus/advisory.fixture'

vi.mock('../../contexts/CapabilitiesContext', () => ({
  useCapabilitiesContext: () => ({ karpenter: { state: 'not_detected' } }),
}))

afterEach(() => {
  vi.unstubAllGlobals()
})

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

function gpuOverview(gpu: string | null) {
  return {
    schemaVersion: 'v1alpha1', generatedAt: '2026-12-11T00:00:00Z', clusterContext: { contextName: 'test' },
    provider: { type: 'none', controllerMode: 'none', apiVersionsByKind: {}, nodeClassKinds: [], features: {} },
    coverage: {}, state: 'not_detected',
    summary: {
      actions: [], nodeCount: 2, pendingPodCount: 0, managers: [],
      ...(gpu ? { clusterScheduling: { allocatable: { resources: { cpu: '64', [gpu]: '8' }, certainty: 'exact', granularity: 'aggregate_not_binpacked', asOf: '2026-12-11T00:00:00Z', sources: [] } } } : {}),
    },
    pools: [], poolsTruncated: false, groups: [], orphanAutoscalerGroups: [], orphanAutoscalerGroupsMeta: { total: 0, returned: 0, truncated: false },
  }
}

async function mount(opts: { features: Record<string, boolean>; gpuAdvisory: boolean; advisory?: () => Response; discovered?: boolean; nodeInventory?: boolean; onNavigateToGPUs?: () => void }) {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const requests: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const url = new URL(input, 'http://localhost')
    requests.push(url.pathname)
    if (url.pathname.endsWith('/capabilities')) return json({ gpuAdvisory: opts.gpuAdvisory, features: { gpuWorkspace: true, ...opts.features } })
    if (url.pathname.endsWith('/version')) return json({ currentVersion: 'v1.20.0' })
    if (url.pathname.endsWith('/capacity')) return json(gpuOverview(opts.nodeInventory === false ? null : 'nvidia.com/gpu'))
    if (url.pathname.endsWith('/gpus/workspace')) return json({ context: 'test', discovered: opts.discovered ?? true })
    if (url.pathname.endsWith('/gpus/advisories')) return opts.advisory ? opts.advisory() : json(advisoryFixture())
    return json({})
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const host = document.createElement('div')
  const root = createRoot(host)
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <CapacityCard onNavigate={() => {}} onNavigateToGPUs={opts.onNavigateToGPUs ?? (() => {})} />
      </QueryClientProvider>,
    )
  })
  const unmount = () => { act(() => root.unmount()); client.clear() }
  return { host, requests, unmount, client }
}

const settle = () => act(async () => { await new Promise((r) => setTimeout(r, 20)) })

it('keeps the card for compute-quiet GPUs a caller sees without Node inventory', async () => {
  const m = await mount({ features: { gpuAdvisoryFleet: true }, gpuAdvisory: true, nodeInventory: false })
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('2 GPUs compute-quiet for 24h'))
  } finally {
    m.unmount()
  }
})

it('names compute-quiet GPUs and opens /gpus when the advisory is on', async () => {
  const onNavigateToGPUs = vi.fn()
  const m = await mount({ features: { gpuAdvisoryFleet: true, gpuWorkspace: true }, gpuAdvisory: true, onNavigateToGPUs })
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('2 GPUs compute-quiet for 24h'))
    const line = m.host.querySelector<HTMLButtonElement>('[data-gpu-advisory-line]')
    act(() => line?.click())
    expect(onNavigateToGPUs).toHaveBeenCalledTimes(1)
  } finally {
    m.unmount()
  }
})

it('hedges the count when Pod coverage is partial', async () => {
  const m = await mount({ features: { gpuAdvisoryFleet: true }, gpuAdvisory: true, advisory: () => json(advisoryFixture({ lowerBound: true })) })
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('≥2 GPUs compute-quiet for 24h'))
  } finally {
    m.unmount()
  }
})

it('shows no line when no GPU is compute-quiet', async () => {
  const m = await mount({ features: { gpuAdvisoryFleet: true }, gpuAdvisory: true, advisory: () => json(advisoryFixture({ computeQuietGpus: 0, rows: [] })) })
  try {
    await vi.waitFor(() => expect(m.requests.some((p) => p.endsWith('/gpus/advisories'))).toBe(true))
    await settle()
    expect(m.host.textContent).not.toContain('compute-quiet')
  } finally {
    m.unmount()
  }
})

it.each([
  ['the operator toggle is off', { gpuAdvisoryFleet: true }, false],
  ['the Radar predates the fleet read', {}, true],
])('makes no advisory request when %s', async (_name, features, gpuAdvisory) => {
  const m = await mount({ features, gpuAdvisory })
  try {
    await vi.waitFor(() => expect(m.requests.some((p) => p.endsWith('/capabilities'))).toBe(true))
    await settle()
    expect(m.requests.filter((p) => p.endsWith('/gpus/advisories'))).toEqual([])
    expect(m.host.textContent).not.toContain('compute-quiet')
  } finally {
    m.unmount()
  }
})

it('withholds the count once a refresh fails', async () => {
  let fail = false
  const m = await mount({ features: { gpuAdvisoryFleet: true }, gpuAdvisory: true, advisory: () => (fail ? json({ error: 'upstream proxy error' }, 502) : json(advisoryFixture())) })
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('2 GPUs compute-quiet for 24h'))
    fail = true
    await act(async () => { await m.client.refetchQueries({ queryKey: ['gpus', 'advisories'] }) })
    await vi.waitFor(() => expect(m.host.textContent).not.toContain('compute-quiet'), { timeout: 3000 })
  } finally {
    m.unmount()
  }
})

it('withholds the count when the operator turns the advisory off', async () => {
  const m = await mount({ features: { gpuAdvisoryFleet: true }, gpuAdvisory: true })
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('2 GPUs compute-quiet for 24h'))
    m.client.setQueryData(['capabilities'], { gpuAdvisory: false, features: { gpuWorkspace: true, gpuAdvisoryFleet: true } })
    await vi.waitFor(() => expect(m.host.textContent).not.toContain('compute-quiet'))
  } finally {
    m.unmount()
  }
})

it('makes no advisory request on a cluster without GPUs', async () => {
  const m = await mount({ features: { gpuAdvisoryFleet: true }, gpuAdvisory: true, discovered: false })
  try {
    await vi.waitFor(() => expect(m.requests.some((p) => p.endsWith('/gpus/workspace'))).toBe(true))
    await settle()
    expect(m.requests.filter((p) => p.endsWith('/gpus/advisories'))).toEqual([])
  } finally {
    m.unmount()
  }
})
