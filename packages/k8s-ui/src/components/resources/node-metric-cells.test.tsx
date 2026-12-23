import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import type { NodePodSumCoverage, TopNodeMetrics } from '../../types'
import { NodePodsCell, NodeRequestedCell, NodeUsageCell, nodePodsSortValue, nodeRequestedLabel, nodeRequestedSortValue, nodeRequestsMark, nodeUsageLabel, nodeUsageSortValue, readNode, type NodeMetricsState } from './node-metric-cells'

const metrics: TopNodeMetrics = { name: 'n1', cpu: 1e9, memory: 1, podCount: 12, cpuRequest: 3e9, memoryRequest: 1, cpuAllocatable: 4e9, memoryAllocatable: 4 }
const sums = (certainty: NodePodSumCoverage['certainty']): NodePodSumCoverage => ({
  certainty,
  podCoverage: certainty === 'exact'
    ? { status: 'complete', scope: { type: 'all_namespaces' }, read: { type: 'all_namespaces' }, gaps: [] }
    : certainty === 'lower_bound'
      ? { status: 'complete', scope: { type: 'namespaces' }, narrowedBy: ['user_access'], read: { type: 'namespaces', namespaces: { count: 4 } }, gaps: [] }
      : { status: 'partial', scope: { type: 'all_namespaces' }, gaps: [{ code: 'user_forbidden' }] },
})
const exact: NodeMetricsState = { sums: sums('exact') }
const partial: NodeMetricsState = { sums: sums('lower_bound') }
const unknown: NodeMetricsState = { sums: sums('unknown') }
const olderRadar: NodeMetricsState = {}
const notLoaded: NodeMetricsState = { failure: 'Not loaded.' }
const overLimit: NodeMetricsState = { sums: { certainty: 'unknown', podCoverage: { status: 'partial', scope: { type: 'all_namespaces' }, gaps: [{ code: 'list_too_large' }] } } }
const format = (n: number) => `${Math.round(n / 1e6)}m`
const read = (m: TopNodeMetrics | undefined, state: NodeMetricsState) => readNode(m, 'cpu', state)
const usage = (m: TopNodeMetrics | undefined, state: NodeMetricsState) => renderToStaticMarkup(<NodeUsageCell label="CPU" reading={read(m, state)} format={format} />)
const requested = (m: TopNodeMetrics | undefined, state: NodeMetricsState) => renderToStaticMarkup(<NodeRequestedCell label="CPU" reading={read(m, state)} format={format} />)
const pods = (podCount: number | undefined, state: NodeMetricsState) => renderToStaticMarkup(<NodePodsCell metrics={{ ...metrics, podCount }} max={110} state={state} />)
const withoutPods: TopNodeMetrics = { ...metrics, podCount: undefined, cpuRequest: undefined, memoryRequest: undefined }

it('shows a node just short of full as 99.9%, never as 100%', () => {
  expect(requested({ ...metrics, cpuRequest: 3.999e9 }, exact)).toContain('99.9%')
  expect(requested({ ...metrics, cpuRequest: 3.98e9 }, exact)).toContain('99.5%')
  expect(requested({ ...metrics, cpuRequest: 4e9 }, exact)).toContain('>100%<')
})

