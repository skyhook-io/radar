import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import type { NodePodSumCoverage, TopNodeMetrics } from '../../types'
import { NodePodsCell, NodeRequestedCell, NodeUsageCell, nodeRequestedSortValue, nodeUsageLabel, readNode, type NodeMetricsState } from './node-metric-cells'

const metrics: TopNodeMetrics = { name: 'n1', cpu: 1e9, memory: 1, podCount: 12, cpuRequest: 3e9, memoryRequest: 1, cpuAllocatable: 4e9, memoryAllocatable: 4 }
const sums = (certainty: NodePodSumCoverage['certainty']): NodePodSumCoverage => ({
  certainty,
  podCoverage: certainty === 'exact'
    ? { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] }
    : certainty === 'lower_bound'
      ? { status: 'complete', scope: { type: 'namespaces' }, narrowedBy: ['user_access'], read: { type: 'namespaces' }, gaps: [] }
      : { status: 'partial', scope: { type: 'all_namespaces' }, gaps: [{ code: 'user_forbidden' }] },
})
const exact: NodeMetricsState = { sums: sums('exact') }
const partial: NodeMetricsState = { sums: sums('lower_bound') }
const unknown: NodeMetricsState = { sums: sums('unknown') }
const olderRadar: NodeMetricsState = {}
const notLoaded: NodeMetricsState = { unavailable: 'Not loaded.' }
const overLimit: NodeMetricsState = { sums: { certainty: 'unknown', podCoverage: { status: 'partial', scope: { type: 'all_namespaces' }, gaps: [{ code: 'list_too_large' }] } } }
const format = (n: number) => `${Math.round(n / 1e6)}m`
const read = (m: TopNodeMetrics | undefined, state: NodeMetricsState) => readNode(m, 'cpu', state)
const usage = (m: TopNodeMetrics | undefined, state: NodeMetricsState) => renderToStaticMarkup(<NodeUsageCell label="CPU" reading={read(m, state)} format={format} />)
const requested = (m: TopNodeMetrics | undefined, state: NodeMetricsState) => renderToStaticMarkup(<NodeRequestedCell label="CPU" reading={read(m, state)} format={format} />)
const pods = (podCount: number | undefined, state: NodeMetricsState) => renderToStaticMarkup(<NodePodsCell metrics={{ ...metrics, podCount }} max={110} state={state} />)
const withoutPods: TopNodeMetrics = { ...metrics, podCount: undefined, cpuRequest: undefined, memoryRequest: undefined }

describe('Nodes list usage bar', () => {
  it('marks exact requests, and caps an overcommitted node at the end of the bar', () => {
    expect(usage(metrics, exact)).toContain('data-marker-percent="75"')
    expect(usage(metrics, exact)).toContain('1000m / 4000m')
    expect(usage({ ...metrics, cpuRequest: 9e9 }, exact)).toContain('data-marker-percent="100"')
  })

  it('keeps the bar and marker without a usage sample, and claims no percentage', () => {
    const html = usage({ ...metrics, cpu: 0 }, exact)
    expect(html).toContain('– / 4000m')
    expect(html).toContain('data-marker-percent="75"')
    expect(html).not.toContain('0%</span>')
  })

  it('draws no marker for a lower bound, unknown requests or an older Radar', () => {
    for (const html of [usage(metrics, partial), usage(withoutPods, unknown), usage(withoutPods, olderRadar)]) {
      expect(html).toContain('1000m / 4000m')
      expect(html).not.toContain('data-marker-percent')
    }
  })

  it('keeps usage on a node with nothing allocatable, without a share', () => {
    const html = usage({ ...metrics, cpuAllocatable: 0 }, exact)
    expect(html).toContain('1000m / 0m')
    expect(html).not.toContain('data-marker-percent')
    expect(html).not.toMatch(/undefined|NaN|Infinity|\d%<\/span>/)
    expect(nodeUsageLabel(read({ ...metrics, cpuAllocatable: 0 }, exact), format)).toEqual({ used: '1000m', total: '0m', percent: '' })
  })

  it('names the reason when the list did not load', () => {
    expect(usage(undefined, notLoaded)).toContain('Not loaded.')
  })
})

