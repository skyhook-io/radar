// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter, useLocation } from 'react-router-dom'
import type { GPUAdvisoriesResponse, GPUAdvisoryRow } from '../../api/gpus'
import { ADVISORY_CLASS as CLASS, advisoryFixture, firingGPU, pricedGPU, trainerRow } from './advisory.fixture'
import { GPUEfficiencyGroup } from './GPUEfficiencyGroup'
import { advisoryLastKnownNote, advisoryRowPath, efficiencyLane, formatClassSplit } from './advisory'

function render(advisory: GPUAdvisoriesResponse | undefined): string {
  return renderToStaticMarkup(
    <MemoryRouter>
      <GPUEfficiencyGroup advisory={advisory} />
    </MemoryRouter>,
  )
}

function text(html: string): string {
  return new DOMParser().parseFromString(html, 'text/html').body.textContent ?? ''
}

describe('GPUEfficiencyGroup', () => {
  it('renders nothing while the advisory is off (no answer)', () => {
    expect(render(undefined)).toBe('')
  })

  it('folds firing GPUs per workload as info rows with the rule and coverage', () => {
    const html = render(advisoryFixture())
    const t = text(html)
    expect(t).toContain('Efficiency')
    expect(t).toContain('trainer')
    expect(t).toContain('2 GPUs compute-quiet 24h')
    expect(t).toContain('p95 up to 1.2%')
    expect(text(render(advisoryFixture({ rows: [{ ...trainerRow, gpus: [firingGPU('trainer-0', 'GPU-a', 1.23456)] }] })))).toContain('p95 up to 1.2%')
    // Never rounded up to the cutoff the rule excludes.
    expect(text(render(advisoryFixture({ rows: [{ ...trainerRow, gpus: [firingGPU('trainer-0', 'GPU-a', 4.98)] }] })))).toContain('p95 up to 4.9%')
    expect(t).toContain('Judged 3 of 7 GPUs')
    // Info styling only: never a warning or error badge.
    expect(html).not.toMatch(/badge-(warning|error)|bg-red|bg-amber/)
  })

  it('marks every count as a lower bound when the Pod read is partial', () => {
    const t = text(render(advisoryFixture({ lowerBound: true })))
    expect(t).toContain('≥2 GPUs compute-quiet 24h')
    expect(t).toContain('Judged ≥3 of ≥7 GPUs')
  })

  it('reuses the Pod UID setup copy when readings carry no Pod UID', () => {
    const t = text(render(advisoryFixture({
      computeQuietGpus: 0, rows: [], rowsTotal: 0,
      coverage: { judged: 0, total: 2 },
      classes: [{ classId: CLASS, requested: 2, active: 0, computeQuiet: 0, notJudged: 2, notJudgedByReason: { no_pod_uid: 2 }, lowerBound: false }],
    })))
    expect(t).toContain('GPU efficiency advisories need Pod UIDs on GPU readings')
    expect(t).toContain('--kubernetes-enable-pod-uid')
  })

  it('names missing DCGM Exporter metrics with the existing title', () => {
    const t = text(render(advisoryFixture({
      computeQuietGpus: 0, rows: [], rowsTotal: 0, coverage: { judged: 0, total: 2 },
      classes: [{ classId: CLASS, requested: 2, active: 0, computeQuiet: 0, notJudged: 2, notJudgedByReason: { no_dcgm_series: 2 }, lowerBound: false }],
    })))
    expect(t).toContain('GPU activity not found: no DCGM Exporter metrics')
  })

  it('shows setup hints to a caller without Node access from the response-wide reason counts', () => {
    const t = text(render(advisoryFixture({
      classSplit: 'needs_node_access', classes: [], computeQuietGpus: 0, rows: [], rowsTotal: 0,
      coverage: { judged: 0, total: null }, notJudgedByReason: { no_dcgm_series: 2, no_pod_uid: 1 },
    })))
    expect(t).toContain('GPU activity not found: no DCGM Exporter metrics')
    expect(t).toContain('GPU efficiency advisories need Pod UIDs on GPU readings')
  })

  it('reads hints from the class split when the caller can list Nodes', () => {
    // The class split is the answer for a caller with Node access; a stray
    // response-wide count never adds a hint it does not carry.
    const t = text(render(advisoryFixture({ notJudgedByReason: { no_dcgm_series: 2 } })))
    expect(t).not.toContain('no DCGM Exporter metrics')
  })

  it('renders an older Radar that sends neither fleet health nor reason counts', () => {
    const { fleet: _fleet, notJudgedByReason: _reasons, ...older } = advisoryFixture({ fleet: {}, notJudgedByReason: {} })
    const noNodes = text(render({ ...older, classSplit: 'needs_node_access', classes: [], coverage: { judged: 2, total: null } }))
    expect(noNodes).toContain('trainer')
    expect(noNodes).not.toContain('DCGM Exporter')
    expect(text(render(older))).toContain('Judged 3 of 7 GPUs')
  })

  it('says why a namespace-scoped Radar cannot judge any GPU', () => {
    const t = text(render(advisoryFixture({
      status: 'pod_cache_scoped', computeQuietGpus: 0, rows: [], rowsTotal: 0, coverage: { judged: 0, total: 2 },
      classes: [{ classId: CLASS, requested: 2, active: 0, computeQuiet: 0, notJudged: 2, notJudgedByReason: { pod_cache_scoped: 2 }, lowerBound: false }],
    })))
    expect(t).toContain('Radar watches Pods in some namespaces only')
    expect(t).not.toContain('Judged')
  })

  it('lists why judged GPUs did not fire in validation mode', () => {
    const quiet: GPUAdvisoryRow = {
      workloadId: '/Pod/ml/server-0', workload: { kind: 'Pod', namespace: 'ml', name: 'server-0' }, computeQuietGpus: 0,
      gpus: [{ ...firingGPU('server-0', 'GPU-c'), fire: false, reason: 'serving' }],
    }
    const t = text(render(advisoryFixture({ mode: 'validation', rows: [trainerRow, quiet], rowsTotal: 2 })))
    expect(t).toContain('server-0')
    expect(t).toContain('not judged: inference server')
    expect(t).not.toContain('not compute-quiet')
  })

  it('separates the facts on a row', () => {
    const row: GPUAdvisoryRow = {
      ...trainerRow,
      gpus: [firingGPU('trainer-0', 'GPU-a'), { ...firingGPU('trainer-1', 'GPU-b'), fire: false, reason: 'activity_above_threshold' }],
    }
    expect(text(render(advisoryFixture({ rows: [row] })))).toContain('p95 up to 1.2%· 1 active')
  })

  it('shows decisions held while Prometheus is unreachable as last known, with their age', () => {
    const t = text(render(advisoryFixture({
      status: 'prometheus_unavailable',
      coverage: { judged: 3, total: 7, oldestEvaluatedAt: Math.floor(Date.now() / 1000) - 12 * 60 },
    })))
    expect(t).toContain('Last known, 12m ago · Prometheus unreachable')
    expect(t).toContain('trainer')
    expect(t).not.toContain('GPU activity is not judged')
  })

  it('says how many workloads the server left out', () => {
    const t = text(render(advisoryFixture({ rowsTotal: 250 })))
    expect(t).toContain('249 more workloads not listed')
  })
})

