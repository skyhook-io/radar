// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, expect, it, vi } from 'vitest'
import { IdleGPUCostCard } from './IdleGPUCostCard'
import { advisoryFixture, idleGPUsFixture } from '../gpus/advisory.fixture'

afterEach(() => {
  vi.unstubAllGlobals()
})

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

async function mount(opts: { features?: Record<string, boolean>; gpuAdvisory?: boolean; advisory?: unknown; discovered?: boolean }) {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  const requests: string[] = []
  vi.stubGlobal('fetch', vi.fn(async (input: string) => {
    const url = new URL(input, 'http://localhost')
    requests.push(url.pathname)
    if (url.pathname.endsWith('/capabilities')) {
      return json({ gpuAdvisory: opts.gpuAdvisory ?? true, features: { gpuWorkspace: true, gpuAdvisoryFleet: true, gpuIdleCost: true, ...opts.features } })
    }
    if (url.pathname.endsWith('/version')) return json({ currentVersion: 'v1.20.0' })
    if (url.pathname.endsWith('/gpus/workspace')) return json({ context: 'test', discovered: opts.discovered ?? true })
    // The advisory never carries prices; idleGpus is served by the cost route.
    const { idleGpus, ...advisory } = (opts.advisory ?? advisoryFixture({ idleGpus: idleGPUsFixture() })) as { idleGpus?: unknown }
    if (url.pathname.endsWith('/gpus/advisories')) return json(advisory)
    if (url.pathname.endsWith('/opencost/gpu-idle-prices')) return idleGpus ? json({ idleGpus, rows: [] }) : json({ error: 'failed' }, 500)
    return json({})
  }))
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const host = document.createElement('div')
  const root = createRoot(host)
  await act(async () => {
    root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <IdleGPUCostCard />
        </MemoryRouter>
      </QueryClientProvider>,
    )
  })
  const unmount = () => { act(() => root.unmount()); client.clear() }
  return { host, requests, unmount }
}

const settle = () => act(async () => { await new Promise((r) => setTimeout(r, 30)) })

const hint = (host: HTMLElement) => host.querySelector('[data-idle-gpus-hint]')?.getAttribute('aria-label') ?? ''

it('shows the count, hourly and estimated monthly price on one line with the caveats in a hint', async () => {
  const m = await mount({})
  try {
    await vi.waitFor(() => expect(m.host.querySelector('[data-idle-gpus="priced"]')).not.toBeNull())
    const t = m.host.textContent ?? ''
    expect(t).toContain('Compute-quiet GPUs (24h)')
    expect(t).not.toMatch(/idle/i)
    expect(t).toContain('2 GPUs')
    expect(t).toContain('$5.00/hr (≈ $3.7k/mo) for 2 of 2 priced')
    expect(t).not.toContain('Judged')
    expect(hint(m.host)).toContain('Judged 3 of 7 GPUs')
    expect(hint(m.host)).toContain("node's OpenCost per-GPU rate")
    expect(hint(m.host)).toContain('not savings')
    expect(hint(m.host)).toContain('stay compute-quiet all month')
    expect(t).toContain('View GPUs')
  } finally {
    m.unmount()
  }
})

it('labels a partly priced total as covering n of m GPUs and says why the rest have none', async () => {
  const m = await mount({ advisory: advisoryFixture({ idleGpus: idleGPUsFixture({ pricedGpus: 1, pricedHourlySubtotal: 2.5, withheldByReason: { no_price: 1 } }) }) })
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('for 1 of 2 priced'))
    expect(hint(m.host)).toContain('Withheld: no OpenCost GPU price for its node')
  } finally {
    m.unmount()
  }
})

it('names the withheld reason when no GPU is priced', async () => {
  const m = await mount({ advisory: advisoryFixture({ idleGpus: idleGPUsFixture({ pricedGpus: 0, pricedHourlySubtotal: null, withheldByReason: { cost_source_unsupported: 2 } }) }) })
  try {
    await vi.waitFor(() => expect(m.host.querySelector('[data-idle-gpus="withheld"]')).not.toBeNull())
    expect(m.host.textContent).toContain('Price withheld: priced from OpenCost metrics only, not Kubecost')
    expect(m.host.textContent).not.toContain('$')
  } finally {
    m.unmount()
  }
})

