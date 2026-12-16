import { describe, expect, it, vi } from 'vitest'
import { renderToString } from 'react-dom/server'
import { PARTIAL_DATA_NOTE } from '@skyhook-io/k8s-ui/components/charts'

let metricsResult: { data?: unknown; isLoading?: boolean; error?: unknown } = {}

vi.mock('../../api/client', async (importActual) => ({
  ...(await importActual<typeof import('../../api/client')>()),
  usePrometheusResourceMetrics: () => metricsResult,
  usePrometheusStatus: () => ({ data: { connected: true } }),
}))

const {
  RestartEventLane,
  collectRestartBuckets,
  formatBucketTooltip,
  shouldUseDensityStrip,
  layoutDensityBars,
  buildSparseRestartAnnotations,
} = await import('./RestartChart')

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

describe('RestartEventLane — adaptive density strip, bucketing, and server window', () => {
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

  it('positions sparse pins using server start/end window and shows affected pod count + last seen', () => {
    const start = 1796500000
    const end = start + 12 * 3600
    const mid = start + 6 * 3600
    metricsResult = {
      data: {
        start,
        end,
        stepSeconds: 600,
        pods: 4,
        podsTotal: 4,
        result: {
          resultType: 'matrix',
          series: [{
            labels: { pod: 'api-1', container: 'app' },
            dataPoints: [
              { timestamp: start, value: 0 },
              { timestamp: mid, value: 3 },
            ],
          }],
        },
      },
    }
    const html = renderToString(<RestartEventLane kind="Deployment" namespace="shop" name="api" range="12h" />)
    expect(html).toContain('data-restart-mode="pins"')
    expect(html).toContain('Restarts in last <!-- -->12h')
    expect(html).toContain('3<!-- --> total')
    expect(html).toContain('1 of 4 current pods')
    expect(html).toContain('Last seen <!-- -->6h ago')
    expect(html).toContain('left:50%')
  })

  it('switches automatically to proportional density bar strip when active buckets exceed 20', () => {
    const start = 1796500000
    const step = 600
    const end = start + 72 * step
    const pts = Array.from({ length: 73 }, (_, i) => ({ timestamp: start + i * step, value: i * 2 }))
    metricsResult = {
      data: {
        start,
        end,
        stepSeconds: step,
        result: {
          resultType: 'matrix',
          series: [{ labels: { pod: 'api-1', container: 'app' }, dataPoints: pts }],
        },
      },
    }
    const html = renderToString(<RestartEventLane kind="Pod" namespace="shop" name="api-1" range="12h" />)
    expect(html).toContain('data-restart-mode="density"')
    expect(html).toContain('144<!-- --> total')
    expect(html).toContain('Last seen <!-- -->&lt;1m ago')
    expect(html).not.toContain('rounded-full bg-amber-500')
  })

  it('switches to density strip on narrow lanes when pins collide or crowd below 14px', () => {
    const start = 1796500000
    const span = 3600
    const buckets = Array.from({ length: 12 }, (_, i) => ({
      timestamp: start + (i + 1) * 300,
      fromTimestamp: start + i * 300,
      total: 1,
      entries: [{ pod: 'api-1', count: 1 }],
    }))
    // 12 pins across 140px => ~11.6px apart -> crowded -> density strip
    expect(shouldUseDensityStrip(buckets, 140, span)).toBe(true)
    // 12 pins across 480px => 40px apart -> spacious -> pins
    expect(shouldUseDensityStrip(buckets, 480, span)).toBe(false)

    // Even 3 buckets packed into 5 minutes of a 7d window collide (< 8px) -> density strip
    const burst = [
      { timestamp: start + 60, fromTimestamp: start, total: 1, entries: [{ pod: 'api-1', count: 1 }] },
      { timestamp: start + 180, fromTimestamp: start + 60, total: 1, entries: [{ pod: 'api-1', count: 1 }] },
      { timestamp: start + 300, fromTimestamp: start + 180, total: 1, entries: [{ pod: 'api-1', count: 1 }] },
    ]
    expect(shouldUseDensityStrip(burst, 300, 7 * 86400)).toBe(true)
    // Same 3 buckets across 1h (10px, 10px -> actually 120/3600 * 300 = 10px >= 8px) -> stays pins
    expect(shouldUseDensityStrip(burst, 300, 3600)).toBe(false)
  })

  it('clamps density bars inside measured pixel width and coalesces overlapping cells', () => {
    const start = 1796500000
    const step = 7200 // 14d range => 168 steps across 300px (~1.78px/step)
    const span = 14 * 86400
    const buckets = [
      { timestamp: start + span - 2 * step, fromTimestamp: start + span - 3 * step, total: 1, entries: [{ pod: 'api-1', count: 1 }] },
      { timestamp: start + span - step, fromTimestamp: start + span - 2 * step, total: 2, entries: [{ pod: 'api-1', count: 2 }] },
      { timestamp: start + span, fromTimestamp: start + span - step, total: 3, entries: [{ pod: 'api-1', count: 3 }] },
    ]
    const bars = layoutDensityBars(buckets, start, span, step, 300)
    // All 3 tail buckets span ~3.6px total, so they coalesce without overlapping or overflowing 300px
    expect(bars.length).toBeLessThan(buckets.length)
    for (let i = 0; i < bars.length; i++) {
      const left = parseFloat(bars[i].left)
      const width = parseFloat(bars[i].width)
      expect(bars[i].left).toMatch(/px$/)
      expect(bars[i].width).toMatch(/px$/)
      expect(left).toBeGreaterThanOrEqual(0)
      expect(left + width).toBeLessThanOrEqual(300)
      if (i > 0) {
        const prevRight = parseFloat(bars[i - 1].left) + parseFloat(bars[i - 1].width)
        expect(left).toBeGreaterThanOrEqual(prevRight + 1)
      }
    }
    const mergedTotal = bars.reduce((sum, b) => sum + b.bucket.total, 0)
    expect(mergedTotal).toBe(6)
    expect(bars[0].bucket.fromTimestamp).toBe(start + span - 3 * step)
    expect(bars[bars.length - 1].bucket.timestamp).toBe(start + span)
  })

  it('emits sparse chart overlay annotations only for fine-step, sparse Pod restarts', () => {
    const start = 1796500000
    const sparse = buildSparseRestartAnnotations({
      kind: 'Pod',
      namespace: 'shop',
      name: 'api-1',
      category: 'restarts',
      unit: 'count',
      range: '30m',
      start,
      end: start + 1800,
      stepSeconds: 30,
      result: restartSeries([0, 1, 1, 3], { pod: 'api-1', container: 'app' }, start, 30),
    })
    expect(sparse).toHaveLength(2)
    expect(sparse[0].kind).toBe('restart')
    expect(sparse[1].label).toContain('×2')

    // Coarse step (10m) is too imprecise for waveform overlay -> empty
    const coarse = buildSparseRestartAnnotations({
      kind: 'Pod',
      namespace: 'shop',
      name: 'api-1',
      category: 'restarts',
      unit: 'count',
      range: '12h',
      start,
      end: start + 12 * 3600,
      stepSeconds: 600,
      result: restartSeries([0, 1, 2], { pod: 'api-1', container: 'app' }, start, 600),
    })
    expect(coarse).toEqual([])

    // >8 buckets on 1h (e.g. steady 5m crashloop = 12 buckets) stays in lane only -> empty
    const dense1h = buildSparseRestartAnnotations({
      kind: 'Pod',
      namespace: 'shop',
      name: 'api-1',
      category: 'restarts',
      unit: 'count',
      range: '1h',
      start,
      end: start + 3600,
      stepSeconds: 60,
      result: restartSeries(Array.from({ length: 13 }, (_, i) => i), { pod: 'api-1', container: 'app' }, start, 300),
    })
    expect(dense1h).toEqual([])

    // Buckets spanning a multi-step scrape gap (> 120s) or containing ANY synthetic
    // young-pod baseline anchor (even alongside another container's real delta at
    // the same timestamp) are omitted from chart overlays; genuine <= 120s step
    // observations remain eligible with container detail separated.
    const mixedGap = buildSparseRestartAnnotations({
      kind: 'Pod',
      namespace: 'shop',
      name: 'api-1',
      category: 'restarts',
      unit: 'count',
      range: '1h',
      start,
      end: start + 3600,
      stepSeconds: 60,
      result: {
        resultType: 'matrix',
        series: [{
          labels: { pod: 'api-1', container: 'very-long-sidecar-container-name' },
          dataPoints: [
            { timestamp: start + 59, value: 0 },
            { timestamp: start + 60, value: 1 }, // synthetic anchor (1s span) -> omitted
            { timestamp: start + 120, value: 2 }, // genuine 60s observation -> kept
            { timestamp: start + 2400, value: 4 }, // 38m scrape gap -> omitted
          ],
        }, {
          labels: { pod: 'api-1', container: 'app' },
          dataPoints: [
            { timestamp: start, value: 0 },
            { timestamp: start + 60, value: 1 }, // real 60s delta at same ts as sidecar's synthetic anchor -> bucket still omitted!
          ],
        }],
      },
    })
    expect(mixedGap).toHaveLength(1)
    expect(mixedGap[0].timestamp).toBe(start + 120)
    expect(mixedGap[0].label).toContain('×1')
    expect(mixedGap[0].detail).toBe('very-long-sidecar-container-name')
  })

  it('qualifies capped and partial workload pods as lower bounds and notes capped empty results', () => {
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
    expect(html).toContain('1 of 500 queried (620 total) current pods')

    metricsResult = {
      data: {
        start,
        end,
        stepSeconds: 60,
        pods: 4,
        partial: true,
        result: restartSeries([0, 2], { pod: 'api-1', container: 'app' }, start, 60),
      },
    }
    const partialHtml = renderToString(<RestartEventLane kind="Deployment" namespace="shop" name="api" range="1h" />)
    expect(partialHtml).toContain('at least 1 of 4 current pods')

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

    // Overflowing (>5) entries include total restart count so coalesced bar heights stay readable
    const manyBucket = {
      timestamp: twoHoursLater,
      fromTimestamp: start,
      total: 14,
      entries: Array.from({ length: 7 }, (_, i) => ({ pod: `api-${i + 1}`, count: 2 })),
    }
    const overflowTip = formatBucketTooltip(manyBucket, start, 600, true, false)
    expect(overflowTip).toContain('14 restarts (')
    expect(overflowTip).toContain('+2 more')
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