it('keeps the namespace filter and an open investigation when a row opens Metrics', () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
  let path = ''
  function Where() {
    const l = useLocation()
    path = l.pathname + l.search
    return null
  }
  const host = document.createElement('div')
  const root = createRoot(host)
  act(() => root.render(
    <MemoryRouter initialEntries={['/gpus?namespaces=ml&ai-run=r1']}>
      <GPUEfficiencyGroup advisory={advisoryFixture()} />
      <Where />
    </MemoryRouter>,
  ))
  act(() => host.querySelector<HTMLButtonElement>('[data-advisory-row]')?.click())
  expect(path).toBe('/workload/deployments/ml/trainer?apiGroup=apps&tab=metrics&namespaces=ml&ai-run=r1')
  act(() => root.unmount())
  vi.unstubAllGlobals()
})

describe('efficiencyLane', () => {
  it('hides when the caller has no GPU to judge and nothing to fix', () => {
    expect(efficiencyLane(advisoryFixture({ rows: [], rowsTotal: 0, computeQuietGpus: 0, coverage: { judged: 0, total: 0 }, classes: [] }))).toBe('hidden')
    expect(efficiencyLane(advisoryFixture({ status: 'prometheus_unavailable', rows: [], coverage: { judged: 0, total: 0 }, classes: [] }))).toBe('hidden')
  })

  it('keeps the unavailable states for a caller without Node access', () => {
    const noNodes = { classSplit: 'needs_node_access', classes: [], rows: [], computeQuietGpus: 0, coverage: { judged: 0, total: null } }
    expect(efficiencyLane(advisoryFixture({ ...noNodes, status: 'prometheus_unavailable' }))).toBe('unconnected')
    expect(efficiencyLane(advisoryFixture({ ...noNodes, status: 'pod_cache_scoped' }))).toBe('scoped')
  })

  it('names each state', () => {
    expect(efficiencyLane(advisoryFixture())).toBe('shown')
    expect(efficiencyLane(advisoryFixture({ status: 'pod_cache_scoped', rows: [] }))).toBe('scoped')
    expect(efficiencyLane(advisoryFixture({ status: 'prometheus_unavailable', rows: [], coverage: { judged: 0, total: 7 } }))).toBe('unconnected')
    expect(efficiencyLane(advisoryFixture({ status: 'prometheus_unavailable' }))).toBe('lastKnown')
    // No Node access: no denominator, but firing rows still show.
    expect(efficiencyLane(advisoryFixture({ classSplit: 'needs_node_access', classes: [], coverage: { judged: 2, total: null } }))).toBe('shown')
  })
})