it('keeps the count and judged GPUs when the cluster has no cost source, withholding only the price', async () => {
  const m = await mount({ advisory: advisoryFixture({ idleGpus: idleGPUsFixture({ pricedGpus: 0, pricedHourlySubtotal: null, withheldByReason: { cost_unavailable: 2 } }) }) })
  try {
    await vi.waitFor(() => expect(m.host.querySelector('[data-idle-gpus="withheld"]')).not.toBeNull())
    const t = m.host.textContent ?? ''
    expect(t).toContain('2 GPUs')
    expect(t).toContain('Price withheld: cost source unavailable')
    expect(hint(m.host)).toContain('Judged 3 of 7 GPUs')
    expect(hint(m.host)).not.toContain('monthly')
    expect(t).not.toContain('$')
  } finally {
    m.unmount()
  }
})

it('shows the line with a hint to turn on the advisory while it is off, without reading it', async () => {
  const m = await mount({ gpuAdvisory: false })
  try {
    await vi.waitFor(() => expect(m.host.querySelector('[data-idle-gpus="advisory-off"]')).not.toBeNull())
    expect(m.host.textContent).toContain('Compute-quiet GPUs (24h)')
    expect(m.host.textContent).toContain('RADAR_GPU_ADVISORY=on')
    expect(m.host.querySelector('a')?.getAttribute('href')).toContain('docs/gpu-telemetry.md#efficiency-advisory')
    await settle()
    expect(m.requests).not.toContain('/api/gpus/advisories')
  } finally {
    m.unmount()
  }
})

it('tells a Radar without pricing apart from withheld prices', async () => {
  // An intermediate Radar: the fleet advisory without gpuIdleCost or idleGpus.
  const m = await mount({ features: { gpuIdleCost: false }, advisory: advisoryFixture() })
  try {
    await vi.waitFor(() => expect(m.host.querySelector('[data-idle-gpus="no-pricing"]')).not.toBeNull())
    expect(m.host.textContent).toContain('2 GPUs')
    expect(m.host.textContent).toContain('Hourly prices need a newer Radar.')
    expect(m.host.textContent).not.toContain('withheld')
    await settle()
    expect(m.requests).not.toContain('/api/opencost/gpu-idle-prices')
  } finally {
    m.unmount()
  }
})

it('says none was compute-quiet only among the GPUs it judged', async () => {
  const m = await mount({ advisory: advisoryFixture({ computeQuietGpus: 0, rows: [], idleGpus: idleGPUsFixture({ quietGpus: 0, pricedGpus: 0, pricedHourlySubtotal: null }) }) })
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('None of 3 judged GPUs (of 7) was compute-quiet for 24h.'))
  } finally {
    m.unmount()
  }
})

it('does not read zero as none quiet when nothing was judged yet', async () => {
  const m = await mount({ advisory: advisoryFixture({ computeQuietGpus: 0, rows: [], coverage: { judged: 0, total: 7 } }) })
  try {
    await vi.waitFor(() => expect(m.host.textContent).toContain('No GPU has been judged yet.'))
    expect(m.host.textContent).not.toContain('None of')
  } finally {
    m.unmount()
  }
})

it.each([
  ['the cluster has no GPUs', { discovered: false }],
  ['the Radar predates the fleet advisory', { features: { gpuAdvisoryFleet: false, gpuIdleCost: false } }],
])('renders nothing when %s', async (_name, opts) => {
  const m = await mount(opts)
  try {
    await settle()
    await settle()
    expect(m.host.querySelector('[data-idle-gpus-card]')).toBeNull()
    expect(m.requests).not.toContain('/api/gpus/advisories')
  } finally {
    m.unmount()
  }
})
