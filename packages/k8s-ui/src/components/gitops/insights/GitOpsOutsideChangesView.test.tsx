import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import type { GitOpsOutsideChange, GitOpsOutsideChanges } from '../../../types/gitops-outside'
import { GitOpsOutsideChangesView, outsideChangesCounts } from './GitOpsOutsideChangesView'

const base: GitOpsOutsideChanges = {
  root: { group: 'helm.toolkit.fluxcd.io', kind: 'HelmRelease', namespace: 'prod', name: 'api' },
  policy: { tool: 'fluxcd', driftDetection: 'warn', suspended: false },
  count: 0, objects: [], harmless: [], otherWriters: [], driftEvents: [],
  coverage: { listed: 4 },
}
const render = (data: Partial<GitOpsOutsideChanges>) => renderToString(<GitOpsOutsideChangesView data={{ ...base, ...data }} />).replace(/<!-- -->/g, '')

describe('GitOpsOutsideChangesView', () => {
  it('lists a hand edit with its tool, value and what Flux does', () => {
    const html = render({
      count: 1,
      objects: [{ ref: { group: 'apps', kind: 'Deployment', namespace: 'prod', name: 'api' }, changes: [
        { manager: 'kubectl-patch', tool: 'kubectl patch', operation: 'Update', time: '2026-11-09T10:00:00Z', paths: ['spec.replicas'], morePaths: 2, values: { 'spec.replicas': '3' }, outcome: 'reported', harmless: false },
      ] }],
      harmless: [{ tool: 'kubectl rollout restart', count: 2 }],
      otherWriters: [{ manager: 'helm', objects: 14 }],
    })
    expect(html).toContain('Deployment')
    expect(html).toContain('spec.replicas')
    expect(html).toContain('kubectl patch')
    // A long path truncates; the value stays visible beside it.
    expect(html).toMatch(/<span class="truncate">spec\.replicas<\/span><span class="min-w-0[^"]*">\s*=\s*3<\/span>/)
    expect(html).toContain('+2 more')
    expect(html).toContain('Flux reports this drift and leaves it')
    expect(html).toContain('kubectl rollout restart')
    expect(html).toContain('helm')
  })

  it('says a failed refresh left the last list on screen', () => {
    const html = renderToString(<GitOpsOutsideChangesView data={base} error={new Error('no namespace access')} />)
    expect(html).toContain('this is the last list Radar read')
    expect(html).toContain('no namespace access')
    expect(render({})).not.toContain('last list')
  })

  it('claims no hand edits only about objects it checked', () => {
    expect(render({})).toContain('Radar found no hand edits in the objects it checked.')
    const unchecked = render({ coverage: { listed: 0, denied: [{ resource: 'deployments', namespace: 'prod', by: 'user' }] } })
    expect(unchecked).toContain('Radar checked no objects.')
    expect(unchecked).not.toContain('no hand edits')
  })

  it('says when the list is incomplete', () => {
    const html = render({ coverage: { listed: 2000, truncated: true, denied: [{ resource: 'services', namespace: 'prod' }], skipped: ['secrets'] } })
    expect(html).toMatch(/incomplete/i)
    expect(html).toContain('services in prod')
    expect(html).toContain('Secrets are never read')
    const failed = render({ coverage: { listed: 3, failed: [{ resource: 'widgets', namespace: 'prod' }] } })
    expect(failed).toContain("Radar couldn&#x27;t list widgets in prod")
    expect(failed).not.toContain("You can&#x27;t list")
  })

  it('says when Radar cannot tell what Flux does', () => {
    const html = render({ count: 1, objects: [{ ref: { group: 'apps', kind: 'Deployment', namespace: 'prod', name: 'api' }, changes: [
      { manager: 'k9s', tool: 'k9s', operation: 'Update', paths: ['spec.paused'], morePaths: 0, outcome: 'unknown', harmless: false },
    ] }] })
    expect(html).toContain("Radar can&#x27;t tell what Flux does with this field")
  })

  it('does not call a live IfNotPresent annotation an opt-out', () => {
    const change: GitOpsOutsideChange = { manager: 'kubectl-set', tool: 'kubectl set', operation: 'Update', paths: ['spec.replicas'], morePaths: 0, outcome: 'unconfirmed', harmless: false }
    const objects = [{ ref: { group: 'apps', kind: 'Deployment', namespace: 'prod', name: 'api' }, changes: [change] }]
    const html = render({ count: 1, objects })
    expect(html).toContain('Flux may overwrite this on its next run')
    expect(html).not.toContain('opts out')
    expect(outsideChangesCounts({ ...base, count: 1, objects }).attention).toBe(1)
  })

  it('names whose access each denial is', () => {
    const html = render({ coverage: { listed: 0, denied: [{ resource: 'deployments', namespace: 'prod', by: 'user' }, { resource: 'services', namespace: 'prod', by: 'radar' }] } })
    expect(html).toContain('You can&#x27;t list deployments in prod.')
    expect(html).toContain('Radar&#x27;s Kubernetes identity can&#x27;t list services in prod.')
    const radarOnly = render({ coverage: { listed: 0, denied: [{ resource: 'services', namespace: 'prod', by: 'radar' }] } })
    expect(radarOnly).not.toContain('You can&#x27;t list')
  })

  it('lists drift Flux reported', () => {
    const html = render({ driftEvents: [{ type: 'Warning', reason: 'DriftDetected', message: 'Deployment/prod/api drifted', lastTimestamp: '2026-11-09T10:00:00Z' }] })
    expect(html).toContain('Flux reported drift')
    expect(html).toContain('Deployment/prod/api drifted')
  })

  it('says when an object opts out of reconciliation', () => {
    const html = render({ count: 1, objects: [{ ref: { group: 'apps', kind: 'Deployment', namespace: 'prod', name: 'api' }, changes: [
      { manager: 'kubectl-edit', tool: 'kubectl edit', operation: 'Update', paths: ['spec.replicas'], morePaths: 0, outcome: 'opted-out', harmless: false },
    ] }] })
    expect(html).toContain('This object opts out of Flux reconciliation')
  })

  it('says a HelmRelease reverts only what its chart sets', () => {
    const html = render({ count: 1, objects: [{ ref: { group: 'apps', kind: 'Deployment', namespace: 'prod', name: 'api' }, changes: [
      { manager: 'kubectl-edit', tool: 'kubectl edit', operation: 'Update', paths: ['spec.replicas'], morePaths: 0, outcome: 'reverted', harmless: false },
      { manager: 'kubectl-edit', tool: 'kubectl edit', operation: 'Update', paths: ['spec.paused'], morePaths: 0, outcome: 'stays', harmless: false },
      { manager: 'k9s', tool: 'k9s', operation: 'Update', paths: ['spec.minReadySeconds'], morePaths: 0, outcome: 'excluded', harmless: false },
    ] }] })
    expect(html).toContain('Flux reverts this on its next run only if the chart sets this field')
    expect(html).toContain('Stays until a Helm upgrade or rollback, which resets it if the chart sets this field')
    expect(html).toContain('This object is excluded from drift detection; a Helm upgrade or rollback resets this field if the chart sets it')
  })

  it('names members the label list missed', () => {
    const html = render({ coverage: { listed: 1, unlisted: [{ group: 'apps', kind: 'Deployment', namespace: 'prod', name: 'worker' }], unlistedMore: 2 } })
    expect(html).toMatch(/incomplete/i)
    expect(html).toContain('Deployment prod/worker and 2 more')
  })

  it('says what it could not check', () => {
    const html = render({ coverage: { listed: 1, hiddenMembers: true, outsidePin: ['elsewhere'], denied: [{ resource: 'clusterroles', namespace: '', by: 'radar' }] } })
    expect(html).toContain('Access rules hide some of the objects')
    expect(html).toContain('pinned to another namespace with --namespace-scope: elsewhere.')
    expect(html).toContain('identity can&#x27;t list clusterroles.')
  })

  it('says when the root applies elsewhere or records no inventory', () => {
    expect(render({ coverage: { listed: 0, remote: true } })).toContain('applies to another cluster')
    expect(render({ coverage: { listed: 0, noInventory: true } })).toContain('Radar can&#x27;t read an inventory in this Kustomization&#x27;s status')
    expect(render({ coverage: { listed: 0, labelScan: true } })).toContain('Radar can&#x27;t read an inventory in this release&#x27;s status')
  })
})

