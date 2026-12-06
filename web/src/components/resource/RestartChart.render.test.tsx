import { describe, expect, it, vi } from 'vitest'
import { renderToString } from 'react-dom/server'
import { PARTIAL_DATA_NOTE } from '@skyhook-io/k8s-ui/components/charts'

let metricsResult: { data?: unknown; isLoading?: boolean; error?: unknown } = {}

vi.mock('../../api/client', async (importActual) => ({
  ...(await importActual<typeof import('../../api/client')>()),
  usePrometheusResourceMetrics: () => metricsResult,
  usePrometheusStatus: () => ({ data: { connected: true } }),
}))

const { RestartEventLane, collectRestartBuckets, formatBucketTooltip } = await import('./RestartChart')

const empty = { resultType: 'matrix', series: [] }

/**
 * The lane is also shown on its own (the workload view), so a withheld answer
 * must say why rather than vanish like a pod that never restarted.
 */
describe('RestartEventLane — cluster scope', () => {
  it('says why the restart history is withheld instead of hiding', () => {
    metricsResult = { data: { result: empty, clusterScope: { state: 'several_clusters', note: 'This store holds several clusters.' } } }
    const html = renderToString(<RestartEventLane kind="Deployment" namespace="shop" name="api" />)
    expect(html).toContain('data-cluster-scope="several_clusters"')
    expect(html).toContain('Restart history withheld for this cluster')
    expect(html).toContain('This store holds several clusters.')
  })

  it('stays hidden when a scoped answer has no restarts', () => {
    metricsResult = { data: { result: empty, clusterScope: { state: 'scoped_verified', note: 'Matched.' } } }
    expect(renderToString(<RestartEventLane kind="Deployment" namespace="shop" name="api" />)).toBe('')
  })

  it('stays hidden when an older Radar sends no clusterScope', () => {
    metricsResult = { data: { result: empty } }
    expect(renderToString(<RestartEventLane kind="Deployment" namespace="shop" name="api" />)).toBe('')
  })
})

const restartSeries = (values: number[], labels: Record<string, string> = { pod: 'api-1' }, startSec = 1796550000, stepSec = 60) => ({
  resultType: 'matrix',
  series: [{ labels, dataPoints: values.map((value, i) => ({ timestamp: startSec + i * stepSec, value })) }],
})

/**
 * A partial answer may be missing restarts: an empty one must not read as a
 * pod that never restarted, and a count from one is only a lower bound.
 */
describe('RestartEventLane — partial answers', () => {
  it('notes an empty partial answer instead of hiding', () => {
    metricsResult = { data: { result: empty, partial: true } }
    const html = renderToString(<RestartEventLane kind="Deployment" namespace="shop" name="api" />)
    expect(html).toContain('No restarts seen in a partial answer')
    expect(html).toContain(PARTIAL_DATA_NOTE)
  })

  it('qualifies the total of a partial answer as a lower bound', () => {
    metricsResult = { data: { result: restartSeries([0, 1, 1, 3]), partial: true } }
    const html = renderToString(<RestartEventLane kind="Deployment" namespace="shop" name="api" />)
    expect(html).toContain('at least <!-- -->3<!-- --> total')
    expect(html).toContain(PARTIAL_DATA_NOTE)
  })

  it('shows an exact total for a complete answer', () => {
    metricsResult = { data: { result: restartSeries([0, 1, 1, 3]) } }
    const html = renderToString(<RestartEventLane kind="Deployment" namespace="shop" name="api" />)
    expect(html).toContain('3<!-- --> total')
    expect(html).not.toContain('at least')
    expect(html).not.toContain(PARTIAL_DATA_NOTE)
  })
})