describe('advisory helpers', () => {
  it('splits Requested so its parts add up, hedged when partial', () => {
    const split = advisoryFixture().classes[0]
    expect(split.active + split.computeQuiet + split.notJudged).toBe(split.requested)
    expect(formatClassSplit(split)).toBe('7 requested: 1 active · 2 compute-quiet · 4 not judged')
    expect(formatClassSplit({ ...split, lowerBound: true })).toBe('≥7 requested: ≥1 active · ≥2 compute-quiet · ≥4 not judged')
    expect(formatClassSplit({ ...split, active: 5, notJudged: 0 })).toBe('7 requested: 5 active · 2 compute-quiet')
  })

  it('labels counts kept while Prometheus is unreachable as last known', () => {
    const now = 1_800_000_000_000
    const held = { status: 'prometheus_unavailable', coverage: { judged: 3, total: 7, oldestEvaluatedAt: now / 1000 - 12 * 60 } }
    expect(advisoryLastKnownNote(advisoryFixture(held), now)).toBe('Last known, 12m ago · Prometheus unreachable')
    expect(advisoryLastKnownNote(advisoryFixture({ ...held, coverage: { judged: 3, total: 7 } }), now)).toBe('Last known · Prometheus unreachable')
    expect(advisoryLastKnownNote(advisoryFixture({ ...held, coverage: { judged: 0, total: 7 } }), now)).toBeUndefined()
    expect(advisoryLastKnownNote(advisoryFixture(), now)).toBeUndefined()
  })

  it("links a workload to its Metrics tab and a workload without a page to its Pod's", () => {
    expect(advisoryRowPath(trainerRow)).toBe('/workload/deployments/ml/trainer?apiGroup=apps&tab=metrics')
    expect(advisoryRowPath({ ...trainerRow, workload: { kind: 'Pod', namespace: 'ml', name: 'trainer-0' } })).toBe('/workload/pods/ml/trainer-0?tab=metrics')
    expect(advisoryRowPath({ ...trainerRow, workload: { kind: 'RayCluster', group: 'ray.io', namespace: 'ml', name: 'rc' } })).toBe('/workload/pods/ml/trainer-0?tab=metrics')
    // A JobSet has a full page, but its Metrics tab shows no GPU activity.
    expect(advisoryRowPath({ ...trainerRow, workload: { kind: 'JobSet', group: 'jobset.x-k8s.io', namespace: 'ml', name: 'js' } })).toBe('/workload/pods/ml/trainer-0?tab=metrics')
  })
})

describe('GPUEfficiencyGroup idle-GPU prices', () => {
  const withGPUs = (gpus: GPUAdvisoryRow['gpus']) => advisoryFixture({ rows: [{ ...trainerRow, computeQuietGpus: gpus.length, gpus }] })

  it('shows the price per GPU and the row sum when every GPU is priced', () => {
    const t = text(render(withGPUs([pricedGPU('trainer-0', 'GPU-a', 2.5), pricedGPU('trainer-1', 'GPU-b', 2.5)])))
    expect(t).toContain('$2.50/hr per GPU · $5.00/hr')
  })

  it('lists each distinct rate with its GPU count beside the sum', () => {
    const t = text(render(withGPUs([pricedGPU('trainer-0', 'GPU-a', 2.5), pricedGPU('trainer-1', 'GPU-b', 3), pricedGPU('trainer-2', 'GPU-c', 2.5)])))
    expect(t).toContain('2 at $2.50/hr, 1 at $3.00/hr · $8.00/hr')
  })

  it('labels a partly priced row as a subtotal and names the withheld reason', () => {
    const t = text(render(withGPUs([pricedGPU('trainer-0', 'GPU-a', 2.5), pricedGPU('trainer-1', 'GPU-b', null, 'count_mismatch')])))
    expect(t).toContain("$2.50/hr for 1 of 2 GPUs · withheld: OpenCost's GPU count differs from the node's")
  })

  it('names why no price is shown, for example without permission to list Nodes', () => {
    const t = text(render(withGPUs([pricedGPU('trainer-0', 'GPU-a', null, 'price_access_denied')])))
    expect(t).toContain('price withheld: prices need permission to list Nodes')
    expect(t).not.toContain('$')
  })

  it('shows no price at all from a Radar that does not price idle GPUs', () => {
    const t = text(render(advisoryFixture()))
    expect(t).not.toContain('$')
    expect(t).not.toContain('withheld')
  })
})