describe('outsideChangesCounts', () => {
  const edit = (outcome: GitOpsOutsideChange['outcome'], name: string) => ({ ref: { group: 'apps', kind: 'Deployment', namespace: 'prod', name }, changes: [
    { manager: 'kubectl-edit', tool: 'kubectl edit', operation: 'Update', paths: ['spec.replicas'], morePaths: 0, outcome, harmless: false },
  ] })
  const objects = [edit('reported', 'a'), edit('ignored', 'b'), edit('opted-out', 'c'), edit('suspended', 'd')]

  it('has no count for a root it never scanned', () => {
    expect(outsideChangesCounts({ ...base, coverage: { listed: 0, denied: [{ resource: 'services', namespace: 'prod' }] } })).toEqual({})
    expect(outsideChangesCounts({ ...base, coverage: { listed: 0, remote: true } })).toEqual({})
    expect(outsideChangesCounts({ ...base, coverage: { listed: 0, noInventory: true } })).toEqual({})
    expect(outsideChangesCounts(undefined)).toEqual({})
  })

  it('leaves intentional changes out of the attention count', () => {
    expect(outsideChangesCounts({ ...base, count: 4, objects })).toEqual({ count: 4, attention: 1, lowerBound: false })
  })

  it('reads a partial scan as a lower bound', () => {
    expect(outsideChangesCounts({ ...base, count: 4, objects, coverage: { listed: 4, skipped: ['secrets'] } }).lowerBound).toBe(false)
    for (const coverage of [{ truncated: true }, { denied: [{ resource: 'services', namespace: 'prod' }] }, { failed: [{ resource: 'services', namespace: 'prod' }] }, { unlisted: [base.root] }, { notChecked: ['Widget'] }, { hiddenMembers: true }, { outsidePin: ['elsewhere'] }]) {
      expect(outsideChangesCounts({ ...base, count: 4, objects, coverage: { listed: 4, ...coverage } }).lowerBound).toBe(true)
    }
  })
})