describe('nodeRequestsMark', () => {
  it('says why requests are partial, unknown or old, and nothing otherwise', () => {
    expect(nodeRequestsMark(exact, true)).toBeUndefined()
    expect(nodeRequestsMark({}, false)).toBeUndefined()
    expect(nodeRequestsMark(partial, true)).toEqual({ certainty: 'lower_bound', title: 'These figures are incomplete. Requests and Pod counts cover only the 4 namespaces you can read.' })
    expect(nodeRequestsMark(unknown, true)).toEqual({ certainty: 'unknown', title: expect.stringContaining('permissions') })
    expect(nodeRequestsMark({ ...exact, failure: 'Last refresh failed.' }, true)).toEqual({ certainty: 'unknown', title: 'Last refresh failed.' })
    expect(nodeRequestsMark({ ...partial, failure: 'Last refresh failed.' }, true)).toEqual({ certainty: 'unknown', title: 'Last refresh failed. Requests and Pod counts cover only the 4 namespaces you can read.' })
    expect(nodeRequestsMark({ failure: 'Last refresh failed.' }, true)).toEqual({ certainty: 'unknown', title: expect.stringMatching(/^Last refresh failed\. This cluster's Radar is too old /) })
    expect(nodeRequestsMark({ failure: 'Radar could not load node metrics.' }, false)).toEqual({ certainty: 'unknown', title: 'Radar could not load node metrics.' })
  })
})

it('does not blame the user alone when Radar collects fewer namespaces than they can read', () => {
  const both: NodeMetricsState = { sums: { ...partial.sums!, podCoverage: { ...partial.sums!.podCoverage, narrowedBy: ['user_access', 'namespace_collection'] } } }
  expect(nodeRequestsMark(both, true)?.title).toBe('These figures are incomplete. Requests and Pod counts cover only the 4 namespaces that you can read and Radar collects.')
})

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

  it('gives the keyboard and screen readers what the tooltip says', () => {
    expect(usage(metrics, exact)).toMatch(/tabindex="0" role="note" aria-label="CPU used: 1000m \(25%\)\. Requested by Pods: 3000m \(75%\)\. Allocatable: 4000m\."/)
    expect(usage({ ...withoutPods, cpu: 0 }, unknown)).toMatch(/aria-label="CPU used: Unavailable\. Requested by Pods: Unavailable\. .*No usage reading from metrics-server\. .*permissions/)
    expect(requested(metrics, exact)).toContain('aria-label="CPU: 75%, 3000m requested of 4000m allocatable"')
  })

  it('names the reason when the list did not load', () => {
    expect(usage(undefined, notLoaded)).toContain('Not loaded.')
  })

  it('sorts by share of allocatable, with no usage sample or no allocatable below a small share', () => {
    const order = (m: TopNodeMetrics | undefined) => nodeUsageSortValue(read(m, exact))
    const smallAndFull = { ...metrics, cpu: 9e8, cpuAllocatable: 1e9 }
    expect(order(smallAndFull)).toBeGreaterThan(order(metrics))
    for (const m of [{ ...metrics, cpu: 0 }, { ...metrics, cpuAllocatable: 0 }, undefined]) {
      expect(order(m)).toBeLessThan(order({ ...metrics, cpu: 1 }))
      expect(order(m)).toBeLessThan(0)
    }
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
    expect(readNode({ ...metrics, memoryRequest: 512 * 1024 + 9 }, 'memory', partial).requested).toMatchObject({ shown: 512 * 1024 })
  })

  it('shows the share and amount when exact, including a real zero', () => {
    expect(requested(metrics, exact)).toContain('75%')
    expect(requested(metrics, exact)).toContain('3000m')
    expect(requested({ ...metrics, cpuRequest: 0 }, exact)).toContain('0%')
  })

  it('shows a lower bound without a share', () => {
    expect(requested(metrics, partial)).toContain('at least 3000m')
    expect(requested(metrics, partial)).not.toContain('75%')
  })

  it("shows None in scope, not a bound of zero, when no readable Pod requests any", () => {
    const none = { ...metrics, cpuRequest: 0 }
    expect(requested(none, partial)).toContain('>None in scope</span>')
    expect(requested(none, partial)).toContain('Requests and Pod counts cover only the 4 namespaces you can read.')
    expect(requested(none, partial)).not.toMatch(/≥|0m/)
    expect(usage(none, partial)).not.toContain('at least')
    expect(nodeRequestedLabel(read(none, partial), format)).toEqual({ usage: 'None in scope', tag: '' })
    expect(requested(none, exact)).toContain('0%')
  })

  it('adds why the figures are old to every note', () => {
    const stale = 'Last refresh failed. Figures last loaded at 10:31.'
    for (const state of [exact, partial, unknown, olderRadar]) {
      expect(read(metrics, { ...state, failure: stale }).requested?.note).toContain(stale)
      expect(read(metrics, state).requested?.note ?? '').not.toContain(stale)
    }
    expect(read(metrics, { ...partial, failure: stale }).requested?.note).toContain('Requests and Pod counts cover only the 4 namespaces you can read.')
    expect(requested(metrics, { ...exact, failure: stale })).toContain('75%')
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
    expect(pods(0, partial)).toContain('>None in scope</span>')
    expect(pods(0, partial)).not.toMatch(/≥|0 \/ 110/)
    expect(pods(0, exact)).toContain('0 / 110')
    expect(pods(undefined, unknown)).toContain('permissions')
    expect(pods(undefined, overLimit)).toContain('too many pods')
    expect(pods(undefined, partial)).not.toContain('unavailable')
    expect(pods(undefined, unknown)).not.toContain('0 / 110')
    expect(pods(12, olderRadar)).toContain('12 / 110')
  })

  it('gives only the failure as the reason for a node the last answer did not have', () => {
    const html = renderToStaticMarkup(<NodePodsCell metrics={undefined} max={110} state={{ ...partial, failure: 'Last refresh failed.' }} />)
    expect(html).toContain('Pods: unavailable. Last refresh failed.')
    expect(html).not.toContain('Requests and Pod counts cover only the 4 namespaces you can read.')
    expect(renderToStaticMarkup(<NodePodsCell metrics={undefined} max={110} state={unknown} />)).toContain('permissions')
  })

  it('sorts an unknown count below a real zero', () => {
    expect(nodePodsSortValue(withoutPods)).toBeLessThan(nodePodsSortValue({ ...metrics, podCount: 0 }))
    expect(nodePodsSortValue(undefined)).toBeLessThan(0)
  })
})