describe('usage column width', () => {
  it('measures the bar whenever the cell draws one', () => {
    expect(nodeUsageLabel(read(metrics, exact), format)).toEqual({ used: '1000m', total: '4000m', percent: '25%' })
    const noSample = { ...withoutPods, cpu: 0 }
    expect(nodeUsageLabel(read(noSample, unknown), format)).toEqual({ used: '–', total: '4000m', percent: '' })
    expect(nodeUsageLabel(read(noSample, olderRadar), format)).toBeNull()
    expect(nodeUsageLabel(read(undefined, notLoaded), format)).toBeNull()
  })
})

describe('requested column', () => {
  it('never rounds a lower bound up to a value the Pods do not reach', () => {
    const gib = (n: number) => `${(n / 1024 ** 3).toFixed(1)}Gi`
    const m = { ...metrics, memoryRequest: 1090 * 1024 ** 2 }
    const show = (state: NodeMetricsState) => renderToStaticMarkup(<NodeRequestedCell label="Memory" reading={readNode(m, 'memory', state)} format={gib} />)
    expect(show(partial)).toContain('at least 1.0Gi')
    expect(show(exact)).toContain('1.1Gi')
    expect(nodeRequestedSortValue(readNode(m, 'memory', partial))).toBe(1090 * 1024 ** 2)
  })

  it('shows the share and amount when exact, including a real zero', () => {
    expect(requested(metrics, exact)).toContain('75%')
    expect(requested(metrics, exact)).toContain('3000m')
    expect(requested({ ...metrics, cpuRequest: 0 }, exact)).toContain('0%')
  })

  it('shows a lower bound without a share', () => {
    expect(requested(metrics, partial)).toContain('at least 3000m')
    expect(requested(metrics, partial)).not.toContain('75%')
    expect(requested({ ...metrics, cpuRequest: 0 }, partial)).toContain('at least 0m')
  })

  it('never shows zero when requests are not known', () => {
    for (const [m, state, reason] of [[withoutPods, unknown, 'permissions'], [withoutPods, olderRadar, 'too old'], [withoutPods, overLimit, 'too many pods'], [undefined, notLoaded, 'Not loaded.']] as const) {
      const html = requested(m, state)
      expect(html).toContain(reason)
      expect(html).not.toMatch(/\b0(m|%)/)
    }
  })

  it('sorts exact values by share, bounds by amount, and unknown below zero', () => {
    const small = { ...metrics, cpuRequest: 1e9, cpuAllocatable: 1e9 }
    expect(nodeRequestedSortValue(read(small, exact))).toBeGreaterThan(nodeRequestedSortValue(read(metrics, exact)))
    expect(nodeRequestedSortValue(read(small, partial))).toBeLessThan(nodeRequestedSortValue(read(metrics, partial)))
    expect(nodeRequestedSortValue(read(withoutPods, unknown))).toBeLessThan(nodeRequestedSortValue(read({ ...metrics, cpuRequest: 0 }, exact)))
  })
})

describe('Pods cell', () => {
  it('shows an exact count, a bound, or the reason there is none', () => {
    expect(pods(12, exact)).toContain('12 / 110')
    expect(pods(12, partial)).toContain('at least 12')
    expect(pods(0, partial)).toContain('at least 0.')
    expect(pods(0, partial)).toContain('0 / 110')
    expect(pods(undefined, unknown)).toContain('permissions')
    expect(pods(undefined, overLimit)).toContain('too many pods')
    expect(pods(undefined, partial)).not.toContain('unavailable')
    expect(pods(undefined, unknown)).not.toContain('0 / 110')
    expect(pods(12, olderRadar)).toContain('12 / 110')
  })
})
