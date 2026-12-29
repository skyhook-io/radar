import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { FluxReportCard } from './FluxReportCard'
import { summarizeFluxReport, type FluxReportSummary } from '../../utils/flux-report'

const summary = (patch: Partial<FluxReportSummary> = {}): FluxReportSummary => ({
  version: 'v2.7.5', operatorVersion: 'v0.62.1', managedBy: 'flux-operator',
  controllers: Array.from({ length: 5 }, (_, i) => ({ name: `controller-${i}`, tag: 'v1', ready: true })),
  controllersReady: 5, failing: 0,
  rows: [{ kind: 'HelmRelease', total: 143, failing: 0, suspended: 0 }],
  also: [{ kind: 'GitRepository', total: 1 }],
  needsInventoryNote: false, total: 1, ...patch,
})
const render = (s: FluxReportSummary, open = true) => renderToString(<FluxReportCard summary={s} defaultOpen={open} />).replace(/<!-- -->/g, '')

describe('FluxReportCard', () => {
  it('sums Flux up in one line', () => {
    const line = render(summary(), false)
    // The count is the operator's own, so the line attributes it.
    expect(line).toContain('Flux v2.7.5 · 5 of 5 controllers ready · Flux Operator reports 0 failing')
    // Ready's lastTransitionTime moves only when Ready flips, not on each report.
    expect(line).not.toContain('reported ')
    const down = summary({ controllersReady: 4 })
    expect(render(down, false)).toContain('4 of 5 controllers ready')
  })

  it('never shows zeros for a report without data', () => {
    const html = render(summary({ controllers: [], controllersReady: undefined, failing: undefined }), false)
    expect(html).toContain('controllers unknown')
    expect(html).not.toContain('0 failing')
  })

  it('shows the operator version without an installer name', () => {
    expect(render(summary({ managedBy: undefined }))).toContain('operator v0.62.1')
  })

  it('keeps the installer apart from the operator version', () => {
    const html = render(summary({ managedBy: 'flux bootstrap' }))
    expect(html).toContain('>installed by flux bootstrap<')
    expect(html).toContain('>operator v0.62.1<')
  })

  it('opens on first render when the browser kept it open', () => {
    const g = globalThis as any
    const had = 'window' in g
    g.window = { localStorage: { getItem: () => 'true', setItem: () => {} } }
    try {
      expect(renderToString(<FluxReportCard summary={summary()} />)).toContain('aria-expanded="true"')
    } finally {
      if (!had) delete g.window
    }
  })

  it('shows a brief HelmRelease inventory note only when summarizeFluxReport flags Flux < 2.8', () => {
    const legacy = render(summary({ needsInventoryNote: true }))
    expect(legacy).toContain('Flux v2.7.5 does not record HelmRelease inventories; Radar maps HelmRelease resources from Flux labels.')
    expect(legacy).not.toContain('Tracked by')
    const modern = summarizeFluxReport({
      spec: {
        distribution: { version: 'v2.8.1' },
        reconcilers: [{ kind: 'HelmRelease', stats: { running: 2 } }],
      },
    }, 1)
    expect(render(modern)).not.toContain('inventory')
    expect(render(modern)).not.toContain('inventories')
    expect(render(summary())).not.toContain('inventories')
  })

  it('says which report it shows when there are several', () => {
    expect(render(summary({ total: 2 }), false)).toContain('1 of 2')
    expect(render(summary(), false)).not.toContain('1 of')
  })

  it('lists what Flux reconciles', () => {
    const html = render(summary())
    expect(html).toContain('HelmRelease')
    expect(html).toContain('143')
    expect(html).toContain('Also: GitRepository 1')
    expect(html).toContain('>Total<')
    expect(html).not.toContain('>Running<')
    expect(html).toContain('Counts as Flux Operator reports them.')
  })
})
