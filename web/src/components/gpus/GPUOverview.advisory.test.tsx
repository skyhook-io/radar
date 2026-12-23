// @vitest-environment jsdom
import { describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import type { GPUAdvisoriesResponse, GPUWorkspaceResponse } from '../../api/gpus'
import { GPUOverview } from './GPUOverview'
import { ADVISORY_CLASS, advisoryFixture } from './advisory.fixture'

vi.mock('../../contexts/CapabilitiesContext', () => ({
  useCapabilitiesContext: () => ({ features: { gpuWorkspace: true } }),
}))

const workspace: GPUWorkspaceResponse = {
  context: 'test',
  generatedAt: '2026-12-11T00:00:00Z',
  discovered: true,
  discoverySources: ['nodes', 'pods'],
  coverage: { nodes: { state: 'full' }, pods: { state: 'full' } },
  physicalInventory: { total: { value: 8, certainty: 'exact' } },
  classes: [{
    id: ADVISORY_CLASS, family: 'gpu', vendor: 'NVIDIA', product: 'NVIDIA L4', sharing: 'exclusive',
    resourceKey: 'nvidia.com/gpu', unit: 'gpu', unitLabel: 'GPUs',
    nodes: { value: 2, certainty: 'exact' }, allocatable: { value: 8, certainty: 'exact' },
    requested: { value: 7, certainty: 'exact' }, unallocated: { value: 1, certainty: 'exact' }, attentionCount: 0,
  }],
  attention: [], attentionTotal: 0, attentionLowerBound: false, deviceAttentionCount: 0, workloadAttentionCount: 0,
  waiting: { unscheduledGpuPods: { value: 0, certainty: 'exact' } },
  capacityDemandAccessible: false,
}

function text(advisory?: GPUAdvisoriesResponse, data: GPUWorkspaceResponse = workspace): string {
  const html = renderToStaticMarkup(
    <MemoryRouter initialEntries={['/gpus']}>
      <GPUOverview data={data} dataUpdatedAt={Date.now()} isRefetchError={false} refetchError={null} namespaces={[]} onInspect={() => {}} inspected={null} advisory={advisory} />
    </MemoryRouter>,
  )
  return new DOMParser().parseFromString(html, 'text/html').body.textContent ?? ''
}

describe('GPUOverview advisory split', () => {
  it('splits each exclusive class under Requested, with the rule and no price', () => {
    const t = text(advisoryFixture())
    expect(t).toContain('7 requested')
    expect(t).toContain('7 requested: 1 active · 2 compute-quiet · 4 not judged')
    // The reasons are text, not a hover-only tooltip.
    expect(t).toContain('(3 under 24h of readings, 1 inference server)')
    expect(t).toContain('Compute-quiet: GPU activity p95 under 5% for 24h (DCGM)')
    expect(t).not.toContain('$')
  })

  it('hedges every part of the split when the Pod read is partial', () => {
    const advisory = advisoryFixture({ lowerBound: true })
    advisory.classes = advisory.classes.map((c) => ({ ...c, lowerBound: true }))
    expect(text(advisory)).toContain('≥7 requested: ≥1 active · ≥2 compute-quiet · ≥4 not judged')
  })

  it('gives a caller without Node access the count and why there is no split', () => {
    const t = text(advisoryFixture({ classSplit: 'needs_node_access', classes: [], coverage: { judged: 2, total: null } }), {
      ...workspace,
      coverage: { nodes: { state: 'denied' }, pods: { state: 'full' } },
    })
    expect(t).toContain('2 GPUs compute-quiet for 24h')
    expect(t).toContain('Splitting Requested by GPU activity needs permission to list Nodes')
    expect(t).not.toContain('requested:')
  })

  it('explains namespace-scoped Radar on the Allocation card without claiming a count or cluttering Needs attention', () => {
    const t = text(advisoryFixture({ status: 'pod_cache_scoped', computeQuietGpus: 0, rows: [], classSplit: 'needs_node_access', classes: [], coverage: { judged: 0, total: null } }), {
      ...workspace,
      coverage: { nodes: { state: 'denied' }, pods: { state: 'full' } },
    })
    expect(t).not.toContain('0 GPUs compute-quiet')
    expect(t).toContain('GPU activity is not judged while Radar watches specific namespaces only.')
    expect(t).not.toContain('Efficiency')
  })

  it('suppresses noisy class split lines when Prometheus is unconnected or DCGM is not installed', () => {
    const noProm = text(advisoryFixture({
      status: 'prometheus_unavailable', computeQuietGpus: 0, rows: [], rowsTotal: 0,
      coverage: { judged: 0, total: 7 },
      classes: [{ classId: ADVISORY_CLASS, requested: 7, active: 0, computeQuiet: 0, notJudged: 7, notJudgedByReason: { prometheus_unavailable: 7 }, lowerBound: false }],
    }))
    expect(noProm).not.toContain('requested:')
    expect(noProm).not.toContain('Compute-quiet: GPU activity')
    expect(noProm).not.toContain('Efficiency')

    const noDCGM = text(advisoryFixture({
      status: 'available', computeQuietGpus: 0, rows: [], rowsTotal: 0,
      coverage: { judged: 0, total: 7 },
      classes: [{ classId: ADVISORY_CLASS, requested: 7, active: 0, computeQuiet: 0, notJudged: 7, notJudgedByReason: { no_dcgm_series: 7 }, lowerBound: false }],
    }))
    expect(noDCGM).not.toContain('requested:')
    expect(noDCGM).toContain('GPU activity split needs DCGM Exporter metrics.')
    expect(noDCGM).not.toContain('Efficiency')
  })

  it('words a GPU whose Pod could not be ruled out as an inference server', () => {
    expect(text(advisoryFixture({
      classes: [{ classId: ADVISORY_CLASS, requested: 7, active: 1, computeQuiet: 2, notJudged: 4, notJudgedByReason: { serving_unknown: 4 }, lowerBound: false }],
    }))).toContain("4 not judged(4 couldn't be checked for an inference server)")
  })

  it('labels the split and the count kept while Prometheus is unreachable as last known', () => {
    const held = { status: 'prometheus_unavailable', coverage: { judged: 3, total: 7, oldestEvaluatedAt: Math.floor(Date.now() / 1000) - 12 * 60 } }
    expect(text(advisoryFixture(held))).toContain('4 not judged(3 under 24h of readings, 1 inference server)· Last known, 12m ago · Prometheus unreachable')
    const t = text(advisoryFixture({ ...held, classSplit: 'needs_node_access', classes: [] }), {
      ...workspace,
      coverage: { nodes: { state: 'denied' }, pods: { state: 'full' } },
    })
    expect(t).toContain('2 GPUs compute-quiet for 24h (Last known, 12m ago · Prometheus unreachable)')
  })

  it('withholds a split whose total disagrees with the class row (another snapshot)', () => {
    const advisory = advisoryFixture()
    advisory.classes = advisory.classes.map((c) => ({ ...c, requested: 9, notJudged: 6 }))
    const t = text(advisory)
    expect(t).not.toContain('requested:')
    expect(t).toContain('7 requested')
  })

  it('claims no zero count before any GPU was judged', () => {
    const t = text(advisoryFixture({ classSplit: 'needs_node_access', classes: [], rows: [], computeQuietGpus: 0, coverage: { judged: 0, total: null } }), {
      ...workspace,
      coverage: { nodes: { state: 'denied' }, pods: { state: 'full' } },
    })
    expect(t).not.toContain('0 GPUs compute-quiet')
  })

  it('says the Node list is unread rather than denied while it syncs', () => {
    const t = text(advisoryFixture({ classSplit: 'needs_node_access', classes: [], coverage: { judged: 2, total: null } }), {
      ...workspace,
      coverage: { nodes: { state: 'syncing' }, pods: { state: 'full' } },
    })
    expect(t).not.toContain('permission')
    expect(t).toContain('Radar has not read the Node list')
  })

  it('shows nothing new while the advisory is off or the Radar predates it', () => {
    const t = text(undefined)
    expect(t).not.toContain('compute-quiet')
    expect(t).not.toContain('Efficiency')
  })
})
