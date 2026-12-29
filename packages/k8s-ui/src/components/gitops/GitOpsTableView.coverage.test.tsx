import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { GitOpsTableView } from './GitOpsTableView'

const render = (props: Partial<Parameters<typeof GitOpsTableView>[0]> = {}) =>
  renderToString(<GitOpsTableView rows={[]} counts={{}} onRowClick={() => {}} {...props} />)

describe('GitOpsTableView coverage', () => {
  it('shows the onboarding state to a host that passes no coverage, as before coverage', () => {
    expect(render()).toContain('No GitOps resources detected')
    expect(render({ coverageStatus: 'complete' })).toContain('No GitOps resources detected')
  })
  it('keeps the unqualified labels and empty text for unknown coverage', () => {
    const html = render({ coverageStatus: 'unknown', counts: { 'argoproj.io/Application': 2 } })
    expect(html).toContain('Total resources')
    expect(html).toContain('No GitOps resources found.')
    expect(html).not.toContain('Partial results')
  })
  it('says what a complete empty answer covers', () => {
    expect(render({ coverageStatus: 'complete', counts: { 'argoproj.io/Application': 2 } })).toContain('No GitOps resources found in the requested scope.')
  })
  it('uses profile counts while the list loads and ignores unrelated Sveltos kinds', () => {
    const group = 'config.projectsveltos.io'
    expect(render({ counts: { [group + '/Profile']: 1 } })).not.toContain('No GitOps resources detected')
    expect(render({ counts: { [group + '/ClusterProfile']: 1 } })).not.toContain('No GitOps resources detected')
    expect(render({ counts: { [group + '/ClusterSummary']: 1 } })).toContain('No GitOps resources detected')
    expect(render({ counts: { [group + '/ProfileReport']: 1 } })).toContain('No GitOps resources detected')
  })
  it('does not call a partial answer empty', () => {
    const html = render({ coverageStatus: 'partial' })
    expect(html).not.toContain('No GitOps resources detected')
    expect(html).toContain('Partial results')
  })
  it('renders a host header slot above the table, and nothing without one', () => {
    const counts = { 'kustomize.toolkit.fluxcd.io/Kustomization': 1 }
    expect(render({ counts, headerSlot: <div>flux-card-slot</div> })).toContain('flux-card-slot')
    expect(render({ counts })).not.toContain('flux-card-slot')
    // A full-height empty state under the card would overflow the scroll area.
    expect(render({ counts, headerSlot: <div>flux-card-slot</div> })).not.toMatch(/class="flex h-full flex-col items-center/)
  })
  it('keeps the host header slot when there are no GitOps resources yet', () => {
    const html = render({ headerSlot: <div>flux-card-slot</div> })
    expect(html).toContain('flux-card-slot')
    expect(html).toContain('No GitOps resources detected')
  })
})
