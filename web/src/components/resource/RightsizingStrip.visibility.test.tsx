import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { PrometheusRightsizing } from '../../api/client'

let connected = true
let isLoading = false
let error: Error | null = null
let data: PrometheusRightsizing | undefined

const vpaSpy = vi.fn<(...args: unknown[]) => undefined>(() => undefined)
vi.mock('../../api/podVPA', () => ({ useVPARecommendation: (...args: unknown[]) => vpaSpy(...args) }))
vi.mock('../../api/client', () => ({
  useAutoPromConnect: () => {},
  usePrometheusStatus: () => ({ data: { connected }, isLoading: false }),
  usePrometheusRightsizing: () => ({ data, isLoading, error }),
}))

const { RightsizingStrip, RightsizingPanel } = await import('./RightsizingStrip')

const baseData = (overrides: Partial<PrometheusRightsizing> = {}): PrometheusRightsizing => ({
  kind: 'Deployment',
  namespace: 'payments',
  name: 'api',
  window: '7d',
  source: 'radar',
  ownerCoverage: 'current_pods',
  replicas: 1,
  scaledToZero: false,
  sampleAvailable: false,
  rows: [
    {
      container: 'api',
      resource: 'cpu',
      fit: 'insufficient_history',
      confidence: 'low',
      sampleCount: 0,
      expectedSamples: 2016,
      coverage: 0,
      hpaManaged: false,
      hpaEvidenceAvailable: true,
      oomEvidenceAvailable: true,
    },
  ],
  reason: 'No workload usage samples are available in the last 7d.',
  ...overrides,
})

const renderStrip = () =>
  renderToStaticMarkup(
    <MemoryRouter>
      <RightsizingStrip kind="Deployment" namespace="payments" name="api" />
    </MemoryRouter>,
  )

const renderPanel = () =>
  renderToStaticMarkup(
    <MemoryRouter>
      <RightsizingPanel kind="Deployment" namespace="payments" name="api" />
    </MemoryRouter>,
  )

beforeEach(() => {
  connected = true
  isLoading = false
  error = null
  data = undefined
  vpaSpy.mockClear()
})

describe('RightsizingStrip visibility', () => {
  it('hides completely when no usage samples are available, while RightsizingPanel keeps the explanation', () => {
    data = baseData({ sampleAvailable: false })
    expect(renderStrip()).toBe('')
    expect(renderPanel()).toContain('No workload usage samples are available in the last 7d.')
  })

  it('hides completely when rows are empty or data is absent', () => {
    expect(renderStrip()).toBe('')
    data = baseData({ sampleAvailable: true, rows: [] })
    expect(renderStrip()).toBe('')
  })

  it('renders when usage samples and rows are present', () => {
    data = baseData({
      sampleAvailable: true,
      reason: undefined,
      rows: [
        {
          container: 'api',
          resource: 'cpu',
          fit: 'balanced',
          confidence: 'high',
          currentRequest: '100m',
          observed: { name: 'P95', value: 0.08, formatted: '80m' },
          sampleCount: 2016,
          expectedSamples: 2016,
          coverage: 1,
          hpaManaged: false,
          hpaEvidenceAvailable: true,
          oomEvidenceAvailable: true,
          decision: { status: 'none' },
        },
      ],
    })
    const html = renderStrip()
    expect(html).toContain('Rightsizing · Prometheus')
    expect(html).toContain('80m')
  })

  it('keeps rendering when recommendations are withheld by cluster scope', () => {
    data = baseData({
      sampleAvailable: false,
      rows: [],
      clusterScope: { state: 'several_clusters', note: 'This metrics store holds several clusters.' },
    })
    const html = renderStrip()
    expect(html).toContain('Recommendations withheld')
    expect(html).toContain('This metrics store holds several clusters.')
  })

  it('keeps rendering when the rightsizing query returns an HTTP error', () => {
    error = new Error('Access denied')
    const html = renderStrip()
    expect(html).toContain('Rightsizing unavailable — Access denied')
  })

  it('keeps rendering when HTTP 200 reports failed/partial usage queries or unreadable pod inventory', () => {
    data = baseData({
      sampleAvailable: false,
      rows: [],
      warnings: [{ code: 'owner_metrics_query_failed', message: 'partial store' }],
      reason: 'Prometheus returned partial data for the rightsizing queries, so no recommendation was made.',
    })
    expect(renderStrip()).toContain('partial data for the rightsizing queries')

    data = baseData({
      sampleAvailable: false,
      warnings: [{ code: 'cpu_query_timed_out', message: 'timeout' }],
      reason: 'The rightsizing history read timed out before complete replica measurements were available.',
    })
    expect(renderStrip()).toContain('history read timed out')

    data = baseData({
      sampleAvailable: false,
      rows: [{ ...baseData().rows[0], queryError: 'cpu_query_failed' }],
      reason: 'Prometheus rightsizing queries failed.',
    })
    expect(renderStrip()).toContain('Prometheus rightsizing queries failed.')

    data = baseData({
      sampleAvailable: false,
      rows: [{ ...baseData().rows[0], liveInventoryUnavailable: true }],
      reason: 'Radar could not read this workload’s pods.',
    })
    expect(renderStrip()).toContain('could not read this workload')

    data = baseData({
      sampleAvailable: false,
      rows: [],
      warnings: [{ code: 'pod_resize_infeasible', message: 'At least one live Pod has an infeasible or failed in-place resource resize.' }],
      reason: 'No usage samples were returned for this workload.',
    })
    const resizeHtml = renderStrip()
    expect(resizeHtml).toContain('In-place resize infeasible')
    expect(resizeHtml).toContain('infeasible or failed in-place resource resize')
    expect(resizeHtml).toContain('No usage samples were returned for this workload.')
  })

  it('ignores foreign-group workloads sharing a built-in kind name', () => {
    data = baseData({ sampleAvailable: true, reason: undefined })
    const foreignStrip = renderToStaticMarkup(
      <MemoryRouter>
        <RightsizingStrip kind="Deployment" group="example.io" namespace="payments" name="api" />
      </MemoryRouter>,
    )
    const foreignPanel = renderToStaticMarkup(
      <MemoryRouter>
        <RightsizingPanel kind="Deployment" group="example.io" namespace="payments" name="api" />
      </MemoryRouter>,
    )
    expect(foreignStrip).toBe('')
    expect(foreignPanel).toBe('')
    expect(vpaSpy).toHaveBeenNthCalledWith(1, undefined, undefined)
    expect(vpaSpy).toHaveBeenNthCalledWith(2, undefined, undefined)

    vpaSpy.mockClear()
    const builtinStrip = renderToStaticMarkup(
      <MemoryRouter>
        <RightsizingStrip kind="Deployment" group="apps" namespace="payments" name="api" />
      </MemoryRouter>,
    )
    expect(builtinStrip).not.toBe('')
    expect(vpaSpy).toHaveBeenCalledWith({ kind: 'Deployment', group: 'apps', namespace: 'payments', name: 'api' }, undefined)
  })
})
