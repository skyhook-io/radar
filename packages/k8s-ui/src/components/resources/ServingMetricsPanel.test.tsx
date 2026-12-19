import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { ServingMetricsPanel, latestSeriesSample } from './ServingMetricsPanel'
import type { ServingMetricsResponse } from '../../types/serving-metrics'

function baseVLLMResponse(overrides?: Partial<ServingMetricsResponse>): ServingMetricsResponse {
  return {
    status: 'available',
    engine: 'vllm',
    target: { kind: 'Deployment', namespace: 'ml', name: 'llama-serve' },
    range: '1h',
    start: 1700000000,
    end: 1700003600,
    stepSeconds: 60,
    rateWindowSeconds: 300,
    pods: 2,
    podsTotal: 2,
    panels: {
      cacheOccupancy: {
        label: 'KV-cache occupancy',
        unit: 'percent',
        state: 'available',
        metrics: ['vllm:kv_cache_usage_perc'],
        series: [
          { labels: { agg: 'max' }, dataPoints: [{ timestamp: 1700003540, value: 84 }, { timestamp: 1700003600, value: 93.4 }] },
          { labels: { agg: 'avg' }, dataPoints: [{ timestamp: 1700003540, value: 45 }, { timestamp: 1700003600, value: 51.2 }] },
        ],
      },
      waitingQueue: {
        label: 'Waiting queue',
        unit: 'count',
        state: 'available',
        metrics: ['vllm:num_requests_waiting'],
        series: [{ labels: { metric: 'Waiting queue' }, dataPoints: [{ timestamp: 1700003600, value: 7 }] }],
      },
      ttft: {
        label: 'Time to first token',
        unit: 'seconds',
        state: 'available',
        metrics: ['vllm:time_to_first_token_seconds_bucket'],
        series: [
          { labels: { percentile: 'p50' }, dataPoints: [{ timestamp: 1700003600, value: 0.19 }] },
          { labels: { percentile: 'p95' }, dataPoints: [{ timestamp: 1700003600, value: 0.85 }] },
        ],
      },
    },
    ...overrides,
  }
}

describe('ServingMetricsPanel', () => {
  it('stays completely hidden when no serving series are detected', () => {
    const html = renderToStaticMarkup(
      <ServingMetricsPanel
        input={{
          data: {
            status: 'no_serving_series',
            engine: 'none',
            target: { kind: 'Deployment', namespace: 'web', name: 'nginx' },
            pods: 2,
            podsTotal: 2,
          },
        }}
      />,
    )
    expect(html).toBe('')
  })

  it('renders vLLM max+avg KV-cache, waiting queue, TTFT p50/p95, Current Pod names badge, and time-aligned neutral observation', () => {
    const html = renderToStaticMarkup(<ServingMetricsPanel input={{ data: baseVLLMResponse() }} />)
    expect(html).toContain('vLLM')
    expect(html).toContain('Current Pod names')
    expect(html).toContain('KV-cache occupancy')
    expect(html).toContain('93.4%')
    expect(html).toContain('avg 51.2%')
    expect(html).toContain('7 req')
    expect(html).toContain('190ms')
    expect(html).toContain('850ms')
    expect(html).toContain('Cache occupancy high alongside queued requests')
  })

  it('marks stale samples and suppresses time-misaligned cache+queue badge', () => {
    const html = renderToStaticMarkup(
      <ServingMetricsPanel
        input={{
          data: baseVLLMResponse({
            panels: {
              ...baseVLLMResponse().panels!,
              cacheOccupancy: {
                label: 'KV-cache occupancy',
                unit: 'percent',
                state: 'available',
                metrics: ['vllm:kv_cache_usage_perc'],
                series: [{ labels: { agg: 'max' }, dataPoints: [{ timestamp: 1700000000, value: 96.0 }] }], // 1h old
              },
            },
          }),
        }}
      />,
    )
    expect(html).toContain('Last sample 1h ago')
    expect(html).not.toContain('Cache occupancy high alongside queued requests')
  })

  it('renders SGLang Token cache occupancy label and No traffic state without fabricating 0ms', () => {
    const html = renderToStaticMarkup(
      <ServingMetricsPanel
        input={{
          data: baseVLLMResponse({
            engine: 'sglang',
            panels: {
              cacheOccupancy: {
                label: 'Token cache occupancy',
                unit: 'percent',
                state: 'available',
                metrics: ['sglang:token_usage'],
                series: [{ labels: { agg: 'max' }, dataPoints: [{ timestamp: 1700003600, value: 42.1 }] }],
              },
              waitingQueue: {
                label: 'Waiting queue',
                unit: 'count',
                state: 'available',
                metrics: ['sglang:num_queue_reqs'],
                series: [{ labels: { metric: 'Waiting queue' }, dataPoints: [{ timestamp: 1700003600, value: 0 }] }],
              },
              ttft: {
                label: 'Time to first token',
                unit: 'seconds',
                state: 'no_traffic',
                metrics: ['sglang:time_to_first_token_seconds_bucket'],
                series: [],
              },
            },
          }),
        }}
      />,
    )
    expect(html).toContain('SGLang')
    expect(html).toContain('Token cache occupancy')
    expect(html).not.toContain('KV-cache occupancy')
    expect(html).toContain('Observed zero requests in this window')
    expect(html).not.toContain('0ms')
  })

  it('stays silent on error and withheld scope for ordinary non-accelerator workloads, and surfaces them when showDiagnosticStates is enabled', () => {
    const withheldData = {
      status: 'scope_unprovable' as const,
      engine: 'none' as const,
      target: { kind: 'Deployment', namespace: 'ml', name: 'custom-mirror' },
      clusterScope: { state: 'several_clusters' as const, note: 'Multiple clusters share Prometheus.' },
    }
    expect(renderToStaticMarkup(<ServingMetricsPanel input={{ data: withheldData }} />)).toBe('')
    expect(renderToStaticMarkup(<ServingMetricsPanel input={{ error: 'Prometheus query timed out.' }} />)).toBe('')

    const withheldHtml = renderToStaticMarkup(
      <ServingMetricsPanel input={{ data: withheldData, showDiagnosticStates: true }} />,
    )
    expect(withheldHtml).toContain('Serving metrics withheld for this cluster')

    const errHtml = renderToStaticMarkup(
      <ServingMetricsPanel input={{ error: 'Prometheus query timed out.', showDiagnosticStates: true }} />,
    )
    expect(errHtml).toContain('Serving metrics unavailable')
    expect(errHtml).toContain('Prometheus query timed out.')
  })

  it('skips trailing null gaps when computing latestSeriesSample', () => {
    expect(
      latestSeriesSample({
        labels: {},
        dataPoints: [
          { timestamp: 100, value: 12.5 },
          { timestamp: 160, value: null },
        ],
      }),
    ).toEqual({ timestamp: 100, value: 12.5 })
    expect(latestSeriesSample({ labels: {}, dataPoints: [{ timestamp: 1, value: null }] })).toBeNull()
  })
})
