// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, expect, it, vi } from 'vitest'
import { useGPUAdvisories, type GPUAdvisoriesResponse } from './gpus'
import { NavCustomizationProvider, type DisabledFeature } from '../context/NavCustomization'
import { advisoryFixture, idleGPUsFixture, trainerRow } from '../components/gpus/advisory.fixture'

afterEach(() => {
  vi.unstubAllGlobals()
})

const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { 'Content-Type': 'application/json' } })

const prices = {
  idleGpus: idleGPUsFixture(),
  rows: [{
    workloadId: trainerRow.workloadId,
    gpus: [
      { node: 'gpu-1', gpu: '0', uuid: 'GPU-a', idleGpuHourlyRate: 2.5, basis: 'opencost_node_gpu_hourly_cost', currency: 'USD' },
      { node: 'gpu-1', gpu: '0', uuid: 'GPU-b', idleGpuHourlyRate: null, idleGpuHourlyRateWithheld: 'no_price', basis: 'opencost_node_gpu_hourly_cost', currency: 'USD' },
    ],
  }],
}

async function mount(opts: { disabled?: DisabledFeature[]; idleCost?: boolean; prices?: boolean }) {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const requests: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const url = new URL(input, 'http://localhost')
    requests.push(url.pathname)
    if (url.pathname.endsWith('/capabilities')) {
      return json({ gpuAdvisory: true, features: { gpuWorkspace: true, gpuAdvisoryFleet: true, gpuIdleCost: opts.idleCost ?? true } })
    }
    if (url.pathname.endsWith('/version')) return json({ currentVersion: 'v1.20.0' })
    if (url.pathname.endsWith('/gpus/advisories')) return json(advisoryFixture())
    if (url.pathname.endsWith('/opencost/gpu-idle-prices')) return json(prices)
    return json({})
  }))
  const seen: { current?: GPUAdvisoriesResponse } = {}
  function Probe() {
    seen.current = useGPUAdvisories({ prices: opts.prices ?? true }).current
    return null
  }
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const root = createRoot(document.createElement('div'))
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <NavCustomizationProvider value={{ disabledFeatures: opts.disabled }}>
          <Probe />
        </NavCustomizationProvider>
      </QueryClientProvider>,
    )
  })
  const unmount = () => { act(() => root.unmount()); client.clear() }
  return { seen, requests, unmount }
}

const settle = () => act(async () => { await new Promise((r) => setTimeout(r, 30)) })

it('joins each firing GPU its price from the cost route', async () => {
  const m = await mount({})
  try {
    await vi.waitFor(() => expect(m.seen.current?.idleGpus).toBeDefined())
    const [a, b] = m.seen.current!.rows[0].gpus
    expect(a.idleGpuHourlyRate).toBe(2.5)
    expect(b.idleGpuHourlyRate).toBeNull()
    expect(b.idleGpuHourlyRateWithheld).toBe('no_price')
  } finally {
    m.unmount()
  }
})

it.each([
  ['Cost is disabled for the user', { disabled: ['cost'] as DisabledFeature[] }],
  ['the Radar does not serve prices', { idleCost: false }],
  ['the caller does not ask for prices', { prices: false }],
])('reads no price when %s', async (_name, opts) => {
  const m = await mount(opts)
  try {
    await vi.waitFor(() => expect(m.seen.current).toBeDefined())
    await settle()
    expect(m.requests).not.toContain('/api/opencost/gpu-idle-prices')
    expect(m.seen.current?.idleGpus).toBeUndefined()
    expect(m.seen.current?.rows[0].gpus[0].idleGpuHourlyRate).toBeUndefined()
  } finally {
    m.unmount()
  }
})