describe('RestartEventLane — bucketing and server window', () => {
  it('groups simultaneous multi-container and multi-pod restarts into one marker per timestamp', () => {
    const start = 1796550000
    const step = 600
    const series = [
      {
        labels: { pod: 'api-1', container: 'app' },
        dataPoints: [
          { timestamp: start, value: 0 },
          { timestamp: start + step, value: 2 },
          { timestamp: start + 2 * step, value: 4 },
        ],
      },
      {
        labels: { pod: 'api-1', container: 'sidecar' },
        dataPoints: [
          { timestamp: start, value: 0 },
          { timestamp: start + step, value: 1 },
          { timestamp: start + 2 * step, value: 1 },
        ],
      },
      {
        labels: { pod: 'api-2', container: 'app' },
        dataPoints: [
          { timestamp: start, value: 0 },
          { timestamp: start + step, value: 3 },
          { timestamp: start + 2 * step, value: 3 },
        ],
      },
    ]

    const buckets = collectRestartBuckets(series)
    expect(buckets).toHaveLength(2)
    expect(buckets[0]).toEqual({
      timestamp: start + step,
      fromTimestamp: start,
      total: 6,
      entries: [
        { pod: 'api-2', container: 'app', count: 3 },
        { pod: 'api-1', container: 'app', count: 2 },
        { pod: 'api-1', container: 'sidecar', count: 1 },
      ],
    })
    expect(buckets[1]).toEqual({
      timestamp: start + 2 * step,
      fromTimestamp: start + step,
      total: 2,
      entries: [{ pod: 'api-1', container: 'app', count: 2 }],
    })
  })

  it('positions markers using server start/end window and shows workload current-pods note', () => {
    const start = 1796500000
    const end = start + 12 * 3600
    const mid = start + 6 * 3600
    metricsResult = {
      data: {
        start,
        end,
        stepSeconds: 600,
        pods: 2,
        podsTotal: 2,
        result: {
          resultType: 'matrix',
          series: [{
            labels: { pod: 'api-1', container: 'app' },
            dataPoints: [
              { timestamp: start, value: 0 },
              { timestamp: mid, value: 140 },
            ],
          }],
        },
      },
    }
    const html = renderToString(<RestartEventLane kind="Deployment" namespace="shop" name="api" range="12h" />)
    expect(html).toContain('Restarts in last <!-- -->12h')
    expect(html).toContain('140<!-- --> total')
    expect(html).toContain('current pods')
    expect(html).toContain('left:50%')
  })

  it('qualifies capped workload pods as a lower bound and notes capped empty results', () => {
    const start = 1796500000
    const end = start + 3600
    metricsResult = {
      data: {
        start,
        end,
        stepSeconds: 60,
        pods: 500,
        podsTotal: 620,
        result: restartSeries([0, 4], { pod: 'api-1', container: 'app' }, start, 60),
      },
    }
    const html = renderToString(<RestartEventLane kind="Deployment" namespace="shop" name="api" range="1h" />)
    expect(html).toContain('at least <!-- -->4<!-- --> total')
    expect(html).toContain('500 of 620 current pods')

    metricsResult = {
      data: {
        start,
        end,
        stepSeconds: 60,
        pods: 500,
        podsTotal: 620,
        result: restartSeries([0, 0], { pod: 'api-1', container: 'app' }, start, 60),
      },
    }
    const emptyCapped = renderToString(<RestartEventLane kind="Deployment" namespace="shop" name="api" range="1h" />)
    expect(emptyCapped).toContain('No restarts seen in 500 of 620 current pods')
  })

  it('widens tooltip interval honestly across a multi-step scrape gap', () => {
    const start = 1796550000
    const twoHoursLater = start + 7200
    const buckets = collectRestartBuckets([{
      labels: { pod: 'api-1', container: 'app' },
      dataPoints: [
        { timestamp: start, value: 0 },
        { timestamp: twoHoursLater, value: 5 },
      ],
    }])
    expect(buckets).toHaveLength(1)
    expect(buckets[0].fromTimestamp).toBe(start)
    const tip = formatBucketTooltip(buckets[0], start, 600, false, false)
    const expectedStart = new Date(start * 1000).toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' })
    expect(tip).toContain(expectedStart)
    expect(tip).toContain('api-1 ×5')
  })

  it('does not fabricate deltas across explicit null gaps', () => {
    const buckets = collectRestartBuckets([{
      labels: { pod: 'api-1' },
      dataPoints: [
        { timestamp: 1000, value: 1 },
        { timestamp: 1060, value: null as unknown as number },
        { timestamp: 1120, value: 5 },
        { timestamp: 1180, value: 7 },
      ],
    }])
    expect(buckets).toEqual([
      { timestamp: 1180, fromTimestamp: 1120, total: 2, entries: [{ pod: 'api-1', container: undefined, count: 2 }] },
    ])
  })
})
